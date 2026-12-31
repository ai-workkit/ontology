// Package outcome은 끝난 결정이 나중에 맞았는지를 규칙으로 판정해 Outcome으로 기록하고 내보냄.
// 규칙과 kind의 이름은 docs/design/outcomes.md에 있음.
package outcome

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/authz"
)

const versionTime = "2006-01-02T15:04:05.000000000Z" // 글자 순서가 시각 순서와 같음

// rule은 판정 하나. candidates는 (대상, 값, 정해진 시각, 표지)를 읽고, 이미 판정한 대상도 낼 수 있음.
type rule struct {
	kind       string
	candidates string
}

// executed는 실행에 성공한 제안과 그 실행의 시각.
const executed = `WITH executed AS (
	SELECT p.id, p.action_type, p.params, p.markings, e.started_at, e.observed_at AS finished_at
	  FROM obj_proposal p JOIN obj_execution e ON e.proposal = p.id AND e.result = 'succeeded'
	 WHERE p.status = 'executed'
)`

var rules = []rule{
	// 오차단으로 푼 차단. 액션이 만들지 않은 차단에는 판정할 제안이 없음
	{"wrong_block", executed + `
SELECT b.id, true, min(u.finished_at), array_agg(DISTINCT m) FILTER (WHERE m IS NOT NULL)
  FROM executed u JOIN executed b ON b.action_type = 'block_ip' AND u.params->>'ip_block' = 'ip_block:' || substr(b.id, length('proposal:') + 1)
  LEFT JOIN LATERAL unnest(b.markings || u.markings) m ON true
 WHERE u.action_type = 'unblock_ip' AND u.params->>'cause' = 'false_positive'
 GROUP BY b.id`},
	// 지적이 머지 전에 반영됐는지. 값은 리뷰 채점이 파생 속성에 씀
	{"applied_before_merge", `
SELECT f.id, f.applied_before_merge, p.merged_at, array(SELECT DISTINCT unnest(f.markings || p.markings) ORDER BY 1)
  FROM obj_finding f JOIN link_finding_on l ON l.from_id = f.id JOIN obj_pull_request p ON p.id = l.to_id
 WHERE f.deleted_at IS NULL AND f.applied_before_merge IS NOT NULL AND p.merged_at IS NOT NULL`},
	// 승격한 배포를 14일 안에 되돌렸는지. 다음 승격이 있으면 그 뒤의 되돌림은 다음 승격의 것임
	// 되돌리지 않았다는 판정은 승격이 낸 배포를 보았고 14일이 지났을 때만 함
	{"reverted_within_14d", executed + `, promotion AS (
	SELECT e.*, e.finished_at + interval '14 days' AS until, e.params->>'service' AS service, e.params->>'to_env' AS env, e.params->>'image_digest' AS digest,
	       lead(e.started_at, 1, 'infinity') OVER (PARTITION BY e.params->>'service', e.params->>'to_env' ORDER BY e.started_at, e.id) AS next
	  FROM executed e WHERE e.action_type = 'promote_deploy'
), seen AS (
	SELECT p.id, d.rolled_back_at AS at, d.markings
	  FROM promotion p JOIN link_deploy_of l ON l.to_id = p.service JOIN obj_deploy d ON d.id = l.from_id
	 WHERE d.env = p.env AND regexp_replace(d.image_digest, '^sha256:', '') = p.digest AND d.started_at >= p.started_at AND d.started_at < p.next
	UNION ALL
	SELECT p.id, r.finished_at, r.markings
	  FROM promotion p JOIN executed r ON r.action_type = 'rollback_deploy' AND r.params->>'service' = p.service AND r.params->>'env' = p.env
	 WHERE r.started_at >= p.started_at AND r.started_at < p.next AND r.params->>'image_digest' <> p.digest
), decided AS (
	SELECT p.id, p.until, p.markings || (SELECT coalesce(array_agg(m), '{}') FROM seen s, unnest(s.markings) m WHERE s.id = p.id) AS markings,
	       (SELECT min(s.at) FROM seen s WHERE s.id = p.id AND s.at <= p.until) AS reverted, EXISTS (SELECT FROM seen s WHERE s.id = p.id) AS deployed
	  FROM promotion p
)
SELECT id, reverted IS NOT NULL, coalesce(reverted, until), array(SELECT DISTINCT unnest(markings) ORDER BY 1)
  FROM decided WHERE reverted IS NOT NULL OR deployed AND until < now()`},
}

// Record는 새로 정해진 판정을 기록하고 kind마다 더한 수를 돌려줌. db는 ontology_api로 접속한 풀.
// 같은 대상의 같은 kind는 한 번만 기록하고 나중에 바꾸지 않음.
func Record(ctx context.Context, db *pgxpool.Pool) (map[string]int64, error) {
	added := map[string]int64{}
	now := time.Now()
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := authz.SeeAll(ctx, tx); err != nil {
			return err
		}
		for _, r := range rules {
			tag, err := tx.Exec(ctx, `WITH added AS (
				INSERT INTO obj_outcome (id, source_system, source_version, observed_at, markings, subject, kind, value, decided_by, decided_at)
				SELECT 'outcome:' || $1 || ':' || c.subject, 'action', $2, $3::timestamptz, coalesce(c.markings, '{}'), c.subject, $1, to_jsonb(c.value), 'rule', c.decided_at
				  FROM (`+r.candidates+`) c (subject, value, decided_at, markings)
				 WHERE NOT EXISTS (SELECT FROM obj_outcome o WHERE o.id = 'outcome:' || $1 || ':' || c.subject)
				ON CONFLICT DO NOTHING RETURNING id, subject)
				INSERT INTO link_outcome_of (from_id, to_id, source_version, observed_at) SELECT id, subject, $2, $3 FROM added`,
				r.kind, now.UTC().Format(versionTime), now)
			if err != nil {
				return fmt.Errorf("%s: %w", r.kind, err)
			}
			added[r.kind] = tag.RowsAffected()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

// judged는 내보내는 판정 한 줄. 바꾸면 bot-record의 변환과 docs/design/outcomes.md의 형식을 함께 고침.
type judged struct {
	ID        string         `json:"id"` // 판정마다 하나라 다시 읽어도 같은 score가 됨
	TraceID   string         `json:"trace_id"`
	Subject   string         `json:"subject"`
	Kind      string         `json:"kind"`
	Value     jsontext.Value `json:"value"`
	DecidedBy string         `json:"decided_by"`
	DecidedAt time.Time      `json:"decided_at"`
}

// Export는 표지가 없는 판정을 모두 정해진 시각의 순서로 한 줄에 하나씩 씀. db는 ontology_analyst로 접속한 풀.
// 받는 쪽은 표지를 거르지 않으므로, 행 보안이 표지 없는 것만 보여 주는 역할이 아니면 거부함.
// 링크는 양 끝이 보여야 보이므로 기록한 뒤 비공개가 된 대상의 판정도 빠짐. 읽다가 실패하면 아무것도 쓰지 않음.
func Export(ctx context.Context, db *pgxpool.Pool, w io.Writer) error {
	var analyst bool
	if err := db.QueryRow(ctx, "SELECT current_user = 'ontology_analyst' AND row_security_active('public.obj_outcome')").Scan(&analyst); err != nil {
		return err
	}
	if !analyst {
		return errors.New("ontology_analyst로 접속해야 함")
	}
	rows, err := db.Query(ctx, `SELECT o.id, coalesce(substr(p.run, length('bot_run:') + 1), ''), o.subject, o.kind, o.value, o.decided_by, o.decided_at
		FROM obj_outcome o JOIN link_outcome_of l ON l.from_id = o.id LEFT JOIN obj_proposal p ON p.id = o.subject WHERE o.deleted_at IS NULL ORDER BY o.decided_at, o.id COLLATE "C"`)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	var j judged
	var value []byte
	if _, err := pgx.ForEachRow(rows, []any{&j.ID, &j.TraceID, &j.Subject, &j.Kind, &value, &j.DecidedBy, &j.DecidedAt}, func() error {
		j.Value, j.DecidedAt = value, j.DecidedAt.UTC()
		line, err := json.Marshal(j)
		out.Write(append(line, '\n'))
		return err
	}); err != nil {
		return err
	}
	_, err = out.WriteTo(w)
	return err
}
