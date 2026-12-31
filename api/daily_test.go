package api

import (
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
)

func TestDailyCountsRefuses(t *testing.T) {
	keys := map[string][]reqauth.Key{dailyCaller: {testKey(t, "0b")}, "ontology-ui": {testKey(t, "0c")}, "approval": {testKey(t, "0d")}}
	h := DailyCounts(nil, keys, slog.New(slog.DiscardHandler))
	for name, c := range map[string]struct {
		query, caller, key, body string
		status                   int
		want                     string
	}{
		"서명이 틀림":     {"day=2026-12-22", dailyCaller, "0c", "", 401, `{"code":"unauthorized"}`},
		"화면 서버":      {"day=2026-12-22", "ontology-ui", "0c", "", 403, `{"code":"wrong_caller"}`},
		"승인 게이트":     {"day=2026-12-22", "approval", "0d", "", 403, `{"code":"wrong_caller"}`},
		"큰 본문":       {"day=2026-12-22", dailyCaller, "0b", strings.Repeat(" ", 4<<10+1), 413, `{"code":"too_large"}`},
		"날짜 없음":      {"", dailyCaller, "0b", "", 400, `{"code":"bad_request"}`},
		"두 날짜":       {"day=2026-12-22&day=2026-12-23", dailyCaller, "0b", "", 400, `{"code":"bad_request"}`},
		"없는 날짜":      {"day=2026-02-30", dailyCaller, "0b", "", 400, `{"code":"bad_request"}`},
		"시각":         {"day=2026-12-22T00:00:00Z", dailyCaller, "0b", "", 400, `{"code":"bad_request"}`},
		"사람의 주체":     {"day=2026-12-22&subject=person:1", dailyCaller, "0b", "", 400, `{"code":"bad_request"}`},
		"읽지 못하는 문자열": {"day=%zz", dailyCaller, "0b", "", 400, `{"code":"bad_request"}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/v1/daily-counts?"+c.query, strings.NewReader(c.body))
			reqauth.Sign(r, []byte(c.body), c.caller, testKey(t, c.key), time.Now())
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.status || w.Body.String() != c.want {
				t.Errorf("응답 %d %s, 기대값 %d %s", w.Code, w.Body, c.status, c.want)
			}
		})
	}
	// 200, 409, 503은 DB가 있어야 해 TestDailyCountsPostgres가 봄
	statuses, codes := documentedQuery(t, "/v1/daily-counts", "get")
	if want := map[int]bool{200: true, 400: true, 401: true, 403: true, 409: true, 413: true, 503: true}; !maps.Equal(statuses, want) {
		t.Errorf("openapi.yaml의 상태 %v", statuses)
	}
	if !codes["day_not_countable"] || !codes["daily_counts_unavailable"] {
		t.Error("openapi.yaml의 code에 하루 수의 거부 코드가 없음")
	}
}
