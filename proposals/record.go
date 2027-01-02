package proposals

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ai-workkit/bot-approval/signature"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"ontology/authz"
	"ontology/defs"
)

const (
	approvalActor = "svc:approval"
	maxRefBytes   = 2048 // bot-guard가 남기는 external_ref의 상한
	readbackOK    = "readback_ok"
)

var (
	// ErrConflict는 같은 승인 문서의 다른 결과를 이미 기록했다는 뜻.
	ErrConflict = errors.New("같은 nonce의 다른 실행 결과가 있음")
	// ErrActionChanged는 제안한 때의 정의가 지금 정의와 달라 온톨로지 편집을 정할 수 없다는 뜻.
	ErrActionChanged = errors.New("제안의 액션 정의가 바뀜")
	// ErrWrongExecutor는 이 액션을 실행하지 않는 실행기가 보냈다는 뜻.
	ErrWrongExecutor = errors.New("액션의 executor가 아님")
)

var (
	codeValue  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	nonceValue = regexp.MustCompile(`^[0-9a-f]{32}$`)
	keyName    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`) // bot-approval signature의 key_id
	nameValue  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
)

// refusalReasons는 사람이 거절할 때 고르는 이유. 뜻은 docs/design/proposals.md 「거절 이유」에 있음.
var refusalReasons = []string{"wrong_target", "weak_evidence", "already_done", "not_needed", "bad_timing", "other"}

// createdMarkings는 제안의 표지를 물려받지 않는 유형. architecture.md 「표지」가 IpBlock을 security로 정함.
// 제안의 표지를 붙이면 차단 목록과 대조하는 svc:reconcile-ops가 읽지 못함.
var createdMarkings = map[string][]string{"IpBlock": {"security"}}

// Recorder는 승인과 실행의 결과를 기록함. db는 ontology_api로 접속한 풀.
type Recorder struct {
	db      *pgxpool.Pool
	set     defs.Set
	actions map[string]defs.Action
	unread  metric.Int64Counter
}

func NewRecorder(db *pgxpool.Pool, set defs.Set, actions map[string]defs.Action, meters metric.MeterProvider) (*Recorder, error) {
	unread, err := meters.Meter("ontology/proposals").Int64Counter("ontology_execution_readback_failed_total",
		metric.WithDescription("다시 읽은 대상이 승인 내용과 달라 실패한 실행의 수"))
	if err != nil {
		return nil, err
	}
	for name := range actions {
		unread.Add(context.Background(), 0, ofAction(name)) // 시계열이 0에서 시작해야 첫 실패가 증가로 잡힘
	}
	return &Recorder{db, set, actions, unread}, nil
}

func ofAction(name string) metric.MeasurementOption {
	return metric.WithAttributes(attribute.String("action", name))
}

// Decision은 승인 게이트에서 일어난 일 하나. Kind는 bot-approval의 approval.EventKind와 같은 이름.
type Decision struct {
	Kind    string `json:"kind"`    // approval, signed, rejected, failed
	Actor   string `json:"actor"`   // approval과 rejected의 person:<id>. 정책 승인이면 policy:<액션>@<버전>
	Role    string `json:"role"`    // 클릭할 때 확인한 역할
	Refusal string `json:"refusal"` // failed와 rejected의 이유. 이유를 묻지 않는 옛 카드의 거절에는 없음
	At      int64  `json:"at"`
}

func (d Decision) check() error {
	person := strings.HasPrefix(d.Actor, "person:") && len(d.Actor) <= maxApproverBytes && !hasControl(d.Actor)
	policy := strings.HasPrefix(d.Actor, "policy:") && len(d.Actor) <= maxApproverBytes && !hasControl(d.Actor)
	if d.At <= 0 {
		return invalid("at은 유닉스 초여야 함")
	}
	switch d.Kind {
	case "approval":
		if person && codeOrDash(d.Role) && d.Refusal == "" || policy && d.Role == "" && d.Refusal == "" {
			return nil
		}
		return invalid("approval에는 사람의 actor와 role, 또는 정책의 actor만 적음")
	case "rejected":
		if person && codeOrDash(d.Role) && (d.Refusal == "" || slices.Contains(refusalReasons, d.Refusal)) {
			return nil
		}
		return invalid("rejected에는 사람의 actor와 role, 정해진 refusal만 적음")
	case "signed":
		if d.Actor == "" && d.Role == "" && d.Refusal == "" {
			return nil
		}
		return invalid("signed에는 at만 적음")
	case "failed":
		if d.Actor == "" && d.Role == "" && codeValue.MatchString(d.Refusal) {
			return nil
		}
		return invalid("failed에는 refusal의 코드와 at만 적음")
	}
	return invalid("모르는 kind")
}

// codeOrDash는 security-approver처럼 줄표가 있는 역할 이름.
func codeOrDash(role string) bool { return codeValue.MatchString(strings.ReplaceAll(role, "-", "_")) }

// Decide는 승인 게이트의 결정을 기록하고 제안의 상태를 돌려줌. 같은 결정을 다시 보내도 한 번만 기록함.
func (r *Recorder) Decide(ctx context.Context, id string, d Decision) (string, error) {
	if err := d.check(); err != nil {
		return "", err
	}
	at := time.Unix(d.At, 0)
	return r.within(ctx, id, func(tx pgx.Tx, p stored) error {
		if p.status == "refused" {
			return ErrClosed
		}
		if d.Actor != "" {
			decision := map[string]string{"approval": "approve", "rejected": "reject"}[d.Kind]
			if err := r.insert(ctx, tx, "Approval", "approval:"+id+":"+decision+":"+d.Actor, p.markings, at, map[string]any{
				"proposal": idPrefix + id, "approver": d.Actor, "decision": decision, "decided_at": at, "role_at_decision": d.Role,
			}, true); err != nil {
				return err
			}
			if err := link(ctx, tx, "approval_of", "approval:"+id+":"+decision+":"+d.Actor, idPrefix+id, at); err != nil {
				return err
			}
		}
		status, changes := map[string]string{"signed": "approved", "rejected": "rejected", "failed": "failed"}[d.Kind]
		if !changes {
			return nil
		}
		actor := d.Actor
		if actor == "" {
			actor = approvalActor
		}
		return event(ctx, tx, id, status, d.Refusal, actor, at)
	})
}

// Execution은 실행기가 끝낸 실행 하나. 결과를 확정하지 못한 실행은 확정한 뒤에 보냄.
type Execution struct {
	Nonce           string `json:"nonce"`
	KeyID           string `json:"key_id"`
	ExecutorVersion string `json:"executor_version"`
	StartedAt       int64  `json:"started_at"`
	FinishedAt      int64  `json:"finished_at"` // readback이 끝난 시각
	Result          string `json:"result"`      // succeeded, failed
	Reason          string `json:"reason"`      // 판정의 이유. 실행기의 고정 코드. 되읽어 확인한 성공은 readback_ok
	ExternalRef     string `json:"external_ref"`
}

func (e Execution) check() error {
	switch {
	case !nonceValue.MatchString(e.Nonce):
		return invalid("nonce가 소문자 16진 32자가 아님")
	case !keyName.MatchString(e.KeyID) || !nameValue.MatchString(e.ExecutorVersion):
		return invalid("key_id나 executor_version이 비었거나 모르는 글자가 있음")
	case e.StartedAt <= 0 || e.FinishedAt < e.StartedAt:
		return invalid("started_at과 finished_at은 유닉스 초이고 끝이 시작보다 이를 수 없음")
	case e.Result != "succeeded" && e.Result != "failed":
		return invalid("result는 succeeded나 failed. 확정하지 못한 실행은 보내지 않음")
	case !codeValue.MatchString(e.Reason) || e.Result == "failed" && e.Reason == readbackOK:
		return invalid("reason이 코드가 아니거나 result와 맞지 않음")
	case len(e.ExternalRef) > maxRefBytes || hasControl(e.ExternalRef):
		return invalid("external_ref가 %d바이트를 넘거나 제어 문자가 있음", maxRefBytes)
	}
	return nil
}

// Execute는 실행 결과를 기록함. 성공했으면 같은 트랜잭션에서 정의의 ontology_edits를 적용함.
func (r *Recorder) Execute(ctx context.Context, id, executor string, e Execution) (string, error) {
	if err := e.check(); err != nil {
		return "", err
	}
	object, started, finished := "execution:"+e.Nonce, time.Unix(e.StartedAt, 0), time.Unix(e.FinishedAt, 0)
	unread := "" // 되읽기에 실패한 액션
	status, err := r.within(ctx, id, func(tx pgx.Tx, p stored) error {
		unread = ""
		if r.actions[p.action].Executor != executor {
			return ErrWrongExecutor
		}
		var same bool
		err := tx.QueryRow(ctx, "SELECT proposal = $2 AND result = $3 AND external_ref = $4 FROM obj_execution WHERE id = $1", object, idPrefix+id, e.Result, e.ExternalRef).Scan(&same)
		switch {
		case err == nil && same:
			return nil // 다시 보낸 결과
		case err == nil:
			return ErrConflict
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if p.status != "pending" && p.status != "approved" { // 서명했다는 사건이 늦게 올 수 있어 pending도 받음
			return ErrClosed
		}
		action := r.actions[p.action]
		if e.Result == "succeeded" && action.Version != p.version {
			return ErrActionChanged
		}
		if err := r.insert(ctx, tx, "Execution", object, p.markings, finished, map[string]any{
			"proposal": idPrefix + id, "envelope_nonce": e.Nonce, "key_id": e.KeyID, "executor_version": e.ExecutorVersion, "started_at": started,
			"result": e.Result, "readback_ok": e.Reason == readbackOK, "external_ref": e.ExternalRef,
		}, false); err != nil {
			return err
		}
		if err := link(ctx, tx, "execution_of", object, idPrefix+id, finished); err != nil {
			return err
		}
		if e.Result == "failed" {
			if strings.HasPrefix(e.Reason, "readback_") {
				unread = p.action
			}
			return event(ctx, tx, id, "failed", e.Reason, "svc:"+executor, finished)
		}
		if err := event(ctx, tx, id, "executed", "", "svc:"+executor, finished); err != nil {
			return err
		}
		return r.edit(ctx, tx, id, p, action, finished)
	})
	if err == nil && unread != "" {
		r.unread.Add(ctx, 1, ofAction(unread))
	}
	return status, err
}

// stored는 기록에 필요한 제안의 값.
type stored struct {
	action, version, status string
	reason, requestedBy     string
	markings                []string
	params                  map[string]any
}

// object는 파라미터에 적은 객체 ID. 값이 없는 선택 파라미터면 빈 글자.
func (p stored) object(param string) string {
	id, _ := p.params[param].(string)
	return id
}

// within은 제안 하나의 기록을 차례로 하게 잠그고 f를 부름. 끝난 뒤의 상태를 돌려줌.
func (r *Recorder) within(ctx context.Context, id string, f func(pgx.Tx, stored) error) (string, error) {
	var status string
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		if err := authz.SeeAll(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", idPrefix+id); err != nil {
			return err
		}
		var p stored
		var params []byte
		err := tx.QueryRow(ctx, "SELECT action_type, action_type_version, status, reason, requested_by, markings, params FROM obj_proposal WHERE id = $1 AND deleted_at IS NULL", idPrefix+id).
			Scan(&p.action, &p.version, &p.status, &p.reason, &p.requestedBy, &p.markings, &params)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if p.params, err = values(params); err != nil {
			return err
		}
		if err := f(tx, p); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT status FROM obj_proposal WHERE id = $1", idPrefix+id).Scan(&status)
	})
	if err != nil {
		return "", err
	}
	return status, nil
}

// values는 params를 DB에 쓸 수 있는 string, int64, []string으로 읽음.
func values(data []byte) (map[string]any, error) {
	var params signature.Params
	if err := json.Unmarshal(data, &params); err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, p := range params {
		if s, ok := p.StringValue(); ok {
			out[p.Name()] = s
		} else if n, ok := p.IntValue(); ok {
			out[p.Name()] = n
		} else if list, ok := p.ListValue(); ok {
			out[p.Name()] = list
		}
	}
	return out, nil
}

// edit은 정의의 ontology_edits를 적은 순서로 적용함. 규칙은 tasks/on-action-schema.md 「온톨로지 편집」.
func (r *Recorder) edit(ctx context.Context, tx pgx.Tx, id string, p stored, action defs.Action, now time.Time) error {
	of := func(v defs.Value) any {
		switch {
		case v.Now:
			return now
		case v.NowPlus != "":
			seconds, _ := p.params[v.NowPlus].(int64)
			return now.Add(time.Duration(seconds) * time.Second)
		case v.Proposal != "":
			return map[string]string{"id": id, "reason": p.reason, "requested_by": p.requestedBy}[v.Proposal]
		case v.Param != "":
			return p.params[v.Param] // 값이 없으면 빈 속성
		}
		return v.Const
	}
	created := map[string]string{}
	for i, e := range action.OntologyEdits {
		props := map[string]any{}
		for name, v := range e.Set {
			props[name] = of(v)
		}
		var err error
		switch {
		case e.Create != "":
			created[e.Create] = r.set.Objects[e.Create].IDPrefix + ":" + id
			markings, fixed := createdMarkings[e.Create]
			if !fixed {
				markings = p.markings
			}
			err = r.insert(ctx, tx, e.Create, created[e.Create], markings, now, props, false)
		case e.Update != "":
			err = r.update(ctx, tx, p.object(e.Update), props, now)
		case e.Link != "":
			end := func(at defs.Endpoint) string {
				if at.Created != "" {
					return created[at.Created]
				}
				return p.object(at.Param)
			}
			from, to := end(e.From), end(e.To)
			if from == "" || to == "" {
				continue // 끝에 적은 선택 파라미터에 값이 없음
			}
			err = link(ctx, tx, e.Link, from, to, now)
		}
		if err != nil {
			return fmt.Errorf("%s의 ontology_edits/%d: %w", action.ID, i, err)
		}
	}
	return nil
}

// insert는 액션이 쓰는 객체 하나를 더함. repeated면 이미 있는 행을 그대로 둠.
func (r *Recorder) insert(ctx context.Context, tx pgx.Tx, typ, id string, markings []string, at time.Time, props map[string]any, repeated bool) error {
	row := maps.Clone(props)
	maps.Copy(row, map[string]any{"id": id, "source_system": sourceSystem, "source_version": at.UTC().Format(versionTime), "observed_at": at, "markings": markings})
	var columns, places []string
	var args []any
	for _, name := range slices.Sorted(maps.Keys(row)) {
		args = append(args, row[name])
		columns, places = append(columns, pgx.Identifier{name}.Sanitize()), append(places, fmt.Sprintf("$%d", len(args)))
	}
	conflict := ""
	if repeated {
		conflict = " ON CONFLICT DO NOTHING"
	}
	_, err := tx.Exec(ctx, fmt.Sprintf("INSERT INTO obj_%s (%s) VALUES (%s)%s", defs.TableName(typ), strings.Join(columns, ", "), strings.Join(places, ", "), conflict), args...)
	return err
}

func (r *Recorder) update(ctx context.Context, tx pgx.Tx, id string, props map[string]any, at time.Time) error {
	row := maps.Clone(props)
	maps.Copy(row, map[string]any{"source_version": at.UTC().Format(versionTime), "observed_at": at})
	args := []any{id}
	var sets []string
	for _, name := range slices.Sorted(maps.Keys(row)) {
		args = append(args, row[name])
		sets = append(sets, fmt.Sprintf("%s = $%d", pgx.Identifier{name}.Sanitize(), len(args)))
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf("UPDATE obj_%s SET %s WHERE id = $1 AND deleted_at IS NULL", defs.TableName(r.set.TypeOf(id)), strings.Join(sets, ", ")), args...)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("고칠 객체가 없음: %s", id)
	}
	return err
}

func link(ctx context.Context, tx pgx.Tx, name, from, to string, at time.Time) error {
	_, err := tx.Exec(ctx, "INSERT INTO "+pgx.Identifier{"link_" + name}.Sanitize()+" (from_id, to_id, source_version, observed_at) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING",
		from, to, at.UTC().Format(versionTime), at)
	return err
}

// event는 제안의 상태가 바뀐 일 하나. 상태마다 한 번이라 다시 온 사건은 더하지 않음.
func event(ctx context.Context, tx pgx.Tx, id, status, refusal, actor string, at time.Time) error {
	_, err := tx.Exec(ctx, "INSERT INTO proposal_event (id, proposal, status, refusal, actor, occurred_at) VALUES ($1, $2, $3, nullif($4, ''), $5, $6) ON CONFLICT DO NOTHING",
		"proposal_event:"+id+":"+status, idPrefix+id, status, refusal, actor, at)
	return err
}
