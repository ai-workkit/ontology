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

func TestReviewRefuses(t *testing.T) {
	keys := map[string][]reqauth.Key{"guard": {testKey(t, "02")}, "publisher": {testKey(t, "03")}}
	mux := http.NewServeMux()
	mux.Handle("GET /v1/reviews/{id}", Review(nil, keys, slog.New(slog.DiscardHandler)))
	for name, c := range map[string]struct {
		id, caller, key, body string
		status                int
		want                  string
	}{
		"서명이 틀림":      {"9001", "guard", "03", "", 401, `{"code":"unauthorized"}`},
		"guard가 아님":   {"9001", "publisher", "03", "", 403, `{"code":"wrong_caller"}`},
		"글자":          {"review-1", "guard", "02", "", 404, `{"code":"unknown_review"}`},
		"앞자리 0":       {"09001", "guard", "02", "", 404, `{"code":"unknown_review"}`},
		"스물한 자리":      {strings.Repeat("9", 21), "guard", "02", "", 404, `{"code":"unknown_review"}`},
		"줄바꿈":         {"9001%0A", "guard", "02", "", 404, `{"code":"unknown_review"}`},
		"4KiB를 넘는 본문": {"9001", "guard", "02", strings.Repeat(" ", 4<<10+1), 413, `{"code":"too_large"}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/v1/reviews/"+c.id, strings.NewReader(c.body))
			reqauth.Sign(r, []byte(c.body), c.caller, testKey(t, c.key), time.Now())
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != c.status || w.Body.String() != c.want {
				t.Errorf("응답 %d %s, 기대값 %d %s", w.Code, w.Body, c.status, c.want)
			}
		})
	}
	// 200, 409, 503은 DB가 있어야 해 TestProposalsPostgres/리뷰의_기록이 봄
	statuses, codes := documentedQuery(t, "/v1/reviews/{id}", "get")
	if want := map[int]bool{200: true, 401: true, 403: true, 404: true, 409: true, 413: true, 503: true}; !maps.Equal(statuses, want) {
		t.Errorf("openapi.yaml의 상태 %v", statuses)
	}
	if !codes["unknown_review"] || !codes["ambiguous_review"] || !codes["review_unavailable"] {
		t.Errorf("openapi.yaml의 code %v", codes)
	}
}
