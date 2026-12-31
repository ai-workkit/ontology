package api

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"

	"ontology/proposals"
)

type savedRecord struct {
	err   error
	calls []string
}

func (s *savedRecord) Decide(_ context.Context, id string, d proposals.Decision) (string, error) {
	s.calls = append(s.calls, "decide "+id+" "+d.Kind)
	return "approved", s.err
}

func (s *savedRecord) Execute(_ context.Context, id, executor string, e proposals.Execution) (string, error) {
	s.calls = append(s.calls, "execute "+id+" "+executor+" "+e.Result)
	return "executed", s.err
}

func TestRecord(t *testing.T) {
	keys := map[string][]reqauth.Key{}
	for i, caller := range []string{"approval", "bot-runtime", "guard", "ontology-ui", "publisher"} {
		keys[caller] = []reqauth.Key{testKey(t, []string{"01", "02", "03", "04", "05"}[i])}
	}
	const decision, execution = `{"kind":"signed","at":1}`, `{"result":"succeeded"}`
	seen := map[string]map[int]bool{"decisions": {}, "executions": {}}
	for name, c := range map[string]struct {
		path, caller, body string
		err                error
		status             int
		want, call         string
	}{
		"결정":          {"decisions", "approval", decision, nil, 200, `{"status":"approved"}`, "decide p-1 signed"},
		"실행기의 결과":     {"executions", "guard", execution, nil, 200, `{"status":"executed"}`, "execute p-1 guard succeeded"},
		"게시기의 결과":     {"executions", "publisher", execution, nil, 200, `{"status":"executed"}`, "execute p-1 publisher succeeded"},
		"실행기가 보낸 결정":  {"decisions", "guard", decision, nil, 403, `{"code":"wrong_caller"}`, ""},
		"봇이 보낸 결정":    {"decisions", "bot-runtime", decision, nil, 403, `{"code":"wrong_caller"}`, ""},
		"게이트가 보낸 실행":  {"executions", "approval", execution, nil, 403, `{"code":"wrong_caller"}`, ""},
		"화면이 보낸 실행":   {"executions", "ontology-ui", execution, nil, 403, `{"code":"wrong_caller"}`, ""},
		"서명이 없는 결정":   {"decisions", "", decision, nil, 401, `{"code":"unauthorized"}`, ""},
		"서명이 없는 실행":   {"executions", "", execution, nil, 401, `{"code":"unauthorized"}`, ""},
		"모르는 필드":      {"decisions", "approval", `{"kind":"signed","at":1,"approved":true}`, nil, 400, `{"code":"bad_request"}`, ""},
		"JSON이 아닌 실행": {"executions", "guard", `{`, nil, 400, `{"code":"bad_request"}`, ""},
		"큰 결정":        {"decisions", "approval", strings.Repeat(" ", 16<<10+1), nil, 413, `{"code":"too_large"}`, ""},
		"큰 실행":        {"executions", "guard", strings.Repeat(" ", 16<<10+1), nil, 413, `{"code":"too_large"}`, ""},
		"틀린 값":        {"decisions", "approval", decision, &proposals.InvalidError{Reason: "이유"}, 400, `{"code":"bad_request","reason":"이유"}`, "decide p-1 signed"},
		"모르는 제안의 결정":  {"decisions", "approval", decision, proposals.ErrNotFound, 404, `{"code":"unknown_proposal"}`, "decide p-1 signed"},
		"모르는 제안의 실행":  {"executions", "guard", execution, proposals.ErrNotFound, 404, `{"code":"unknown_proposal"}`, "execute p-1 guard succeeded"},
		"거부한 제안의 결정":  {"decisions", "approval", decision, proposals.ErrClosed, 409, `{"code":"proposal_closed"}`, "decide p-1 signed"},
		"다른 결과":       {"executions", "guard", execution, proposals.ErrConflict, 409, `{"code":"execution_conflict"}`, "execute p-1 guard succeeded"},
		"바뀐 정의":       {"executions", "guard", execution, proposals.ErrActionChanged, 409, `{"code":"action_changed"}`, "execute p-1 guard succeeded"},
		"다른 실행기의 액션":  {"executions", "publisher", execution, proposals.ErrWrongExecutor, 403, `{"code":"wrong_caller"}`, "execute p-1 publisher succeeded"},
		"기록하지 못한 결정":  {"decisions", "approval", decision, errors.New("원인"), 503, `{"code":"record_unavailable"}`, "decide p-1 signed"},
		"기록하지 못한 실행":  {"executions", "guard", execution, errors.New("원인"), 503, `{"code":"record_unavailable"}`, "execute p-1 guard succeeded"},
	} {
		t.Run(name, func(t *testing.T) {
			saved := &savedRecord{err: c.err}
			mux := http.NewServeMux()
			mux.Handle("POST /v1/proposals/{id}/decisions", Decide(saved, keys, slog.New(slog.DiscardHandler)))
			mux.Handle("POST /v1/proposals/{id}/executions", Execute(saved, keys, slog.New(slog.DiscardHandler)))
			r := httptest.NewRequest(http.MethodPost, "/v1/proposals/p-1/"+c.path, strings.NewReader(c.body))
			if c.caller != "" {
				reqauth.Sign(r, []byte(c.body), c.caller, keys[c.caller][0], time.Now())
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if got := strings.Join(saved.calls, ", "); w.Code != c.status || w.Body.String() != c.want || got != c.call {
				t.Errorf("응답 %d %s, 부른 것 %q. 기대값 %d %s, %q", w.Code, w.Body, got, c.status, c.want, c.call)
			}
			seen[c.path][w.Code] = true
		})
	}
	for path, statuses := range seen {
		documented, codes := documentedQuery(t, "/v1/proposals/{id}/"+path, "post")
		if !maps.Equal(statuses, documented) {
			t.Errorf("%s: 테스트한 상태 %v, openapi.yaml의 상태 %v", path, statuses, documented)
		}
		for _, code := range []string{"record_unavailable", "execution_conflict", "action_changed"} {
			if !codes[code] {
				t.Errorf("openapi.yaml의 code에 %s가 없음", code)
			}
		}
	}
}
