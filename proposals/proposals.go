// Package proposals는 봇의 제안을 정의에 맞춰 보고 기록한 뒤 승인 게이트에 접수시킴.
// 규칙은 docs/design/proposals.md에 있음.
package proposals

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ai-workkit/bot-approval/signature"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/authz"
	"ontology/defs"
	"ontology/rules"
)

const (
	idPrefix     = "proposal:"
	runPrefix    = "bot_run:"
	sourceSystem = "action"
	recorder     = "svc:ontology"
	versionTime  = "2006-01-02T15:04:05.000000000Z" // 글자 순서가 시각 순서와 같음
)

var (
	ErrNotProposer = errors.New("액션의 proposers에 없는 봇")
	ErrNotApproved = errors.New("approval_id의 제안이 이 봇의 것이 아니거나 승인되지 않음")
	ErrNotFound    = errors.New("없거나 승인할 수 없는 제안")
)

// Submitter는 제안을 받음. bots의 접속은 ontology_api.
type Submitter struct {
	bots    *authz.Bots
	db      *pgxpool.Pool
	set     defs.Set
	actions map[string]defs.Action
	config  rules.Config
	gate    *Gate
	now     func() time.Time
}

func NewSubmitter(bots *authz.Bots, db *pgxpool.Pool, set defs.Set, actions map[string]defs.Action, config rules.Config, gate *Gate) (*Submitter, error) {
	if err := checkActions(actions, config); err != nil {
		return nil, err
	}
	return &Submitter{bots, db, set, actions, config, gate, time.Now}, nil
}

// Receipt는 기록한 제안. Status가 refused면 Refusal과 Reason이 있고, 접수했으면 Card와 Message가 있음.
type Receipt struct {
	ProposalID string         `json:"proposal_id"`
	Status     string         `json:"status"`
	ExpiresAt  int64          `json:"expires_at"`
	Card       string         `json:"card_sha256,omitempty"`
	Message    jsontext.Value `json:"message,omitempty"`
	Refusal    string         `json:"-"`
	Reason     string         `json:"-"`
}

// Submit은 제안을 기록하고 승인 게이트에 접수시킴. 검증 규칙이 거부한 제안도 기록함.
// 오류면 같은 요청을 다시 보내도 됨. 같은 실행의 같은 내용은 제안 하나임.
func (s *Submitter) Submit(ctx context.Context, token, traceparent string, r Request) (Receipt, error) {
	var receipt Receipt
	err := s.bots.As(ctx, token, authz.ScopePropose, r.Action, func(tx pgx.Tx, subject authz.Subject, claims authz.Claims) error {
		var err error
		receipt, err = s.record(ctx, tx, subject, claims, traceparent, r)
		return err
	})
	if err != nil || receipt.Status != "pending" {
		return receipt, err
	}
	// 게이트가 제안을 되읽으므로 커밋한 뒤에 부름
	card, code, err := s.gate.admit(ctx, receipt.ProposalID)
	if err != nil {
		return Receipt{}, err
	}
	if code == "" {
		receipt.Card, receipt.Message = card.SHA256, card.Message
		return receipt, nil
	}
	receipt.Status, receipt.Refusal, receipt.Reason = "refused", "gate:"+code, "승인 게이트가 접수하지 않음"
	return receipt, pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := authz.SeeAll(ctx, tx); err != nil {
			return err
		}
		return event(ctx, tx, receipt.ProposalID, "refused", receipt.Refusal, recorder, s.now())
	})
}

func (s *Submitter) record(ctx context.Context, tx pgx.Tx, subject authz.Subject, claims authz.Claims, traceparent string, r Request) (Receipt, error) {
	action, ok := s.actions[r.Action]
	if !ok {
		return Receipt{}, invalid("정의에 없는 액션임")
	}
	if !slices.Contains(action.Proposers.Bots, strings.TrimPrefix(claims.Subject, "bot:")) {
		return Receipt{}, ErrNotProposer
	}
	if m := traceParent.FindStringSubmatch(traceparent); m == nil || m[1] != claims.TraceID {
		return Receipt{}, invalid("traceparent가 없거나 토큰의 실행과 다름")
	}
	d, err := newDraft(action, s.set, s.config, r)
	if err != nil {
		return Receipt{}, err
	}
	id, err := d.id(claims.Subject, claims.TraceID)
	if err != nil {
		return Receipt{}, err
	}
	markings, err := s.visible(ctx, tx, subject, d.refs)
	if err != nil {
		return Receipt{}, err
	}
	if err := authz.SeeAll(ctx, tx); err != nil {
		return Receipt{}, err
	}
	if claims.ApprovalID != "" {
		var approved bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM obj_proposal WHERE id = $1 AND requested_by = $2 AND status IN ('approved', 'executed', 'failed'))",
			idPrefix+claims.ApprovalID, claims.Subject).Scan(&approved); err != nil {
			return Receipt{}, err
		}
		if !approved {
			return Receipt{}, ErrNotApproved
		}
	}
	// 동시에 온 제안이 서로를 못 보고 중복 검사와 상한을 통과하지 않게 액션마다 하나씩 판정함
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", "proposals:"+action.ID); err != nil {
		return Receipt{}, err
	}
	if known, err := s.known(ctx, tx, id); err != nil || known.ProposalID != "" {
		return known, err
	}

	now := s.now()
	run := runPrefix + claims.TraceID
	bound, refusal, err := s.judge(ctx, tx, d, rules.Input{Params: d.params, Attachments: d.files, Run: run, Proposal: idPrefix + id, Now: now})
	if err != nil {
		return Receipt{}, err
	}
	receipt := Receipt{ProposalID: id, Status: "pending", ExpiresAt: now.Unix() + action.Submission.ExpiresIn}
	person := ""
	if claims.OnBehalfOf != "" {
		person = subject.ID()
	}
	params, err := json.Marshal(d.ordered)
	if err != nil {
		return Receipt{}, err
	}
	attachments, err := json.Marshal(d.attachments)
	if err != nil {
		return Receipt{}, err
	}
	order := make([]string, len(d.ordered))
	for i, p := range d.ordered {
		order[i] = p.Name()
	}
	version := now.UTC().Format(versionTime)
	if _, err := tx.Exec(ctx, `INSERT INTO obj_proposal (id, source_system, source_version, observed_at, markings, action_type, action_type_version,
			params, param_order, target_ref, attachments, reason, bound_sha, run, requested_by, on_behalf_of, traceparent, expires_at, evidence_refs)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)`,
		idPrefix+id, sourceSystem, version, now, markings, action.ID, action.Version, params, order, d.target, attachments, d.reason, bound, run,
		claims.Subject, person, traceparent, time.Unix(receipt.ExpiresAt, 0), append([]string{}, d.evidence...)); err != nil {
		return Receipt{}, err
	}
	if err := link(ctx, tx, "proposed_in", idPrefix+id, run, now); err != nil {
		return Receipt{}, err
	}
	if !action.Target.Creates && s.set.TypeOf(d.target) == action.Target.ObjectType {
		if err := link(ctx, tx, "proposal_targets", idPrefix+id, d.target, now); err != nil {
			return Receipt{}, err
		}
	}
	if refusal != nil {
		receipt.Status, receipt.Refusal, receipt.Reason = "refused", refusal.Code, refusal.Message
		return receipt, event(ctx, tx, id, "refused", receipt.Refusal, recorder, now)
	}
	return receipt, nil
}

// visible은 제안자가 볼 수 있는 객체인지 보고 그 표지를 모음. 제안은 거기 적은 객체보다 넓게 보이면 안 됨.
func (s *Submitter) visible(ctx context.Context, tx pgx.Tx, subject authz.Subject, ids []string) ([]string, error) {
	markings := []string{}
	for _, id := range ids {
		var found []string
		err := tx.QueryRow(ctx, fmt.Sprintf("SELECT o.markings FROM obj_%s o WHERE o.id = $1 AND o.deleted_at IS NULL AND %s",
			defs.TableName(s.set.TypeOf(id)), subject.Filter("o", 2)), id, subject.Markings()).Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, invalid("없거나 볼 수 없는 객체가 있음: %s", id)
		}
		if err != nil {
			return nil, err
		}
		markings = append(markings, found...)
	}
	slices.Sort(markings)
	return slices.Compact(markings), nil
}

// known은 이미 기록한 제안. 없으면 영값.
func (s *Submitter) known(ctx context.Context, tx pgx.Tx, id string) (Receipt, error) {
	r := Receipt{ProposalID: id}
	var expires time.Time
	err := tx.QueryRow(ctx, `SELECT p.status, p.expires_at, coalesce(e.refusal, '') FROM obj_proposal p
		LEFT JOIN proposal_event e ON e.proposal = p.id AND e.status = 'refused' WHERE p.id = $1`, idPrefix+id).Scan(&r.Status, &expires, &r.Refusal)
	if errors.Is(err, pgx.ErrNoRows) {
		return Receipt{}, nil
	}
	r.ExpiresAt = expires.Unix()
	if r.Refusal != "" {
		r.Reason = "이미 거부한 제안임"
	}
	return r, err
}

// judge는 검증 규칙, 묶을 커밋, 상한의 차례로 보고 처음 거부한 이유를 돌려줌.
func (s *Submitter) judge(ctx context.Context, tx pgx.Tx, d draft, in rules.Input) (bound string, refusal *rules.Refusal, err error) {
	store := rules.NewPostgres(tx, s.set)
	for _, check := range d.action.Validation {
		if !slices.Contains(check.Stages, "propose") {
			continue
		}
		if err := rules.Run(ctx, store, s.config, check, in); err != nil {
			if errors.As(err, &refusal) {
				return "", refusal, nil
			}
			return "", nil, err
		}
	}
	if d.action.Submission.BindSHA != "none" {
		if bound, err = currentSHA(ctx, tx, d.action, d.target); err != nil {
			return "", nil, err
		}
		if bound == "" {
			return "", &rules.Refusal{Code: "bound_sha_unknown", Message: "승인에 묶을 커밋을 정하지 못함"}, nil
		}
	}
	var open, today int
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE target_ref = $2 AND (status = 'approved' OR status = 'pending' AND expires_at > $3)),
			count(*) FILTER (WHERE status <> 'refused' AND observed_at > $4)
		FROM obj_proposal WHERE action_type = $1`, d.action.ID, d.target, in.Now, in.Now.Add(-24*time.Hour)).Scan(&open, &today); err != nil {
		return "", nil, err
	}
	switch limits := d.action.Limits; {
	case open >= limits.PerTargetOpenProposals:
		return "", &rules.Refusal{Code: "limit:per_target_open_proposals", Message: "이 대상에 끝나지 않은 제안이 상한만큼 있음"}, nil
	case today >= limits.PerDay:
		return "", &rules.Refusal{Code: "limit:per_day", Message: "24시간의 제안 상한에 닿음"}, nil
	}
	return bound, nil, nil
}

// Proposal은 승인 게이트가 읽는 제안. 형식은 bot-approval의 docs/gate-api.md 「제안 API 응답 형식」.
type Proposal struct {
	ID            string                 `json:"proposal_id"`
	ActionType    string                 `json:"action_type"`
	ActionVersion string                 `json:"action_type_version"`
	Target        string                 `json:"target"`
	Params        signature.Params       `json:"params"`
	Attachments   []signature.Attachment `json:"attachments"`
	Reason        string                 `json:"reason"`
	BoundSHA      string                 `json:"bound_sha"`
	RequestedBy   string                 `json:"requested_by"`
	OnBehalfOf    string                 `json:"on_behalf_of"`
	ExpiresAt     int64                  `json:"expires_at"`
	TraceParent   string                 `json:"traceparent"`
	RecordedAt    int64                  `json:"recorded_at"` // 하루 수 API가 날을 정하는 observed_at. API 서버의 시각
	EvidenceRefs  []string               `json:"-"`
	HistoryFrom   time.Time              `json:"-"` // 이력에 처음 생긴 때. 근거의 이력과 견주도록 DB의 시각
	run           string                 // 제안한 실행의 BotRun ID
}

// Read는 승인을 기다리거나 승인된 제안 하나. 거부하거나 끝난 제안은 승인하지 못하게 ErrNotFound로 답함.
func Read(ctx context.Context, db *pgxpool.Pool, id string) (Proposal, error) {
	var p Proposal
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := authz.SeeAll(ctx, tx); err != nil {
			return err
		}
		var err error
		p, err = readOpen(ctx, tx, id)
		return err
	})
	if err != nil {
		return Proposal{}, err
	}
	return p, nil
}

// readOpen은 authz.SeeAll 뒤의 트랜잭션에서 Read가 돌려줄 제안을 읽음.
func readOpen(ctx context.Context, tx pgx.Tx, id string) (Proposal, error) {
	p := Proposal{ID: id}
	var params, attachments []byte
	var order []string
	var expires, recorded time.Time
	err := tx.QueryRow(ctx, `SELECT action_type, action_type_version, target_ref, params, param_order, attachments, reason, bound_sha, requested_by, on_behalf_of,
			expires_at, traceparent, observed_at, evidence_refs, coalesce((SELECT min(h.valid_from) FROM object_history('obj_proposal', id) h), valid_from), coalesce(run, '')
		FROM obj_proposal WHERE id = $1 AND deleted_at IS NULL AND status IN ('pending', 'approved')`, idPrefix+id).Scan(&p.ActionType, &p.ActionVersion, &p.Target,
		&params, &order, &attachments, &p.Reason, &p.BoundSHA, &p.RequestedBy, &p.OnBehalfOf, &expires, &p.TraceParent,
		&recorded, &p.EvidenceRefs, &p.HistoryFrom, &p.run)
	if errors.Is(err, pgx.ErrNoRows) {
		return Proposal{}, ErrNotFound
	}
	if err != nil {
		return Proposal{}, err
	}
	p.ExpiresAt, p.RecordedAt = expires.Unix(), recorded.Unix()
	if err := json.Unmarshal(attachments, &p.Attachments); err != nil {
		return Proposal{}, err
	}
	p.Params, err = inOrder(params, order)
	return p, err
}

// State는 제안이 지금까지 온 곳. 제안의 내용, 승인자, 외부 ID는 넣지 않음. 외부 ID에는 차단한 대역처럼 파라미터의 값이 들 수 있음.
type State struct {
	ID          string  `json:"proposal_id"`
	Status      string  `json:"status"`
	Refusal     string  `json:"refusal,omitempty"` // 거부하거나 거절하거나 실패한 이유의 코드
	RequestedBy string  `json:"requested_by"`
	OnBehalfOf  string  `json:"on_behalf_of"` // 사람이 요청하지 않았으면 빈 글자
	ExpiresAt   int64   `json:"expires_at,omitempty"`
	Execution   *Result `json:"execution,omitempty"`
}

// Result는 실행기가 확정한 실행의 결과.
type Result struct {
	Result     string `json:"result"`
	ReadbackOK bool   `json:"readback_ok"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at"`
}

// ReadState는 끝난 것까지 제안 하나의 상태. 없거나 지워졌으면 ErrNotFound.
func ReadState(ctx context.Context, db *pgxpool.Pool, id string) (State, error) {
	s := State{ID: id}
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := authz.SeeAll(ctx, tx); err != nil {
			return err
		}
		var expires, started, finished *time.Time
		var result *string
		var readback *bool
		err := tx.QueryRow(ctx, `SELECT p.status, coalesce(e.refusal, ''), p.requested_by, p.on_behalf_of, p.expires_at, x.result, x.readback_ok, x.started_at, x.observed_at
			FROM obj_proposal p LEFT JOIN proposal_event e ON e.proposal = p.id AND e.status = p.status
			LEFT JOIN link_execution_of l ON l.to_id = p.id LEFT JOIN obj_execution x ON x.id = l.from_id
			WHERE p.id = $1 AND p.deleted_at IS NULL`, idPrefix+id).Scan(&s.Status, &s.Refusal, &s.RequestedBy, &s.OnBehalfOf, &expires, &result, &readback, &started, &finished)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if expires != nil {
			s.ExpiresAt = expires.Unix()
		}
		if result != nil {
			s.Execution = &Result{*result, *readback, started.Unix(), finished.Unix()}
		}
		return nil
	})
	if err != nil {
		return State{}, err
	}
	return s, nil
}

// inOrder는 jsonb가 잃은 순서를 되돌림. 카드와 승인 문서의 해시가 정의의 순서로 계산됨.
func inOrder(data []byte, order []string) (signature.Params, error) {
	var stored signature.Params
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, err
	}
	params := signature.Params{}
	for _, name := range order {
		if i := slices.IndexFunc(stored, func(p signature.Param) bool { return p.Name() == name }); i >= 0 {
			params = append(params, stored[i])
		}
	}
	if len(params) != len(stored) {
		return nil, errors.New("제안의 params와 param_order가 어긋남")
	}
	return params, nil
}
