//go:build integration

package api

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"

	"ontology/search"
	"ontology/search/searchtest"
)

// searchAs는 slack 계정이 요청한 봇이 검색한 결과. claims는 토큰에서 바꿀 값.
func (e storedEnv) searchAs(engine search.Engine, slack, body string, claims map[string]any) (int, string) {
	e.Helper()
	log := slog.New(slog.DiscardHandler)
	token := map[string]any{"scope": "query", "queries": []string{"search"}, "on_behalf_of": "slack:T1/" + slack, "act_chain": []string{"slack:T1/" + slack, "bot:ops-board"}}
	maps.Copy(token, claims)
	r := searchRequest(e.T, botSearchPath, body)
	r.Header.Set("Authorization", "Bearer "+e.key.token(e.T, token))
	w := httptest.NewRecorder()
	BotSearch(e.bots, search.NewSearcher(engine, log), log).ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// searchBy는 화면의 사람이 검색한 결과.
func (e storedEnv) searchBy(engine search.Engine, subject, body string) (int, string) {
	e.Helper()
	log := slog.New(slog.DiscardHandler)
	w := httptest.NewRecorder()
	Search(e.decider, search.NewSearcher(engine, log), queryKeys(e.T), log).
		ServeHTTP(w, searchRequest(e.T, searchPath, strings.Replace(body, "{", fmt.Sprintf(`{"subject": %q, `, subject), 1)))
	return w.Code, w.Body.String()
}

// issue는 DB와 색인에 함께 넣은 이슈. repo:open이 먼저 있어야 함.
func (e storedEnv) issue(engine search.Engine, id, title string, markings ...string) {
	e.Helper()
	e.object("issue", "issue:"+id, "{"+strings.Join(markings, ",")+"}", fmt.Sprintf(`{"title": %q}`, title))
	e.link("issue_in", "issue:"+id, "repo:open") // 저장소를 모르는 이슈는 아무도 못 봄
	change := search.Change{ID: "issue:" + id, Version: 1, Document: &search.Document{Kind: "Issue", Title: title, Markings: markings}}
	if rejected, err := engine.Apply(e.Context(), []search.Change{change}); err != nil || len(rejected) > 0 {
		e.Fatal(rejected, err)
	}
}

// 볼 수 없는 객체를 넣기 전과 뒤의 응답이 엔진이 살아 있든 멈췄든 한 글자도 다르지 않음.
func testSearchHidden(e storedEnv) {
	e.requester("person:member", "U2")
	e.repo("repo:open", "public")
	e.repo("repo:closed", "private", "person:member")
	up, down := &searchtest.Memory{Unfiltered: true}, &searchtest.Memory{Down: errors.New("연결 거부")}
	for _, id := range []string{"I_2", "I_4"} {
		e.issue(up, id, "결제 오류")
	}
	asks := []string{`{"text": "결제 오류"}`, `{"text": "결제 오류", "limit": 1}`, `{"text": "결제 오류", "limit": 2}`, `{"text": "숨은 제목"}`, `{"text": "issue:I_1"}`,
		`{"text": "결제 오류", "types": ["Issue"], "limit": 3}`}
	answers := func(slack, person string) (out []string) {
		for _, engine := range []search.Engine{up, down} {
			for _, body := range asks {
				status, bot := e.searchAs(engine, slack, body, nil)
				if status != 200 {
					e.Fatalf("%s: 응답 %d %s", body, status, bot)
				}
				status, human := e.searchBy(engine, person, body)
				if status != 200 || human != bot {
					e.Fatalf("%s: 사람의 응답 %d %s, 봇의 응답 %s", body, status, human, bot)
				}
				out = append(out, bot)
			}
		}
		return out
	}
	before := answers("U1", "person:1")
	for i, want := range []string{"ok", "unavailable"} {
		if got := `{"results":[{"type":"Issue","id":"issue:I_2","title":"결제 오류"},{"type":"Issue","id":"issue:I_4","title":"결제 오류"}],"more":false,"index":"` + want + `"}`; before[i*len(asks)] != got {
			e.Errorf("응답 %s, 기대값 %s", before[i*len(asks)], got)
		}
	}
	for _, id := range []string{"I_1", "I_3", "I_5"} {
		e.issue(up, id, "결제 오류", "repo:closed")
	}
	e.issue(up, "I_6", "숨은 제목", "repo:closed")
	outsider, member := answers("U1", "person:1"), answers("U2", "person:member")
	for i := range before {
		if outsider[i] != before[i] {
			e.Errorf("%s: 숨은 객체를 넣기 전 %s, 뒤 %s", asks[i%len(asks)], before[i], outsider[i])
		}
		// ID는 정확 일치에서만 찾음. 그 밖에는 구성원의 답이 달라져야 위의 비교가 무언가를 봄
		if id := i == 4; !id && member[i] == before[i] {
			e.Errorf("%s: 구성원에게도 같은 답 %s", asks[i%len(asks)], member[i])
		}
	}
}

func testSearchScope(e storedEnv) {
	up, down := &searchtest.Memory{}, &searchtest.Memory{Down: errors.New("연결 거부")}
	e.repo("repo:open", "public")
	e.object("team", "team:ops", "{}", `{"slug": "ops"}`)
	e.object("team", "team:data-access", "{}", `{"slug": "data-access"}`)
	e.requester("person:ops", "U3", "team:ops", "team:data-access")
	e.issue(up, "1", "결제")
	e.issue(up, "2", "결제", "team:ops")
	e.issue(up, "3", "결제", "data:customer")
	schedule := map[string]any{"trigger": "schedule", "on_behalf_of": nil, "act_chain": []string{"bot:ops-board"}}
	const ask = `{"text": "결제"}`
	for _, c := range []struct {
		what, slack string
		claims      map[string]any
		want        string
	}{
		{"팀 밖의 요청자", "U1", nil, "issue:1"},
		{"internal인 봇", "U3", nil, "issue:1 issue:2"},
		{"customer인 봇", "U3", map[string]any{"data_scope": "customer"}, "issue:1 issue:2 issue:3"},
		{"요청자가 못 보는 것은 customer인 봇도 못 봄", "U1", map[string]any{"data_scope": "customer"}, "issue:1"},
		{"예약 실행의 소유 팀", "U1", schedule, "issue:1 issue:2"},
	} {
		for _, engine := range []search.Engine{up, down} {
			status, got := e.searchAs(engine, c.slack, ask, c.claims)
			var answer searchAnswer
			if err := json.Unmarshal([]byte(got), &answer); status != 200 || err != nil {
				e.Fatalf("%s: 응답 %d %s", c.what, status, got)
			}
			var ids []string
			for _, r := range answer.Results {
				ids = append(ids, r.ID)
			}
			if got := strings.Join(ids, " "); got != c.want {
				e.Errorf("%s: %q, 기대값 %q, 색인 %s", c.what, got, c.want, answer.Index)
			}
		}
	}

	for what, c := range map[string]struct {
		claims map[string]any
		status int
		want   string
	}{
		"검색을 적지 않은 봇": {map[string]any{"queries": []string{"slow-endpoints"}}, 403, `{"code":"query_not_allowed"}`},
		"제안하는 토큰":     {map[string]any{"scope": "propose", "queries": nil, "actions": []string{"search"}}, 403, `{"code":"query_not_allowed"}`},
		"요청자가 없음":     {map[string]any{"trigger": "bot", "on_behalf_of": nil, "act_chain": []string{"bot:ops-board"}}, 403, `{"code":"query_not_allowed"}`},
		"모르는 요청자":     {map[string]any{"on_behalf_of": "slack:T1/U9", "act_chain": []string{"slack:T1/U9", "bot:ops-board"}}, 403, `{"code":"unknown_subject"}`},
		"만료된 토큰":      {map[string]any{"exp": time.Now().Unix() - 1, "iat": time.Now().Unix() - 60}, 401, `{"code":"unauthorized"}`},
	} {
		if status, got := e.searchAs(up, "U1", ask, c.claims); status != c.status || got != c.want {
			e.Errorf("%s: 응답 %d %s, 기대값 %d %s", what, status, got, c.status, c.want)
		}
	}
}

// 엔진이 멈췄을 때도, DB가 요청을 거부했을 때도 찾는 말이 로그에 남지 않음.
func testSearchLog(e storedEnv) {
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	ask := func(want int) {
		e.Helper()
		body := `{"subject": "person:1", "text": "비밀 제목"}`
		w := httptest.NewRecorder()
		r := searchRequest(e.T, searchPath, body)
		reqauth.Sign(r, []byte(body), queryCaller, testKey(e.T, "0c"), time.Now())
		Search(e.decider, search.NewSearcher(&searchtest.Memory{Down: errors.New("연결 거부")}, logger), queryKeys(e.T), logger).ServeHTTP(w, r)
		if w.Code != want {
			e.Errorf("응답 %d %s, 기대값 %d", w.Code, w.Body, want)
		}
	}
	ask(200)
	e.exec("ALTER TABLE obj_doc RENAME TO obj_doc_away")
	ask(503)
	e.exec("ALTER TABLE obj_doc_away RENAME TO obj_doc")
	if got := log.String(); !strings.Contains(got, "연결 거부") || !strings.Contains(got, "질의하지 못함") || strings.Contains(got, "비밀") || strings.Contains(got, "person:1") {
		e.Errorf("로그 %s", got)
	}
}
