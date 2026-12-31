//go:build integration

package api

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
)

func testReviewOrigin(e proposalEnv) {
	var log bytes.Buffer
	keys := recordKeys(e.T)
	mux := http.NewServeMux()
	mux.Handle("GET /v1/reviews/{id}", Review(e.api, keys, slog.New(slog.NewTextHandler(&log, nil))))
	wants := func(what, review, want string) {
		e.Helper()
		r := httptest.NewRequest(http.MethodGet, "/v1/reviews/"+review, nil)
		reqauth.Sign(r, nil, "guard", keys["guard"][0], time.Now())
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if got := fmt.Sprintf("%d %s", w.Code, w.Body); got != want {
			e.Errorf("%s: %s, 기대값 %s", what, got, want)
		}
	}
	nonces := 0
	// post는 pr을 대상으로 한 제안의 실행이 review를 남기게 함
	post := func(id, action, executor, pr, review, result string) {
		e.Helper()
		nonces++
		e.seed(id, action, `{}`)
		if pr != "" {
			e.link("proposal_targets", "proposal:"+id, pr)
		}
		reason, status := "readback_ok", "executed"
		if result == "failed" {
			reason, status = "readback_mismatch", "failed"
		}
		e.execute(id, executor, `200 {"status":"`+status+`"}`, ran(map[string]any{"nonce": fmt.Sprintf("%032x", nonces), "result": result, "reason": reason, "external_ref": review}))
	}
	e.repo("repo:closed", "private", "person:1")
	e.object("pull_request", "pr:R_fake#7", "{repo:closed}", `{}`)
	e.object("pull_request", "pr:R_fake#8", "{repo:closed}", `{}`)
	const unknown, unavailable = `404 {"code":"unknown_review"}`, `503 {"code":"review_unavailable"}`

	wants("기록이 없음", "9001", unknown)
	post("p-7", "post_review_comment", "publisher", "pr:R_fake#7", "9001", "succeeded")
	posted := `200 {"review_id":"9001","action_type":"post_review_comment","pr":"pr:R_fake#7","result":"succeeded"}`
	wants("비공개 저장소의 PR에 올린 리뷰", "9001", posted)
	wants("다른 번호", "900", unknown)
	// 숨긴 실행도 external_ref에 같은 리뷰를 적음
	post("p-hide", "dismiss_review_comment", "guard", "pr:R_fake#8", "9001", "succeeded")
	wants("같은 리뷰를 숨긴 실행", "9001", posted)
	post("p-hide-2", "dismiss_review_comment", "guard", "pr:R_fake#8", "9002", "succeeded")
	wants("숨긴 실행만 있음", "9002", unknown)
	post("p-failed", "post_review_comment", "publisher", "pr:R_fake#8", "9003", "failed")
	wants("되읽기가 어긋난 게시", "9003", `200 {"review_id":"9003","action_type":"post_review_comment","pr":"pr:R_fake#8","result":"failed"}`)

	post("p-again", "post_review_comment", "publisher", "pr:R_fake#7", "9003", "succeeded")
	wants("같은 리뷰를 남긴 게시가 둘", "9003", `409 {"code":"ambiguous_review"}`)

	log.Reset()
	post("p-lost", "post_review_comment", "publisher", "", "9004", "succeeded")
	wants("대상을 모름", "9004", unavailable)
	post("p-gone", "post_review_comment", "publisher", "pr:R_fake#7", "9005", "succeeded")
	e.exec("DELETE FROM link_execution_of WHERE to_id = 'proposal:p-gone'")
	wants("제안을 모름", "9005", unavailable)
	if got := strings.Count(log.String(), "level=ERROR"); got != 2 {
		e.Errorf("읽지 못한 까닭의 로그 %d개: %s", got, log.String())
	}
}
