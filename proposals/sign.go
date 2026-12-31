package proposals

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ai-workkit/bot-approval/signature"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/authz"
	"ontology/defs"
	"ontology/rules"
)

// ErrCommitUnknown은 승인에 묶을 대상의 지금 커밋을 온톨로지가 모른다는 뜻.
var ErrCommitUnknown = errors.New("대상의 지금 커밋을 모름")

// SignCheck는 서명 직전에 제안 하나를 다시 판정한 결과. 형식은 bot-approval의 docs/gate-api.md 「서명 직전 확인 API」.
type SignCheck struct {
	ID            string   `json:"proposal_id"`
	ActionVersion string   `json:"action_type_version"`
	Checked       []string `json:"checked"`     // 돌린 규칙. 돌리지 못한 규칙은 없음
	Refused       string   `json:"refused"`     // 어긋난 규칙. 뒤의 규칙은 돌리지 않음
	CurrentSHA    string   `json:"current_sha"` // 묶을 커밋이 없는 액션이면 빈 글자
	Stale         bool     `json:"stale"`
}

// SignChecker는 서명 직전에 제안을 다시 판정함. db의 접속은 ontology_api.
type SignChecker struct {
	db      *pgxpool.Pool
	set     defs.Set
	actions map[string]defs.Action
	config  rules.Config
	now     func() time.Time
}

// NewSignChecker의 actions와 config는 NewSubmitter가 확인한 것.
func NewSignChecker(db *pgxpool.Pool, set defs.Set, actions map[string]defs.Action, config rules.Config) *SignChecker {
	return &SignChecker{db, set, actions, config, time.Now}
}

// Check는 제안의 sign 단계 규칙과 대상의 지금 커밋을 다시 봄. 기록한 판정과 커밋은 쓰지 않음.
// stale은 별명 o인 객체가 신선도 목표를 넘겼는지 보는 SQL 식. 다시 읽지 않는 유형이면 NULL.
func (s *SignChecker) Check(ctx context.Context, id string, stale func(defs.Object) string) (SignCheck, error) {
	out := SignCheck{ID: id, Checked: []string{}}
	// 규칙과 커밋이 같은 때의 상태를 보게 함
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := authz.SeeAll(ctx, tx); err != nil {
			return err
		}
		p, err := readOpen(ctx, tx, id)
		if err != nil {
			return err
		}
		action, ok := s.actions[p.ActionType]
		if !ok || action.Version != p.ActionVersion {
			return ErrActionChanged
		}
		out.ActionVersion = action.Version
		store := reads{rules.NewPostgres(tx, s.set), map[string]bool{}}
		if action.Submission.BindSHA != "none" {
			if out.CurrentSHA, err = currentSHA(ctx, tx, action, p.Target); err != nil {
				return err
			}
			if out.CurrentSHA == "" {
				return ErrCommitUnknown
			}
			store.seen[p.Target] = true
		}
		in := rules.Input{Params: ruleParams(p.Params), Run: p.run, Proposal: idPrefix + id, Now: s.now()}
		for _, check := range action.Validation {
			if !slices.Contains(check.Stages, "sign") {
				continue
			}
			err := rules.Run(ctx, store, s.config, check, in)
			if errors.Is(err, rules.ErrNoAttachment) {
				continue // 첨부는 해시만 저장함
			}
			if refusal := (*rules.Refusal)(nil); errors.As(err, &refusal) {
				out.Checked, out.Refused = append(out.Checked, check.ID), check.ID
				break
			}
			if err != nil {
				return err
			}
			out.Checked = append(out.Checked, check.ID)
		}
		out.Stale, err = store.stale(ctx, tx, s.set, stale)
		return err
	})
	if err != nil {
		return SignCheck{}, err
	}
	return out, nil
}

// currentSHA는 대상의 지금 커밋. 온톨로지가 알 수 없으면 빈 글자.
func currentSHA(ctx context.Context, tx pgx.Tx, action defs.Action, target string) (string, error) {
	if action.Submission.BindSHA != "repo_head" || action.Target.ObjectType != "PullRequest" {
		return "", nil
	}
	var sha string
	err := tx.QueryRow(ctx, "SELECT coalesce(head_sha, '') FROM obj_pull_request WHERE id = $1 AND deleted_at IS NULL", target).Scan(&sha)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !shaValue.MatchString(sha) {
		return "", nil
	}
	return sha, err
}

// ruleParams는 기록한 파라미터를 규칙이 읽는 모양으로 되돌림.
func ruleParams(params signature.Params) map[string]any {
	values := map[string]any{}
	for _, p := range params {
		if n, ok := p.IntValue(); ok {
			values[p.Name()] = n
		} else if list, ok := p.ListValue(); ok {
			values[p.Name()] = list
		} else {
			values[p.Name()], _ = p.StringValue()
		}
	}
	return values
}

// reads는 규칙이 읽은 객체의 ID를 모으는 저장소. 링크는 떠나는 쪽 객체와 함께 쓰이므로 그 객체를 읽은 것으로 봄.
type reads struct {
	rules.Postgres
	seen map[string]bool
}

func (r reads) Objects(ctx context.Context, typ string, where map[string]any, props ...string) ([]rules.Object, error) {
	found, err := r.Postgres.Objects(ctx, typ, where, props...)
	for _, o := range found {
		r.seen[o.ID] = true
	}
	return found, err
}

func (r reads) LinkTargets(ctx context.Context, link, from string) ([]string, error) {
	r.seen[from] = true
	return r.Postgres.LinkTargets(ctx, link, from)
}

func (r reads) LinkSources(ctx context.Context, link, to string) ([]string, error) {
	found, err := r.Postgres.LinkSources(ctx, link, to)
	for _, id := range found {
		r.seen[id] = true
	}
	return found, err
}

// stale은 읽은 객체 가운데 하나라도 신선도 목표를 넘겼는지 봄.
func (r reads) stale(ctx context.Context, tx pgx.Tx, set defs.Set, expression func(defs.Object) string) (bool, error) {
	byType := map[string][]string{}
	for id := range r.seen {
		if typ := set.TypeOf(id); typ != "" {
			byType[typ] = append(byType[typ], id)
		}
	}
	for typ, ids := range byType {
		var late bool
		if err := tx.QueryRow(ctx, fmt.Sprintf("SELECT coalesce(bool_or(%s), false) FROM obj_%s o WHERE o.id = ANY ($1)",
			expression(set.Objects[typ]), defs.TableName(typ)), ids).Scan(&late); err != nil || late {
			return late, err
		}
	}
	return false, nil
}
