//go:build integration

package api

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"ontology/authz"
	"ontology/defs"
	"ontology/internal/pgtest"
)

type storedEnv struct {
	env
	bots    *authz.Bots
	key     botKey
	queries map[string]defs.Query
}

func TestStoredQueriesPostgres(t *testing.T) {
	pgtest.Deploy(t)
	api, admin := connect(t, "ontology_api"), connect(t, "")
	roles := read(t, "../authz/testdata/roles.json", authz.ReadConfig)
	roles.Markings["data:customer"] = []string{"team:data-access"}
	key := readBotKey(t)
	tests := map[string]func(storedEnv){
		"느린_엔드포인트":  testSlowEndpoints,
		"업무_보드":     testBoard,
		"업무_보드의_방":  testBoardThreads,
		"볼_수_없는_객체": testStoredHidden,
		"결과_상한":     testStoredLimit,
		"시간_상한":     testStoredTimeout,
		"검색의_숨은_객체": testSearchHidden,
		"검색의_범위":    testSearchScope,
		"검색의_로그":    testSearchLog,
		"봇의_범위":     testStoredScope,
	}
	maps.Copy(tests, impactTests)
	maps.Copy(tests, suggestTests)
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			e := storedEnv{env: env{t, api, admin, authz.NewDecider(api, roles)}, key: key, queries: storedDefinitions(t)}
			e.exec(`DO $$ DECLARE t regclass; BEGIN
				FOR t IN SELECT oid FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'p') AND NOT relispartition
					AND (relname ~ '^(obj|link)_' AND relname !~ '_(proposal|approval|execution|outcome)' OR relname IN ('repo_access', 'channel_access'))
				LOOP EXECUTE format('TRUNCATE %s', t); END LOOP; END $$`)
			var err error
			if e.bots, err = authz.NewBots(e.decider, key.public, []string{"slack:T1"}); err != nil {
				t.Fatal(err)
			}
			e.requester("person:1", "U1")
			test(e)
		})
	}
}

// requester는 Slack 계정이 있어 봇에 요청할 수 있는 사람.
func (e storedEnv) requester(id, slack string, teams ...string) {
	e.Helper()
	e.person(id, teams...)
	e.exec("UPDATE obj_person SET slack_user_id = $2 WHERE id = $1", id, slack)
}

// ask는 slack 계정이 요청한 봇이 질의 하나를 부른 결과. claims는 토큰에서 바꿀 값.
func (e storedEnv) ask(slack, query string, claims map[string]any) (int, string) {
	e.Helper()
	name, _, _ := strings.Cut(query, "?")
	token := map[string]any{"scope": "query", "queries": []string{name}, "on_behalf_of": "slack:T1/" + slack, "act_chain": []string{"slack:T1/" + slack, "bot:ops-board"}}
	maps.Copy(token, claims)
	r := httptest.NewRequest(http.MethodGet, storedPath+query, nil)
	r.Header.Set("Authorization", "Bearer "+e.key.token(e.T, token))
	w := httptest.NewRecorder()
	storedMux(e.bots, newStored(e.T, e.queries), slog.New(slog.NewTextHandler(e.Output(), nil))).ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (e storedEnv) found(query string) page {
	e.Helper()
	status, got := e.ask("U1", query, nil)
	var p page
	if err := json.Unmarshal([]byte(got), &p); status != 200 || err != nil || p.Next != "" {
		e.Fatalf("%s: 응답 %d %s", query, status, got)
	}
	return p
}

func (e storedEnv) finds(query, want string) {
	e.Helper()
	if got := e.found(query).ids(); got != want {
		e.Errorf("%s: %q, 기대값 %q", query, got, want)
	}
}

func (e storedEnv) answers(query string, claims map[string]any, status int, want string) {
	e.Helper()
	if code, got := e.ask("U1", query, claims); code != status || got != want {
		e.Errorf("%s: 응답 %d %s, 기대값 %d %s", query, code, got, status, want)
	}
}

func testSlowEndpoints(e storedEnv) {
	for id, hours := range map[string]int{"few": 23, "enough": 24, "most": 336} {
		e.object("endpoint", "endpoint:"+id, "{}", fmt.Sprintf(`{"service": "api", "method": "GET", "route": "/%s", "slow_hours_14d": %d, "p50_ms_by_hour": {"2026-12-21T01:00:00Z": 900}}`, id, hours))
	}
	e.object("endpoint", "endpoint:unknown", "{}", `{"service": "api"}`)
	e.finds("slow-endpoints", "most enough")
	e.finds("slow-endpoints?min_hours=23", "most enough few")
	e.finds("slow-endpoints?min_hours=336", "most")
	e.exec("UPDATE obj_endpoint SET observed_at = now() - interval '3 days' WHERE id = 'endpoint:most'")
	p := e.found("slow-endpoints?min_hours=336").Objects[0]
	if p.Type != "Endpoint" || p.Stale == nil || !*p.Stale || fmt.Sprint(p.Properties) != "map[error_rate:<nil> method:GET req_per_h:<nil> route:/most service:api slow_hours_14d:336]" {
		e.Errorf("객체 %+v", p)
	}
}

// board는 팀 a의 공개 저장소에 이슈 셋(하나는 끝남), 이슈 1을 해결하는 PR 둘과 그 커밋의 점검.
func (e storedEnv) board() {
	e.Helper()
	e.object("team", "team:a", "{}", `{"slug": "a", "name": "가"}`)
	e.object("team", "team:b", "{}", `{"slug": "b", "name": "나"}`)
	for repo, team := range map[string]string{"repo:a": "team:a", "repo:b": "team:b"} {
		e.repo(repo, "public")
		e.link("repo_owned_by", repo, team)
	}
	for id, category := range map[string]string{"I_1": `"in_progress"`, "I_2": "null", "I_3": `"done"`} {
		e.object("issue", "issue:"+id, "{}", fmt.Sprintf(`{"key": "acme/a#%s", "title": "제목", "status_category": %s, "reporter": "person:1"}`, id, category))
		e.link("issue_in", "issue:"+id, "repo:a")
	}
	e.object("issue", "issue:I_4", "{}", `{"status_category": "todo"}`)
	e.link("issue_in", "issue:I_4", "repo:b")
	for number, state := range map[string]string{"1": "open", "2": "merged"} {
		pr, sha := "pr:a#"+number, strings.Repeat(number, 40)
		e.object("pull_request", pr, "{}", fmt.Sprintf(`{"number": %s, "state": %q, "head_sha": %q, "author": "login"}`, number, state, sha))
		e.link("pr_in", pr, "repo:a")
		e.link("pr_fixes", pr, "issue:I_1")
		e.object("commit", "commit:a@"+sha, "{}", fmt.Sprintf(`{"sha": %q}`, sha))
		e.link("pr_contains", pr, "commit:a@"+sha)
		e.object("check_run", "check_run:a/"+number, "{}", fmt.Sprintf(`{"name": "ci", "head_sha": %q, "conclusion": "failure"}`, sha))
		e.link("check_for", "check_run:a/"+number, "commit:a@"+sha)
	}
}

func testBoard(e storedEnv) {
	e.board()
	e.finds("board-team?team=a", "a")
	e.finds("board-team?team=none", "")
	e.finds("board-issues?team=a", "I_1 I_2")
	e.finds("board-issues?team=b", "I_4")
	e.finds("board-issue-prs?issue=I_1", "a#1 a#2")
	e.finds("board-issue-prs?issue=I_2", "")
	e.finds("board-issue-checks?issue=I_1", "a/1")
	// 사람과 가림 속성은 응답에 자리가 없음. 담당자는 비었는지 볼 수 있음
	for query, want := range map[string]string{
		"board-team?team=a":            "channel_id name slug",
		"board-issues?team=a":          "assignee due key labels status status_category title updated_at url",
		"board-issue-prs?issue=I_1":    "closed_at draft head_sha merged_at number state title",
		"board-issue-checks?issue=I_1": "attempt completed_at conclusion head_sha name started_at status workflow_ref",
	} {
		if got := strings.Join(slices.Sorted(maps.Keys(e.found(query).Objects[0].Properties)), " "); got != want {
			e.Errorf("%s의 속성 %q, 기대값 %q", query, got, want)
		}
	}
}

func testBoardThreads(e storedEnv) {
	e.requester("person:out", "U2")
	e.object("team", "team:a", "{}", `{"slug": "a", "name": "가", "channel_id": "C1"}`)
	if got := e.found("board-team?team=a").Objects[0].Properties["channel_id"]; got != "C1" {
		e.Errorf("팀의 방 %v", got)
	}
	for id, days := range map[string]int{"C1/new": 6, "C1/old": 8, "C2/new": 0} {
		channel, _, _ := strings.Cut(id, "/")
		e.object("thread", "thread:"+id, "{channel:"+channel+"}", fmt.Sprintf(`{"channel_id": %q, "thread_ts": "1", "answered": false, "last_at": %q}`,
			channel, time.Now().AddDate(0, 0, -days).Format(time.RFC3339)))
	}
	e.exec("INSERT INTO channel_access SELECT c, '{person:1}', now() FROM unnest('{channel:C1,channel:C2}'::text[]) c")
	e.finds("board-threads?channel=C1", "C1/new")
	if got := strings.Join(slices.Sorted(maps.Keys(e.found("board-threads?channel=C1").Objects[0].Properties)), " "); got != "answered channel_id last_at resolved started_at thread_ts" {
		e.Errorf("속성 %q", got)
	}
	// 방 밖의 사람은 스레드가 없는 방과 같은 답을 받음
	_, hidden := e.ask("U2", "board-threads?channel=C1", nil)
	if _, none := e.ask("U2", "board-threads?channel=C9", nil); hidden != none || strings.Contains(hidden, "thread:") {
		e.Errorf("방 밖의 사람이 받은 답 %s, 없는 방 %s", hidden, none)
	}
}

func testStoredHidden(e storedEnv) {
	e.requester("person:member", "U2")
	e.board()
	e.object("endpoint", "endpoint:1", "{}", `{"slow_hours_14d": 30}`)
	queries := []string{"slow-endpoints", "board-issues?team=a", "board-issue-prs?issue=I_1", "board-issue-checks?issue=I_1", "board-issue-prs?issue=I_9", "board-team?team=c"}
	answers := func(slack string) (out []string) {
		for _, q := range queries {
			status, got := e.ask(slack, q, nil)
			if status != 200 {
				e.Fatalf("%s: 응답 %d %s", q, status, got)
			}
			out = append(out, got)
		}
		return out
	}
	before := answers("U1")
	e.repo("repo:closed", "private", "person:member")
	e.link("repo_owned_by", "repo:closed", "team:a")
	e.object("issue", "issue:I_9", "{repo:closed}", `{"title": "숨은 이슈"}`)
	e.link("issue_in", "issue:I_9", "repo:closed")
	e.object("pull_request", "pr:closed#9", "{repo:closed}", `{"state": "open"}`)
	e.link("pr_in", "pr:closed#9", "repo:closed")
	e.link("pr_fixes", "pr:closed#9", "issue:I_1") // 보이는 이슈를 고치는 숨은 PR
	e.link("pr_fixes", "pr:a#1", "issue:I_9")      // 숨은 이슈를 고치는 보이는 PR
	e.link("pr_contains", "pr:closed#9", "commit:a@"+strings.Repeat("2", 40))
	e.object("endpoint", "endpoint:2", "{repo:closed}", `{"slow_hours_14d": 40}`)
	e.object("team", "team:c", "{repo:closed}", `{"slug": "c"}`)
	outsider, member := answers("U1"), answers("U2")
	for i, q := range queries {
		if outsider[i] != before[i] {
			e.Errorf("%s: 숨은 객체를 넣기 전 %s, 뒤 %s", q, before[i], outsider[i])
		}
		// 구성원에게 달라지지 않으면 위의 비교가 보는 것이 없음
		if member[i] == before[i] {
			e.Errorf("%s: 구성원에게도 같은 답 %s", q, member[i])
		}
	}
}

func testStoredLimit(e storedEnv) {
	endpoints := func(from, to int, markings string) {
		e.Helper()
		e.exec(`INSERT INTO obj_endpoint (id, source_system, source_version, observed_at, markings, slow_hours_14d)
			SELECT 'endpoint:' || n, 'test', '1', now(), $3::text::text[], 100 FROM generate_series($1::int, $2::int) n`, from, to, markings)
	}
	endpoints(1, 500, "{}")
	endpoints(1001, 1100, "{security}") // 숨은 객체는 상한에 들지 않음
	if got := len(e.found("slow-endpoints").Objects); got != 500 {
		e.Errorf("객체 %d개", got)
	}
	endpoints(501, 501, "{}")
	e.answers("slow-endpoints", nil, 422, `{"code":"too_many_objects"}`)
	e.finds("slow-endpoints?min_hours=101", "")
}

func testStoredTimeout(e storedEnv) {
	q := e.queries["slow-endpoints"]
	q.TimeoutSeconds = 1
	e.queries["slow-endpoints"] = q
	tx, err := e.admin.Begin(e.Context())
	if err != nil {
		e.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(e.Context())) }()
	if _, err := tx.Exec(e.Context(), "LOCK TABLE obj_endpoint IN ACCESS EXCLUSIVE MODE"); err != nil {
		e.Fatal(err)
	}
	started := time.Now()
	e.answers("slow-endpoints", nil, 504, `{"code":"query_timeout"}`)
	if took := time.Since(started); took > 4*time.Second {
		e.Errorf("%s 만에 응답", took)
	}
}

func testStoredScope(e storedEnv) {
	const notAllowed = `{"code":"query_not_allowed"}`
	e.object("team", "team:ops", "{}", `{"slug": "ops"}`)
	e.object("team", "team:data-access", "{}", `{"slug": "data-access"}`)
	e.object("endpoint", "endpoint:1", "{}", `{"slow_hours_14d": 30}`)
	e.object("endpoint", "endpoint:ops", "{team:ops}", `{"slow_hours_14d": 29}`)
	e.object("endpoint", "endpoint:customer", "{data:customer}", `{"slow_hours_14d": 28}`)
	e.requester("person:ops", "U3", "team:ops", "team:data-access")

	ids := func(slack string, claims map[string]any) string {
		e.Helper()
		status, got := e.ask(slack, "slow-endpoints", claims)
		var p page
		if err := json.Unmarshal([]byte(got), &p); status != 200 || err != nil {
			e.Fatalf("응답 %d %s", status, got)
		}
		return p.ids()
	}
	schedule := map[string]any{"trigger": "schedule", "on_behalf_of": nil, "act_chain": []string{"bot:ops-board"}}
	for _, c := range []struct {
		what, slack string
		claims      map[string]any
		want        string
	}{
		{"팀 밖의 요청자", "U1", nil, "1"},
		{"internal인 봇", "U3", nil, "1 ops"},
		{"customer인 봇", "U3", map[string]any{"data_scope": "customer"}, "1 ops customer"},
		{"예약 실행의 소유 팀", "U1", schedule, "1 ops"},
	} {
		if got := ids(c.slack, c.claims); got != c.want {
			e.Errorf("%s: %q, 기대값 %q", c.what, got, c.want)
		}
	}

	e.answers("slow-endpoints", map[string]any{"queries": []string{"board-team"}}, 403, notAllowed)
	e.answers("slow-endpoints", map[string]any{"scope": "propose", "queries": nil, "actions": []string{"slow-endpoints"}}, 403, notAllowed)
	e.answers("slow-endpoints", map[string]any{"trigger": "bot", "on_behalf_of": nil, "act_chain": []string{"bot:ops-board"}}, 403, notAllowed)
	e.answers("slow-endpoints", map[string]any{"on_behalf_of": "slack:T1/U9", "act_chain": []string{"slack:T1/U9", "bot:ops-board"}}, 403, `{"code":"unknown_subject"}`)
	e.answers("slow-endpoints", map[string]any{"exp": time.Now().Unix() - 1, "iat": time.Now().Unix() - 60}, 401, `{"code":"unauthorized"}`)
	e.answers("results", nil, 404, `{"code":"unknown_query"}`)
}
