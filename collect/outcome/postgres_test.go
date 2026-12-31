//go:build integration

package outcome

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/actionlog"
	"ontology/internal/pgtest"
)

const day = 24 * time.Hour

type env struct {
	*testing.T
	api, analyst, admin *pgxpool.Pool
	now                 time.Time
}

func connect(t *testing.T, user string) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig("")
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = pgtest.Database
	if user != "" {
		config.ConnConfig.User, config.ConnConfig.Password = user, pgtest.Password
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestOutcomesPostgres(t *testing.T) {
	pgtest.Deploy(t)
	api, analyst, admin := connect(t, "ontology_api"), connect(t, "ontology_analyst"), connect(t, "")
	for name, test := range map[string]func(env){
		"오차단_해제":     testWrongBlock,
		"머지_전_반영":    testAppliedBeforeMerge,
		"14일_안_되돌림":  testReverted,
		"내보내기":       testExport,
		"겹친_판정":      testConcurrent,
		"안전하지_않은_접속": testUnprotected,
	} {
		t.Run(name, func(t *testing.T) {
			e := env{t, api, analyst, admin, time.Now().Truncate(time.Second)}
			e.exec(`DO $$ DECLARE t regclass; BEGIN
				FOR t IN SELECT oid FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'p') AND NOT relispartition
					AND (relname ~ '^(obj|link)_' OR relname IN ('repo_access', 'proposal_event', 'action_ref', 'action_log'))
				LOOP EXECUTE format('TRUNCATE %s', t); END LOOP;
				UPDATE action_log_head SET seq = 0, hash = decode(repeat('00', 32), 'hex'); END $$`)
			e.object("team", "team:a", "{}", "{}")
			e.repo("repo:1", "private", "{repo:1}")
			test(e)
			if err := admin.AcquireFunc(t.Context(), func(c *pgxpool.Conn) error {
				report, err := actionlog.Verify(t.Context(), c.Conn(), actionlog.Point{}, nil, true)
				if len(report.Breaks) > 0 {
					t.Errorf("연쇄의 어긋남 %+v", report.Breaks)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func (e env) exec(sql string, args ...any) {
	e.Helper()
	if _, err := e.admin.Exec(e.Context(), sql, args...); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
}

func (e env) object(table, id, markings, properties string) {
	e.Helper()
	e.exec(fmt.Sprintf(`INSERT INTO obj_%[1]s SELECT (jsonb_populate_record(NULL::obj_%[1]s, jsonb_build_object('id', $1::text, 'source_system', 'test',
		'source_version', '1', 'observed_at', now(), 'markings', $2::text::text[], 'valid_from', now()) || $3::text::jsonb)).*`, table), id, markings, properties)
}

func (e env) repo(id, visibility, markings string) {
	e.Helper()
	e.object("repo", id, markings, fmt.Sprintf(`{"visibility": %q}`, visibility))
	e.exec("INSERT INTO repo_access VALUES ($1, $2, '{}', now())", id, visibility)
}

func (e env) link(name, from, to string) {
	e.Helper()
	e.exec("INSERT INTO link_"+name+" (from_id, to_id, source_version, observed_at) VALUES ($1, $2, '1', now())", from, to)
}

// ran은 ago 전에 1분 걸려 끝난 실행과 그 제안. result가 비면 실행이 없음.
func (e env) ran(id, action, params, markings, result string, ago time.Duration) {
	e.Helper()
	finished := e.now.Add(-ago)
	e.exec(`INSERT INTO obj_proposal (id, source_system, source_version, observed_at, markings, action_type, params, run)
		VALUES ('proposal:' || $1, 'action', '1', $2, $3::text::text[], $4, $5::text::jsonb, 'bot_run:trace-' || $1)`, id, finished, markings, action, params)
	if result == "" {
		return
	}
	e.exec(`INSERT INTO obj_execution (id, source_system, source_version, observed_at, markings, proposal, started_at, result)
		VALUES ('execution:' || $1, 'action', '1', $2::timestamptz, $3::text::text[], 'proposal:' || $1, $2::timestamptz - interval '1 minute', $4)`, id, finished, markings, result)
	e.exec(`INSERT INTO proposal_event (id, proposal, status, actor, occurred_at) VALUES ('proposal_event:' || $1, 'proposal:' || $1, $2, 'svc:guard', now())`,
		id, map[string]string{"succeeded": "executed", "failed": "failed"}[result])
}

func (e env) record() map[string]int64 {
	e.Helper()
	added, err := Record(e.Context(), e.api)
	if err != nil {
		e.Fatal(err)
	}
	return added
}

// judged는 판정마다 대상, 값, 정해진 때(며칠 전), 표지.
func (e env) judged(kind string, want ...string) {
	e.Helper()
	rows, err := e.admin.Query(e.Context(), `SELECT concat_ws(' ', o.subject, o.value, round(extract(epoch FROM $2::timestamptz - o.decided_at) / 86400, 1), o.markings)
		FROM obj_outcome o JOIN link_outcome_of l ON l.from_id = o.id AND l.to_id = o.subject
		WHERE o.kind = $1 AND o.decided_by = 'rule' AND o.source_system = 'action' ORDER BY o.id`, kind, e.now)
	if err != nil {
		e.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			e.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil || !slices.Equal(got, want) {
		e.Errorf("%s: 판정 %q, 기대값 %q, 오류 %v", kind, got, want, err)
	}
}

func testWrongBlock(e env) {
	block := func(id string) { e.ran(id, "block_ip", `{"cidr": "203.0.113.0/24"}`, "{team:a}", "succeeded", 3*day) }
	unblock := func(id, of, cause, result string) {
		e.ran(id, "unblock_ip", fmt.Sprintf(`{"ip_block": "ip_block:%s", "cause": %q}`, of, cause), "{security}", result, 1*day)
	}
	for _, id := range []string{"wrong", "ended", "failed", "waiting", "kept"} {
		block(id)
	}
	unblock("u1", "wrong", "false_positive", "succeeded")
	unblock("u2", "ended", "threat_ended", "succeeded")
	unblock("u3", "failed", "false_positive", "failed")
	unblock("u4", "waiting", "false_positive", "")
	unblock("u5", "gateway-1", "false_positive", "succeeded") // 액션이 만들지 않은 차단
	e.ran("issue", "create_issue", "{}", "{}", "succeeded", 3*day)
	unblock("u6", "issue", "false_positive", "succeeded") // 차단이 아닌 제안
	if added := e.record(); added["wrong_block"] != 1 {
		e.Errorf("더한 수 %v", added)
	}
	const want = "proposal:wrong true 1.0 {security,team:a}"
	e.judged("wrong_block", want)
	if added := e.record(); added["wrong_block"] != 0 {
		e.Errorf("다시 돌렸을 때 더한 수 %v", added)
	}
	e.judged("wrong_block", want)
}

func testAppliedBeforeMerge(e env) {
	merged := fmt.Sprintf(`{"state": "merged", "merged_at": %q}`, e.now.Add(-2*day).Format(time.RFC3339))
	e.object("pull_request", "pr:1#1", "{repo:1}", merged)
	e.object("pull_request", "pr:1#2", "{repo:1}", `{"state": "open"}`)
	for id, f := range map[string]struct{ applied, pr string }{
		"yes": {"true", "pr:1#1"}, "no": {"false", "pr:1#1"}, "unscored": {"null", "pr:1#1"}, "open": {"true", "pr:1#2"},
	} {
		e.object("finding", "finding:"+id, "{repo:1,security}", `{"applied_before_merge": `+f.applied+`}`)
		e.link("finding_on", "finding:"+id, f.pr)
	}
	e.record()
	want := []string{"finding:no false 2.0 {repo:1,security}", "finding:yes true 2.0 {repo:1,security}"}
	e.judged("applied_before_merge", want...)
	// 뒤에 채점한 것은 다음에 판정하고 앞의 판정은 바꾸지 않음
	e.exec("UPDATE obj_finding SET applied_before_merge = true WHERE id IN ('finding:unscored', 'finding:no')")
	e.record()
	e.judged("applied_before_merge", append(want[:1:1], "finding:unscored true 2.0 {repo:1,security}", want[1])...)
}

func testReverted(e env) {
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		e.object("service", "service:"+id, "{}", "{}")
	}
	promote := func(id, service, digest string, ago time.Duration) {
		e.Helper()
		e.ran(id, "promote_deploy", fmt.Sprintf(`{"service": "service:%s", "from_env": "staging", "to_env": "production", "image_digest": %q}`, service, digest), "{}", "succeeded", ago)
	}
	rollback := func(id, service, env, digest, result string, ago time.Duration) {
		e.Helper()
		e.ran(id, "rollback_deploy", fmt.Sprintf(`{"service": "service:%s", "env": %q, "image_digest": %q}`, service, env, digest), "{team:a}", result, ago)
	}
	deploy := func(id, service, env, digest string, ago time.Duration, back string) {
		e.Helper()
		e.object("deploy", "deploy:"+id, "{security}", fmt.Sprintf(`{"env": %q, "image_digest": "sha256:%s", "started_at": %q, "rolled_back_at": %s}`,
			env, digest, e.now.Add(-ago).Format(time.RFC3339), back))
		e.link("deploy_of", "deploy:"+id, "service:"+service)
	}
	at := func(ago time.Duration) string { return `"` + e.now.Add(-ago).Format(time.RFC3339) + `"` }

	promote("action", "a", "d1", 20*day) // 액션으로 되돌림
	rollback("r1", "a", "production", "d0", "succeeded", 6*day)
	promote("late", "b", "d1", 20*day) // 14일이 지나 되돌림
	deploy("late", "b", "production", "d1", 20*day, at(6*day-time.Second))
	promote("tool", "c", "d1", 20*day) // 배포 도구에서 되돌림
	deploy("tool", "c", "production", "d1", 20*day, at(10*day))
	promote("kept", "d", "d1", 20*day)
	deploy("kept", "d", "production", "d1", 20*day, "null")
	rollback("r2", "d", "staging", "d0", "succeeded", 19*day)     // 다른 환경
	rollback("r3", "d", "production", "d0", "failed", 19*day)     // 실패함
	rollback("r4", "d", "production", "d1", "succeeded", 19*day)  // 같은 이미지
	rollback("r5", "e", "production", "d0", "succeeded", 19*day)  // 다른 서비스
	promote("unseen", "f", "d1", 20*day)                          // 낸 배포를 보지 못함
	deploy("old", "f", "production", "d1", 30*day, at(29*day))    // 승격 전의 배포
	deploy("other", "f", "production", "d2", 20*day, "null")      // 다른 이미지
	promote("young", "g", "d1", 13*day)                           // 14일이 지나지 않음
	deploy("young", "g", "production", "d1", 13*day, "null")      //
	promote("first", "h", "d1", 20*day)                           // 다음 승격이 되돌려짐
	deploy("first", "h", "production", "d1", 20*day, "null")      //
	promote("second", "h", "d2", 18*day)                          //
	deploy("second", "h", "production", "d2", 18*day, at(17*day)) //
	deploy("again", "h", "production", "d1", 17*day, at(16*day))  // 다음 승격 뒤의 일은 다음 승격의 것임
	rollback("r6", "h", "production", "d0", "succeeded", 15*day)
	rollback("r0", "d", "production", "d0", "succeeded", 21*day) // 승격 전에 되돌림
	deploy("stage", "d", "staging", "d1", 19*day, at(18*day))    // 다른 환경의 배포
	e.ran("denied", "promote_deploy", `{"service": "service:a", "to_env": "production", "image_digest": "d9"}`, "{}", "", 21*day)
	e.record()
	e.judged("reverted_within_14d",
		"proposal:action true 6.0 {team:a}",
		"proposal:first false 6.0 {security}",
		"proposal:kept false 6.0 {security}",
		"proposal:late false 6.0 {security}",
		"proposal:second true 17.0 {security,team:a}",
		"proposal:tool true 10.0 {security}")
}

func testExport(e env) {
	for id, markings := range map[string]string{"b1": "{}", "b2": "{security}"} {
		e.ran(id, "block_ip", "{}", markings, "succeeded", 3*day)
		e.ran("u-"+id, "unblock_ip", fmt.Sprintf(`{"ip_block": "ip_block:%s", "cause": "false_positive"}`, id), "{}", "succeeded", 1*day)
	}
	for _, id := range []string{"2", "3"} {
		e.repo("repo:"+id, "public", "{}")
		e.object("pull_request", "pr:"+id+"#1", "{}", `{"merged_at": "2026-12-01T00:00:00Z"}`)
		e.object("finding", "finding:"+id, "{}", `{"applied_before_merge": false}`)
		e.link("finding_on", "finding:"+id, "pr:"+id+"#1")
	}
	if added := e.record(); added["wrong_block"] != 2 || added["applied_before_merge"] != 2 {
		e.Fatalf("더한 수 %v", added)
	}
	e.exec("UPDATE obj_finding SET markings = '{repo:3}' WHERE id = 'finding:3'") // 기록한 뒤 비공개가 됨
	var out bytes.Buffer
	if err := Export(e.Context(), e.analyst, &out); err != nil {
		e.Fatal(err)
	}
	want := `{"id":"outcome:applied_before_merge:finding:2","trace_id":"","subject":"finding:2","kind":"applied_before_merge","value":false,"decided_by":"rule","decided_at":"2026-12-01T00:00:00Z"}
{"id":"outcome:wrong_block:proposal:b1","trace_id":"trace-b1","subject":"proposal:b1","kind":"wrong_block","value":true,"decided_by":"rule","decided_at":"` + e.now.Add(-day).UTC().Format(time.RFC3339) + `"}
`
	if out.String() != want {
		e.Errorf("내보낸 것\n%s기대값\n%s", &out, want)
	}
}

func testConcurrent(e env) {
	e.ran("b1", "block_ip", "{}", "{}", "succeeded", 3*day)
	e.ran("u1", "unblock_ip", `{"ip_block": "ip_block:b1", "cause": "false_positive"}`, "{}", "succeeded", 1*day)
	done := make(chan int64)
	for range 4 {
		go func() {
			added, err := Record(e.Context(), e.api)
			if err != nil {
				e.Error(err)
			}
			done <- added["wrong_block"]
		}()
	}
	if sum := <-done + <-done + <-done + <-done; sum != 1 {
		e.Errorf("동시에 돌려 더한 수 %d", sum)
	}
	e.judged("wrong_block", "proposal:b1 true 1.0 {}")
}

func testUnprotected(e env) {
	if _, err := Record(e.Context(), e.admin); err == nil {
		e.Error("행 보안을 받지 않는 접속으로 기록함")
	}
	for role, db := range map[string]*pgxpool.Pool{"관리자": e.admin, "ontology_api": e.api} {
		if err := Export(e.Context(), db, &bytes.Buffer{}); err == nil {
			e.Errorf("%s 접속으로 내보냄", role)
		}
	}
}
