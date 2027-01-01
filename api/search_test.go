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
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"gopkg.in/yaml.v3"

	"ontology/authz"
	"ontology/search"
)

var _ Searcher = (*search.Searcher)(nil)

const searchPath, botSearchPath = "/v1/search", "/v1/queries/search"

// fakeSearcher는 정한 결과를 줌.
type fakeSearcher struct {
	page  search.Page
	err   error
	asked search.Request
	calls int
}

func (f *fakeSearcher) Find(_ context.Context, _ pgx.Tx, _ authz.Subject, r search.Request) (search.Page, error) {
	f.asked = r
	f.calls++
	return f.page, f.err
}

func TestSearch(t *testing.T) {
	const subject, text = "person:hidden-subject", "숨길 말"
	const badRequest = `{"code":"bad_request"}`
	one := search.Page{Results: []search.Result{{Kind: "Issue", ID: "issue:1", Title: "제목"}}, More: true}
	padded := func(body string, size int) string { return body + strings.Repeat(" ", size-len(body)) }
	const short = `"text": "a"`
	cases := map[string]struct {
		body   string // 비면 "text": text. 사람이면 subject가 앞에 붙음
		raw    bool   // body가 본문 전체임
		size   int    // 본문을 빈칸으로 늘릴 크기
		page   search.Page
		find   error
		fail   error // 주체를 정하는 트랜잭션의 오류
		status int
		want   string
	}{
		"결과":            {page: one, status: 200, want: `{"results":[{"type":"Issue","id":"issue:1","title":"제목"}],"more":true,"index":"ok"}`},
		"결과가 없음":        {status: 200, want: `{"results":[],"more":false,"index":"ok"}`},
		"정확 일치로 찾음":     {page: search.Page{Exact: true}, status: 200, want: `{"results":[],"more":false,"index":"unavailable"}`},
		"8KiB":          {body: short, size: 8 << 10, status: 200, want: `{"results":[],"more":false,"index":"ok"}`},
		"8KiB를 넘음":      {body: short, size: 8<<10 + 1, status: 413, want: `{"code":"too_large"}`},
		"JSON이 아님":      {body: "text=a", raw: true, status: 400, want: badRequest},
		"모르는 필드":        {body: short + `, "offset": 1`, status: 400, want: badRequest},
		"말이 없음":         {body: `"limit": 1`, status: 400, want: `{"code":"bad_request","reason":"text가 1~200자의 글이 아님"}`},
		"빈칸뿐인 말":        {body: `"text": " \n"`, status: 400, want: `{"code":"bad_request","reason":"text가 1~200자의 글이 아님"}`},
		"긴 말":           {body: `"text": "` + strings.Repeat("가", 201) + `"`, status: 400, want: `{"code":"bad_request","reason":"text가 1~200자의 글이 아님"}`},
		"NUL이 든 말":      {body: `"text": "a\u0000b"`, status: 400, want: `{"code":"bad_request","reason":"text가 1~200자의 글이 아님"}`},
		"음수 limit":      {body: short + `, "limit": -1`, status: 400, want: `{"code":"bad_request","reason":"limit은 0에서 100까지임"}`},
		"큰 limit":       {body: short + `, "limit": 101`, status: 400, want: `{"code":"bad_request","reason":"limit은 0에서 100까지임"}`},
		"색인하지 않는 유형":    {body: short + `, "types": ["Issue", "Person"]`, status: 400, want: `{"code":"bad_request","reason":"찾을 수 없는 유형이 있음"}`},
		"모르는 사람":        {fail: authz.ErrUnknownSubject, status: 403, want: `{"code":"unknown_subject"}`},
		"DB에 닿지 못함":     {fail: errors.New("연결 실패"), status: 503, want: `{"code":"query_unavailable"}`},
		"찾는 중의 DB 오류":   {find: errors.New("연결 끊김"), status: 503, want: `{"code":"query_unavailable"}`},
		"DB가 시간 상한에 걸림": {find: &pgconn.PgError{Code: "57014"}, status: 504, want: `{"code":"query_timeout"}`},
	}
	statuses := map[string]map[int]bool{searchPath: {}, botSearchPath: {}}
	for path, seen := range statuses {
		for name, c := range cases {
			t.Run(path+"/"+name, func(t *testing.T) {
				body := c.body
				if body == "" {
					body = `"text": "` + text + `"`
				}
				if path == searchPath {
					body = `"subject": "` + subject + `", ` + body
				}
				if body = "{" + body + "}"; c.raw {
					body = c.body
				}
				if c.size > 0 {
					body = padded(body, c.size)
				}
				var log bytes.Buffer
				logger := slog.New(slog.NewJSONHandler(&log, nil))
				subjects, finder := fakeSubjects{fail: c.fail}, &fakeSearcher{page: c.page, err: c.find}
				handler := BotSearch(&fakeBots{fakeSubjects: subjects}, finder, logger)
				if path == searchPath {
					handler = Search(&subjects, finder, queryKeys(t), logger)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, searchRequest(t, path, body))
				if w.Code != c.status || w.Body.String() != c.want {
					t.Errorf("응답 %d %s, 기대값 %d %s", w.Code, w.Body, c.status, c.want)
				}
				if logged := strings.Contains(log.String(), "질의하지 못함"); logged != (c.status >= 500) {
					t.Errorf("로그 %q", log.String())
				}
				if strings.Contains(log.String(), text) || strings.Contains(log.String(), subject) {
					t.Errorf("로그에 찾는 말이나 주체가 있음: %s", &log)
				}
				if c.status == 400 && finder.calls > 0 {
					t.Error("틀린 요청으로 찾음")
				}
				seen[w.Code] = true
			})
		}
	}

	for name, c := range map[string]struct {
		path   string
		change func(*http.Request)
		status int
		want   string
	}{
		"서명이 없음":        {searchPath, func(r *http.Request) { r.Header.Del(reqauth.HeaderSignature) }, 401, `{"code":"unauthorized"}`},
		"봇 토큰으로 사람의 경로": {searchPath, func(r *http.Request) { r.Header = http.Header{"Authorization": {"Bearer token"}} }, 401, `{"code":"unauthorized"}`},
		"ontology-ui가 아님": {searchPath, func(r *http.Request) {
			reqauth.Sign(r, []byte(personSearch), "bot-runtime", testKey(t, "0a"), time.Now())
		}, 403, `{"code":"wrong_caller"}`},
		"토큰이 없음":  {botSearchPath, func(r *http.Request) { r.Header.Del("Authorization") }, 401, `{"code":"unauthorized"}`},
		"못 믿는 토큰": {botSearchPath, func(r *http.Request) { r.Header.Set("Authorization", "Bearer other") }, 401, `{"code":"unauthorized"}`},
	} {
		t.Run(name, func(t *testing.T) {
			finder, log := &fakeSearcher{}, slog.New(slog.DiscardHandler)
			body, handler := personSearch, Search(&fakeSubjects{}, finder, queryKeys(t), log)
			if c.path == botSearchPath {
				body, handler = `{"text": "a"}`, BotSearch(&fakeBots{}, finder, log)
			}
			r := searchRequest(t, c.path, body)
			c.change(r)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != c.status || w.Body.String() != c.want || finder.calls > 0 {
				t.Errorf("응답 %d %s, 찾은 횟수 %d", w.Code, w.Body, finder.calls)
			}
			statuses[c.path][w.Code] = true
		})
	}
	for path, seen := range statuses {
		if documented, _ := documentedQuery(t, path, "post"); !maps.Equal(seen, documented) {
			t.Errorf("%s: 테스트한 상태 %v, openapi.yaml의 상태 %v", path, seen, documented)
		}
	}
}

const personSearch = `{"subject": "person:1", "text": "a"}`

// searchRequest는 path에 맞는 서명이나 봇 토큰이 붙은 요청.
func searchRequest(t *testing.T, path, body string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if path == searchPath {
		reqauth.Sign(r, []byte(body), queryCaller, testKey(t, "0c"), time.Now())
	} else {
		r.Header.Set("Authorization", "Bearer token")
	}
	return r
}

func TestSearchAsks(t *testing.T) {
	for body, want := range map[string]search.Request{
		`"text": " 결제 오류 "`:                                                     {Text: "결제 오류", Limit: 20},
		`"text": "a", "types": ["Issue", "Doc"], "limit": 100`:                  {Text: "a", Kinds: []string{"Issue", "Doc"}, Limit: 100},
		`"text": "` + strings.Repeat("가", 200) + `", "types": null, "limit": 0`: {Text: strings.Repeat("가", 200), Limit: 20},
	} {
		finder := &fakeSearcher{}
		w := httptest.NewRecorder()
		Search(&fakeSubjects{}, finder, queryKeys(t), slog.New(slog.DiscardHandler)).ServeHTTP(w, searchRequest(t, searchPath, `{"subject": "person:1", `+body+`}`))
		if w.Code != 200 || !reflect.DeepEqual(finder.asked, want) {
			t.Errorf("%s: 응답 %d, 찾은 것 %+v", body, w.Code, finder.asked)
		}
	}

	bots, finder := &fakeBots{}, &fakeSearcher{}
	BotSearch(bots, finder, slog.New(slog.DiscardHandler)).ServeHTTP(httptest.NewRecorder(), searchRequest(t, botSearchPath, `{"text": "a"}`))
	if bots.scope != authz.ScopeQuery || bots.name != "search" || finder.calls != 1 {
		t.Errorf("확인한 범위 %q, 이름 %q, 찾은 횟수 %d", bots.scope, bots.name, finder.calls)
	}
	if left := bots.left; left <= 9*time.Second || left > 10*time.Second {
		t.Errorf("요청의 기한 %v", left)
	}
}

// 사람의 경로는 As가 봇과 팀을 받게 돼도 사람만 받고, 봇은 다른 주체를 적지 못함.
func TestSearchSubject(t *testing.T) {
	for _, subject := range []string{"", "bot:ops-board", "team:a"} {
		subjects, w := &fakeSubjects{}, httptest.NewRecorder()
		Search(subjects, &fakeSearcher{}, queryKeys(t), slog.New(slog.DiscardHandler)).ServeHTTP(w, searchRequest(t, searchPath, fmt.Sprintf(`{"subject": %q, "text": "a"}`, subject)))
		if w.Code != 403 || subjects.calls > 0 {
			t.Errorf("%q: 응답 %d %s", subject, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	BotSearch(&fakeBots{}, &fakeSearcher{}, slog.New(slog.DiscardHandler)).ServeHTTP(w, searchRequest(t, botSearchPath, personSearch))
	if w.Code != 400 {
		t.Errorf("주체를 적은 봇: 응답 %d %s", w.Code, w.Body)
	}
}

// search라는 저장된 질의를 허용한 봇에게 검색까지 열리지 않게 함.
func TestStoredSearchIsReserved(t *testing.T) {
	queries := storedDefinitions(t)
	queries["search"] = queries["board-team"]
	if _, err := NewStored(definitions(t), queries); err == nil || !strings.Contains(err.Error(), "queries/search.yaml") {
		t.Errorf("오류 %v", err)
	}
}

// openapi.yaml에 적은 유형은 찾을 수 있는 유형과 같음.
func TestSearchTypes_MatchDocument(t *testing.T) {
	data, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type schema struct {
		Properties struct {
			Types struct {
				Items struct {
					Enum []string `yaml:"enum"`
				} `yaml:"items"`
			} `yaml:"types"`
		} `yaml:"properties"`
	}
	var doc struct {
		Components struct {
			Schemas struct {
				Search    schema `yaml:"Search"`
				BotSearch schema `yaml:"BotSearch"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range slices.Sorted(maps.Keys(definitions(t).Objects)) {
		if search.Searchable(name) {
			want = append(want, name)
		}
	}
	for name, s := range map[string]schema{"Search": doc.Components.Schemas.Search, "BotSearch": doc.Components.Schemas.BotSearch} {
		if got := s.Properties.Types.Items.Enum; len(want) == 0 || !slices.Equal(got, want) {
			t.Errorf("%s의 유형 %q, 기대값 %q", name, got, want)
		}
	}
}
