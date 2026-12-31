package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"ontology/authz"
	"ontology/defs"
)

var _ Bots = (*authz.Bots)(nil)

const storedPath = "/v1/queries/"

var loadStoredDefinitions = sync.OnceValues(func() (map[string]defs.Query, error) {
	schema, err := os.ReadFile("../schema/query.v1.json")
	if err != nil {
		return nil, err
	}
	validator, err := defs.NewValidator(schema)
	if err != nil {
		return nil, err
	}
	return validator.LoadQueries(os.DirFS(".."))
})

// storedDefinitions는 저장소 queries/의 정의. 돌려준 맵은 고쳐도 됨.
func storedDefinitions(t *testing.T) map[string]defs.Query {
	t.Helper()
	queries, err := loadStoredDefinitions()
	if err != nil {
		t.Fatal(err)
	}
	return maps.Clone(queries)
}

func newStored(t *testing.T, queries map[string]defs.Query) Stored {
	t.Helper()
	stored, err := NewStored(definitions(t), queries)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// storedMux는 처리기가 경로의 이름을 읽게 함.
func storedMux(bots Bots, stored Stored, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /v1/queries/{name}", StoredQuery(bots, stored, log))
	return mux
}

// fakeBots는 토큰이 "token"이고 fakeSubjects의 트랜잭션을 여는 봇.
type fakeBots struct {
	fakeSubjects
	scope, name string
}

func (f *fakeBots) As(ctx context.Context, token, scope, name string, run func(pgx.Tx, authz.Subject, authz.Claims) error) error {
	if f.scope, f.name = scope, name; token != "token" {
		return authz.ErrTokenUntrusted
	}
	return f.fakeSubjects.As(ctx, "", func(tx pgx.Tx, s authz.Subject) error { return run(tx, s, authz.Claims{}) })
}

func TestStoredQuery(t *testing.T) {
	const value = "hidden-value"
	observed := time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)
	none := [][]any{{0, nil, nil, nil, "{}", nil}}
	seen, codes := map[int]bool{}, map[string]bool{}
	for name, c := range map[string]struct {
		path   string // 비면 board-team?team=<value>
		token  string // 비면 "Bearer token"
		body   string
		rows   [][]any
		fail   error
		status int
		want   string
	}{
		"객체": {rows: [][]any{{1, "team:a", observed, false, `{"name":"A","slug":"a"}`, "team:a"}}, status: 200,
			want: `{"objects":[{"type":"Team","id":"team:a","observed_at":"2026-12-25T03:00:00Z","stale":false,"properties":{"name":"A","slug":"a"}}],"next":""}`},
		"객체가 없음":       {rows: none, status: 200, want: `{"objects":[],"next":""}`},
		"기본값":          {path: "slow-endpoints", rows: none, status: 200, want: `{"objects":[],"next":""}`},
		"본문은 읽지 않음":    {body: `{"subject":"person:1","type":"Person"}`, rows: none, status: 200, want: `{"objects":[],"next":""}`},
		"파라미터가 없음":     {path: "board-team", status: 400, want: `{"code":"bad_request","reason":"파라미터 team가 없음"}`},
		"겹친 파라미터":      {path: "board-team?team=a&team=b", status: 400, want: `{"code":"bad_request","reason":"같은 파라미터를 두 번 적음"}`},
		"정의에 없는 조건":    {path: "board-team?team=a&where=slug!=a", status: 400, want: `{"code":"bad_request","reason":"board-team에 없는 파라미터가 있음"}`},
		"정의에 없는 상한":    {path: "board-team?team=a&limit=10000", status: 400, want: `{"code":"bad_request","reason":"board-team에 없는 파라미터가 있음"}`},
		"정의에 없는 주체":    {path: "board-team?team=a&subject=person:1", status: 400, want: `{"code":"bad_request","reason":"board-team에 없는 파라미터가 있음"}`},
		"연산자가 든 값":     {path: "board-team?team==" + value, status: 400, want: `{"code":"bad_request","reason":"파라미터 team가 1~128바이트의 영문자, 숫자, ., _, -가 아님"}`},
		"범위를 넘은 정수":    {path: "slow-endpoints?min_hours=337", status: 400, want: `{"code":"bad_request","reason":"파라미터 min_hours가 1 이상 336 이하의 정수가 아님"}`},
		"단계 상한을 넘은 정수": {path: "impact?fingerprint=a&fired_ms=1&hops=5", status: 400, want: `{"code":"bad_request","reason":"파라미터 hops가 1 이상 4 이하의 정수가 아님"}`},
		"갈래": {path: "impact?fingerprint=a&fired_ms=1", rows: [][]any{{2, 1, "service:a", observed, true, `{"name":"a","tier":1}`, nil}, {2, 6, "team:a", observed, nil, `{"slug":"a"}`, nil}}, status: 200,
			want: `{"objects":[{"branch":"services","type":"Service","id":"service:a","observed_at":"2026-12-25T03:00:00Z","stale":true,"properties":{"name":"a","tier":1}},` +
				`{"branch":"teams","type":"Team","id":"team:a","observed_at":"2026-12-25T03:00:00Z","stale":null,"properties":{"slug":"a"}}],"next":""}`},
		"갈래에 객체가 없음":    {path: "impact?fingerprint=a&fired_ms=1", rows: [][]any{{0, nil, nil, nil, nil, nil, nil}}, status: 200, want: `{"objects":[],"next":""}`},
		"갈래의 합이 상한을 넘음": {path: "impact?fingerprint=a&fired_ms=1", rows: [][]any{{1001, nil, nil, nil, nil, nil, nil}}, status: 422, want: `{"code":"too_many_objects"}`},
		"읽지 못한 쿼리":      {path: "board-team?team=a;b", status: 400, want: `{"code":"bad_request","reason":"쿼리 문자열을 읽지 못함"}`},
		"토큰이 없음":        {token: "Basic token", status: 401, want: `{"code":"unauthorized"}`},
		"빈 토큰":          {token: "Bearer ", status: 401, want: `{"code":"unauthorized"}`},
		"못 믿는 토큰":       {token: "Bearer other", status: 401, want: `{"code":"unauthorized"}`},
		"만료된 토큰":        {fail: authz.ErrTokenExpired, status: 401, want: `{"code":"unauthorized"}`},
		"다른 대상의 토큰":     {fail: authz.ErrTokenAudience, status: 401, want: `{"code":"unauthorized"}`},
		"계약과 다른 토큰":     {fail: fmt.Errorf("%w: 스키마 위반", authz.ErrTokenInvalid), status: 401, want: `{"code":"unauthorized"}`},
		"토큰에 없는 이름":     {fail: authz.ErrBotScope, status: 403, want: `{"code":"query_not_allowed"}`},
		"요청자가 없음":       {fail: authz.ErrNoRequester, status: 403, want: `{"code":"query_not_allowed"}`},
		"모르는 요청자":       {fail: authz.ErrUnknownSubject, status: 403, want: `{"code":"unknown_subject"}`},
		"정의에 없는 이름":     {path: "merge-rate", status: 404, want: `{"code":"unknown_query"}`},
		"결과가 상한을 넘음":    {rows: [][]any{{11, nil, nil, nil, "{}", nil}}, status: 422, want: `{"code":"too_many_objects"}`},
		"DB에 닿지 못함":     {fail: errors.New("연결 실패"), status: 503, want: `{"code":"query_unavailable"}`},
		"DB가 멈춤":        {fail: &pgconn.PgError{Code: "57014", Message: value}, status: 504, want: `{"code":"query_timeout"}`},
	} {
		t.Run(name, func(t *testing.T) {
			path, token := c.path, c.token
			if path == "" {
				path = "board-team?team=" + value
			}
			if token == "" {
				token = "Bearer token"
			}
			r := httptest.NewRequest(http.MethodGet, storedPath+path, strings.NewReader(c.body))
			r.Header.Set("Authorization", token)
			var log bytes.Buffer
			w := httptest.NewRecorder()
			bots := &fakeBots{fakeSubjects: fakeSubjects{rows: c.rows, fail: c.fail}}
			storedMux(bots, newStored(t, storedDefinitions(t)), slog.New(slog.NewJSONHandler(&log, nil))).ServeHTTP(w, r)
			if w.Code != c.status || w.Body.String() != c.want {
				t.Errorf("응답 %d %s, 기대값 %d %s", w.Code, w.Body, c.status, c.want)
			}
			if asked, _, _ := strings.Cut(path, "?"); bots.calls > 0 && (bots.scope != authz.ScopeQuery || bots.name != asked) {
				t.Errorf("확인한 범위 %q, 이름 %q", bots.scope, bots.name)
			}
			if logged := strings.Contains(log.String(), "질의하지 못함"); logged != (c.status >= 500) {
				t.Errorf("로그 %q", log.String())
			}
			if strings.Contains(log.String(), value) && c.status != 504 {
				t.Errorf("로그에 파라미터의 값이 있음: %s", &log)
			}
		})
		seen[c.status] = true
		if code, _, _ := strings.Cut(strings.TrimPrefix(c.want, `{"code":"`), `"`); c.status != 200 {
			codes[code] = true
		}
	}
	documented, documentedCodes := documentedQuery(t, "/v1/queries/{name}", "get")
	if !maps.Equal(seen, documented) {
		t.Errorf("테스트한 상태 %v, openapi.yaml의 상태 %v", seen, documented)
	}
	for code := range codes {
		if !documentedCodes[code] {
			t.Errorf("openapi.yaml의 code에 %s가 없음", code)
		}
	}
}

// 이름, 파라미터, 응답의 속성은 bot-runtime의 등록부와 bot-guard의 설정, 부르는 봇이 기대는 계약임.
// 바꾸면 docs/design/stored-queries.md의 표와 부르는 쪽을 함께 고침.
func TestStoredDefinitions(t *testing.T) {
	want := map[string]string{
		"slow-endpoints":     "min_hours -> Endpoint: service method route slow_hours_14d req_per_h error_rate, 500개, 5초",
		"board-team":         "team -> Team: name slug channel_id, 10개, 5초",
		"board-threads":      "channel -> Thread: channel_id thread_ts started_at last_at answered resolved, 1000개, 5초",
		"board-issues":       "team -> Issue: key title status status_category assignee labels due updated_at url, 1000개, 5초",
		"board-issue-prs":    "issue -> PullRequest: number title state draft head_sha merged_at closed_at, 100개, 5초",
		"board-issue-checks": "issue -> CheckRun: name head_sha status conclusion started_at completed_at attempt workflow_ref, 2000개, 5초",
		"impact": "fingerprint fired_ms hops -> endpoints Endpoint: service method route req_per_h error_rate; services Service: name tier; " +
			"deploys Deploy: service env version started_at finished_at result rolled_back_at; pull_requests PullRequest: number title state merged_at; " +
			"callers Endpoint: service method route req_per_h error_rate; calling_services Service: name tier; " +
			"teams Team: name slug oncall_schedule_ref channel_id, 1000개, 5초",
		"owner-suggest": "source_hash -> endpoints Endpoint: service method route; services Service: name; repos Repo: full_name codeowners_sha; " +
			"teams Team: name slug channel_id; units Unit: name kind; path_teams Team: name slug; people Person: display_name, 200개, 5초",
	}
	stored := newStored(t, storedDefinitions(t))
	got := map[string]string{}
	filter := `\.deleted_at IS NULL AND \(\w+\.markings <@ \$1::text\[\]`
	for name, q := range stored.queries {
		p, err := stored.plan(q, q.Sample())
		if err != nil {
			t.Fatal(err)
		}
		st, err := p.statement(authz.Subject{})
		if err != nil {
			t.Fatal(err)
		}
		var params []string
		for _, param := range q.Params {
			params = append(params, param.Name)
		}
		answer := []string{st.typ + ": " + strings.Join(q.Properties, " ")}
		if q.Branches != nil {
			answer = nil
			for _, branch := range st.branches {
				answer = append(answer, branch.name+" "+branch.typ+": "+strings.Join(branch.properties, " "))
			}
		}
		got[name] = fmt.Sprintf("%s -> %s, %d개, %d초", strings.Join(params, " "), strings.Join(answer, "; "), q.MaxObjects, q.TimeoutSeconds)
		// 시작 유형과 따라간 링크마다 객체 표를 하나 읽고, 읽을 때마다 거름
		steps, _, _ := strings.Cut(st.sql, ",\nfound AS")
		if n := len(regexp.MustCompile(filter).FindAllString(steps, -1)); n != len(q.Follow)+1+hops(q.Without)+reads(p.branches) || strings.Count(steps, `"obj_`) != n {
			t.Errorf("%s: 거름 %d개, 단계 %d개: %s", name, n, len(q.Follow)+1+hops(q.Without)+reads(p.branches), steps)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("정의 %q\n기대값 %q", got, want)
	}
}

// hops는 without이 건너는 링크의 수.
func hops(paths [][]defs.QueryStep) int {
	n := 0
	for _, path := range paths {
		for _, step := range path {
			n += 1 + hops(step.Without)
		}
	}
	return n
}

// reads는 갈래가 객체 표를 읽는 수. depth가 2 이상이면 다 건넌 뒤에, before_start가 있으면 시작 객체를, latest가 있으면 떠난 객체를 한 번 더 읽음.
func reads(branches []branch) int {
	n := 0
	for _, b := range branches {
		for _, v := range b.via {
			n += max(1, v.Depth)
			if v.Depth > 1 {
				n++
			}
			if v.before != nil || b.rank != nil && b.rank.Latest != "" {
				n++
			}
		}
	}
	return n
}

func TestStoredValueIsArgument(t *testing.T) {
	stored := newStored(t, storedDefinitions(t))
	p, err := stored.plan(stored.queries["board-issue-checks"], map[string]string{"issue": "I_value"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := p.statement(authz.Subject{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st.sql, "I_value") || !slices.Contains(st.args, any("issue:I_value")) {
		t.Errorf("문장 %s, 매개변수 %q", st.sql, st.args)
	}
}

func TestNewStoredRejects(t *testing.T) {
	valid := defs.Query{Name: "q", Type: "PullRequest", Properties: []string{"number"}, MaxObjects: 10, TimeoutSeconds: 1,
		Params: []defs.QueryParam{{Name: "p", Type: "string"}}, Where: []string{"title={p}"}}
	if _, err := NewStored(definitions(t), map[string]defs.Query{"q": valid}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*defs.Query){
		"없는 유형":        func(q *defs.Query) { q.Type = "Nothing" },
		"없는 링크":        func(q *defs.Query) { q.Follow = []defs.QueryStep{{Link: "nothing"}} },
		"없는 조건 속성":     func(q *defs.Query) { q.Where = []string{"nothing={p}"} },
		"가림 속성의 조건":    func(q *defs.Query) { q.Where = []string{"author={p}"} },
		"정수 속성에 글자":    func(q *defs.Query) { q.Where = []string{"number={p}"} },
		"참거짓 속성에 글자":   func(q *defs.Query) { q.Where = []string{"draft={p}"} },
		"시각 속성에 글자":    func(q *defs.Query) { q.Where = []string{"merged_at>={p}"} },
		"없는 응답 속성":     func(q *defs.Query) { q.Properties = []string{"nothing"} },
		"가림 응답 속성":     func(q *defs.Query) { q.Properties = []string{"author"} },
		"표지를 응답에 넣음":   func(q *defs.Query) { q.Properties = []string{"markings"} },
		"따로 있는 공통 속성":  func(q *defs.Query) { q.Properties = []string{"id"} },
		"없는 정렬 속성":     func(q *defs.Query) { q.Order = "nothing" },
		"빼는 조건의 없는 링크": func(q *defs.Query) { q.Without = [][]defs.QueryStep{{{Link: "nothing"}}} },
		"빼는 조건의 다른 방향": func(q *defs.Query) { q.Without = [][]defs.QueryStep{{{Link: "proposal_targets"}}} },
		"빼는 조건의 여러 유형": func(q *defs.Query) {
			q.Without = [][]defs.QueryStep{{{Link: "pr_fixes"}, {Link: "proposal_evidence", Reverse: true}, {Link: "proposal_evidence"}}}
		},
		"빼는 조건의 가림 속성": func(q *defs.Query) {
			q.Without = [][]defs.QueryStep{{{Link: "pr_fixes", Without: [][]defs.QueryStep{{{Link: "pr_fixes", Reverse: true, Where: []string{"author=x"}}}}}}}
		},
		"다섯 단계": func(q *defs.Query) {
			q.Type, q.Properties = "Endpoint", []string{"route"}
			q.Where = []string{"route={p}"}
			q.Follow = []defs.QueryStep{{Link: "calls", Depth: 4}, {Link: "calls"}}
		},
		"없는 갈래에서 떠남": branched(func(b []defs.QueryBranch) { b[1].Via[0].From = "nothing" }),
		"뒤의 갈래에서 떠남": branched(func(b []defs.QueryBranch) { b[0].Via[0].From = "second" }),
		"이름이 같은 갈래":  branched(func(b []defs.QueryBranch) { b[1].Name = "first" }),
		"유형이 둘인 갈래": branched(func(b []defs.QueryBranch) {
			b[0].Via = append([]defs.QueryVia{{QueryStep: defs.QueryStep{Link: "alert_on", To: "Service"}}}, b[0].Via...)
		}),
		"응답에 넣는 갈래가 없음": branched(func(b []defs.QueryBranch) { b[1].Properties = nil }),
		"갈래의 가림 속성":     branched(func(b []defs.QueryBranch) { b[1].Properties = []string{"id"} }),
		"갈래의 없는 링크":     branched(func(b []defs.QueryBranch) { b[1].Via[0].Link = "nothing" }),
		"갈래의 depth 5":   branched(func(b []defs.QueryBranch) { b[1].Via[0].Depth = 5 }),
		"갈래의 열일곱 단계": branched(func(b []defs.QueryBranch) {
			via := b[1].Via[0]
			b[1].Via = []defs.QueryVia{via, via, via, via}
		}),
		"글자 속성의 기간": branched(func(b []defs.QueryBranch) {
			b[1].Via[0].BeforeStart = &defs.QueryWindow{Property: "route", Start: "fired_at", Hours: 1}
		}),
		"시작 유형에 없는 기간": branched(func(b []defs.QueryBranch) {
			b[1].Via[0].BeforeStart = &defs.QueryWindow{Property: "observed_at", Start: "started_at", Hours: 1}
		}),
		"순위와 depth": branched(func(b []defs.QueryBranch) { b[1].Rank = &defs.QueryRank{Evidence: 1} }),
		"순위와 기간": branched(func(b []defs.QueryBranch) {
			b[1].Via[0].Depth, b[1].Rank = 1, &defs.QueryRank{Evidence: 1}
			b[1].Via[0].BeforeStart = &defs.QueryWindow{Property: "observed_at", Start: "fired_at", Hours: 1}
		}),
		"순위에 같은 링크 둘": branched(func(b []defs.QueryBranch) {
			b[1].Via[0].Depth, b[1].Rank = 1, &defs.QueryRank{Evidence: 1}
			b[1].Via = append(b[1].Via, b[1].Via[0])
		}),
		"순위의 없는 시각": branched(func(b []defs.QueryBranch) {
			b[1].Via[0].Depth, b[1].Rank = 1, &defs.QueryRank{Evidence: 1, Latest: "nothing"}
		}),
		"순위의 시각이 아닌 속성": branched(func(b []defs.QueryBranch) {
			b[1].Via[0].Depth, b[1].Rank = 1, &defs.QueryRank{Evidence: 1, Latest: "route"}
		}),
		"순위의 열일곱 단계": func(q *defs.Query) {
			branched(func(b []defs.QueryBranch) { b[1].Via[0].Depth, b[1].Rank = 1, &defs.QueryRank{Evidence: 1} })(q)
			for i := range 15 {
				more := q.Branches[1]
				more.Name = fmt.Sprintf("more%d", i)
				q.Branches = append(q.Branches, more)
			}
		},
		"결과로 나오지 않는 속성": func(q *defs.Query) { q.Follow = []defs.QueryStep{{Link: "pr_in"}} },
	} {
		t.Run(name, func(t *testing.T) {
			q := valid
			change(&q)
			if _, err := NewStored(definitions(t), map[string]defs.Query{"q": q}); err == nil || !strings.HasPrefix(err.Error(), "queries/q.yaml: ") {
				t.Errorf("오류 %v", err)
			}
		})
	}
}

// branched는 알림에서 엔드포인트를 거쳐 부르는 쪽으로 가는 갈래 둘을 고친 정의.
func branched(change func([]defs.QueryBranch)) func(*defs.Query) {
	return func(q *defs.Query) {
		q.Type, q.Where, q.Properties = "Alert", []string{"rule={p}"}, nil
		q.Branches = []defs.QueryBranch{
			{Name: "first", Via: []defs.QueryVia{{QueryStep: defs.QueryStep{Link: "alert_on", To: "Endpoint"}}}},
			{Name: "second", Via: []defs.QueryVia{{From: "first", QueryStep: defs.QueryStep{Link: "calls", Reverse: true, Depth: 4}}}, Properties: []string{"route"}},
		}
		change(q.Branches)
	}
}

func TestStoredBranches(t *testing.T) {
	q := defs.Query{Name: "q", MaxObjects: 10, TimeoutSeconds: 1, Params: []defs.QueryParam{{Name: "p", Type: "string"}}}
	branched(func(b []defs.QueryBranch) { // 열여섯 단계
		via := b[1].Via[0]
		last := via
		last.Depth = 3
		b[1].Via = []defs.QueryVia{via, via, via, last}
	})(&q)
	if _, err := NewStored(definitions(t), map[string]defs.Query{"q": q}); err != nil {
		t.Errorf("상한까지 쓴 정의: %v", err)
	}
}

func TestStoredDeadline(t *testing.T) {
	queries := storedDefinitions(t)
	q := queries["board-team"]
	q.TimeoutSeconds = 1
	queries["board-team"] = q
	bots := &fakeBots{fakeSubjects: fakeSubjects{wait: true}}
	r := httptest.NewRequest(http.MethodGet, storedPath+"board-team?team=a", nil)
	r.Header.Set("Authorization", "Bearer token")
	outer, cancel := context.WithTimeout(t.Context(), 5*time.Second) // 기한이 없어도 테스트가 멈추지 않게 함
	defer cancel()
	w := httptest.NewRecorder()
	storedMux(bots, newStored(t, queries), slog.New(slog.DiscardHandler)).ServeHTTP(w, r.WithContext(outer))
	if w.Code != 504 || w.Body.String() != `{"code":"query_timeout"}` || bots.left > time.Second {
		t.Errorf("응답 %d %s, 남은 기한 %s", w.Code, w.Body, bots.left)
	}
}
