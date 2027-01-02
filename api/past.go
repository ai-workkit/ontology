package api

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"ontology/authz"
	"ontology/proposals"
)

const maxPast = 5

// past는 같은 액션과 같은 대상의 끝난 제안 하나. 사람과 제안의 내용은 넣지 않음. 규칙은 docs/design/proposals.md 「같은 대상의 지난 제안」.
type past struct {
	EndedAt   int64          `json:"ended_at"`
	Status    string         `json:"status"`
	Refusal   string         `json:"refusal,omitempty"`
	Execution *pastExecution `json:"execution,omitempty"`
	Outcomes  jsontext.Value `json:"outcomes"` // kind와 value의 목록
}

type pastExecution struct {
	Result     string `json:"result"`
	ReadbackOK bool   `json:"readback_ok"`
}

// pastSQL의 매개변수는 표지, 보고 있는 제안, 액션, 대상, 상한.
func pastSQL(s authz.Subject) string {
	return fmt.Sprintf(`SELECT v.occurred_at, p.status, coalesce(v.refusal, ''), x.result, x.readback_ok,
			(SELECT coalesce(jsonb_agg(jsonb_build_object('kind', o.kind, 'value', o.value) ORDER BY o.kind), '[]')
				FROM link_outcome_of m JOIN obj_outcome o ON o.id = m.from_id WHERE m.to_id = p.id AND o.deleted_at IS NULL AND %[3]s)
		FROM obj_proposal p JOIN proposal_event v ON v.proposal = p.id AND v.status = p.status
		LEFT JOIN (link_execution_of l JOIN obj_execution x ON x.id = l.from_id AND %[2]s) ON l.to_id = p.id
		WHERE p.id <> 'proposal:' || $2 AND p.action_type = $3 AND p.target_ref = $4 AND p.status IN ('rejected', 'expired', 'executed', 'failed')
			AND p.deleted_at IS NULL AND %[1]s
		ORDER BY v.occurred_at DESC, p.id LIMIT $5`, s.Filter("p", 1), s.Filter("x", 1), s.Filter("o", 1))
}

func readPast(ctx context.Context, tx pgx.Tx, s authz.Subject, now proposals.Proposal) ([]past, error) {
	rows, err := tx.Query(ctx, pastSQL(s), s.Markings(), now.ID, now.ActionType, now.Target, maxPast)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (past, error) {
		var p past
		var ended time.Time
		var result *string
		var readback *bool
		if err := row.Scan(&ended, &p.Status, &p.Refusal, &result, &readback, &p.Outcomes); err != nil {
			return past{}, err
		}
		p.EndedAt = ended.Unix()
		if result != nil {
			p.Execution = &pastExecution{Result: *result, ReadbackOK: readback != nil && *readback}
		}
		return p, nil
	})
}
