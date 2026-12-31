package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"

	"ontology/authz"
	"ontology/defs"
	"ontology/proposals"
)

type submitted func(token, traceparent string, r proposals.Request) (proposals.Receipt, error)

func (f submitted) Submit(_ context.Context, token, traceparent string, r proposals.Request) (proposals.Receipt, error) {
	return f(token, traceparent, r)
}

func TestSubmitProposal(t *testing.T) {
	const body = `{"action":"block_ip","params":{"ttl":60},"reason":"r","evidence_refs":["alert:1"],"attachments":[{"name":"a","content":"YQ=="}]}`
	const secret = "원인의 자세한 글"
	pending := proposals.Receipt{ProposalID: "p-1", Status: "pending", ExpiresAt: 1, Card: "ab", Message: []byte(`{"text":"t"}`)}
	documented, codes := documentedQuery(t, "/v1/proposals", "post")
	seen := map[int]bool{}
	for name, c := range map[string]struct {
		authorization, body string
		receipt             proposals.Receipt
		err                 error
		status              int
		want                string
	}{
		"접수":          {receipt: pending, status: 200, want: `{"proposal_id":"p-1","status":"pending","expires_at":1,"card_sha256":"ab","message":{"text":"t"}}`},
		"이미 승인됨":      {receipt: proposals.Receipt{ProposalID: "p-1", Status: "approved", ExpiresAt: 1}, status: 200, want: `{"proposal_id":"p-1","status":"approved","expires_at":1}`},
		"거부":          {receipt: proposals.Receipt{ProposalID: "p-1", Status: "refused", Refusal: "validation:a", Reason: "이유"}, status: 422, want: `{"code":"proposal_refused","proposal_id":"p-1","refusal":"validation:a","reason":"이유"}`},
		"틀린 파라미터":     {err: &proposals.InvalidError{Reason: "이유"}, status: 400, want: `{"code":"bad_request","reason":"이유"}`},
		"JSON이 아님":    {body: "{", status: 400, want: `{"code":"bad_request"}`},
		"모르는 필드":      {body: `{"action":"a","requested_by":"bot:b"}`, status: 400, want: `{"code":"bad_request"}`},
		"큰 본문":        {body: strings.Repeat(" ", 1<<20+1), status: 413, want: `{"code":"too_large"}`},
		"토큰이 없음":      {authorization: "-", status: 401, want: `{"code":"unauthorized"}`},
		"다른 인증 방식":    {authorization: "Basic YTpi", status: 401, want: `{"code":"unauthorized"}`},
		"믿지 않는 토큰":    {err: authz.ErrTokenUntrusted, status: 401, want: `{"code":"unauthorized"}`},
		"만료된 토큰":      {err: authz.ErrTokenExpired, status: 401, want: `{"code":"unauthorized"}`},
		"다른 대상의 토큰":   {err: authz.ErrTokenAudience, status: 401, want: `{"code":"unauthorized"}`},
		"계약과 다른 토큰":   {err: fmt.Errorf("%w: a", authz.ErrTokenInvalid), status: 401, want: `{"code":"unauthorized"}`},
		"범위 밖":        {err: authz.ErrBotScope, status: 403, want: `{"code":"not_proposer"}`},
		"요청자 없음":      {err: authz.ErrNoRequester, status: 403, want: `{"code":"not_proposer"}`},
		"모르는 요청자":     {err: authz.ErrUnknownSubject, status: 403, want: `{"code":"not_proposer"}`},
		"정의에 없는 봇":    {err: proposals.ErrNotProposer, status: 403, want: `{"code":"not_proposer"}`},
		"승인되지 않은 실행":  {err: proposals.ErrNotApproved, status: 403, want: `{"code":"not_proposer"}`},
		"게이트에서 끝남":    {err: proposals.ErrClosed, status: 409, want: `{"code":"proposal_closed"}`},
		"DB나 게이트의 오류": {err: errors.New(secret), status: 503, want: `{"code":"proposal_unavailable"}`},
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			submit := submitted(func(token, traceparent string, r proposals.Request) (proposals.Receipt, error) {
				called = true
				if token != "tok" || traceparent != "tp" || r.Action != "block_ip" || r.Params["ttl"] != 60.0 || string(r.Attachments[0].Content) != "a" {
					t.Errorf("넘긴 값 %q %q %+v", token, traceparent, r)
				}
				return c.receipt, c.err
			})
			sent := c.body
			if sent == "" {
				sent = body
			}
			r := httptest.NewRequest(http.MethodPost, "/v1/proposals", strings.NewReader(sent))
			switch c.authorization {
			case "":
				r.Header.Set("Authorization", "Bearer tok")
			case "-":
			default:
				r.Header.Set("Authorization", c.authorization)
			}
			r.Header.Set("traceparent", "tp")
			w := httptest.NewRecorder()
			SubmitProposal(submit, slog.New(slog.DiscardHandler)).ServeHTTP(w, r)
			if w.Code != c.status || w.Body.String() != c.want {
				t.Errorf("응답 %d %s, 기대값 %d %s", w.Code, w.Body, c.status, c.want)
			}
			if handled := c.err != nil || c.receipt.Status != ""; called != handled {
				t.Errorf("제안을 받음 %t", called)
			}
			seen[w.Code] = true
		})
	}
	if !maps.Equal(seen, documented) {
		t.Errorf("테스트한 상태 %v, openapi.yaml의 상태 %v", seen, documented)
	}
	for _, code := range []string{"not_proposer", "proposal_closed", "proposal_refused", "proposal_unavailable", "unknown_proposal"} {
		if !codes[code] {
			t.Errorf("openapi.yaml의 code에 %s가 없음", code)
		}
	}
}

func TestProposalRefusesCaller(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("GET /v1/proposals/{id}", Proposal(nil, nil, definitions(t), queryKeys(t), slog.New(slog.DiscardHandler)))
	for name, c := range map[string]struct {
		id, caller, key, body string
		status                int
		want                  string
	}{
		"서명이 틀림":        {"p-1", proposalReader, "0a", "", 401, `{"code":"unauthorized"}`},
		"approval이 아님":  {"p-1", "bot-runtime", "0a", "", 403, `{"code":"wrong_caller"}`},
		"모르는 글자":        {"a%2Fb", proposalReader, "0d", "", 404, `{"code":"unknown_proposal"}`},
		"긴 ID":          {strings.Repeat("a", 129), proposalReader, "0d", "", 404, `{"code":"unknown_proposal"}`},
		"사람이 아닌 viewer": {"p-1?viewer=bot:a", proposalReader, "0d", "", 400, `{"code":"bad_request"}`},
		"빈 viewer":      {"p-1?viewer=", proposalReader, "0d", "", 400, `{"code":"bad_request"}`},
		"겹친 viewer":     {"p-1?viewer=person:1&viewer=person:2", proposalReader, "0d", "", 400, `{"code":"bad_request"}`},
		"4KiB를 넘는 본문":   {"p-1", proposalReader, "0d", strings.Repeat(" ", 4<<10+1), 413, `{"code":"too_large"}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/v1/proposals/"+c.id, strings.NewReader(c.body))
			reqauth.Sign(r, []byte(c.body), c.caller, testKey(t, c.key), time.Now())
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != c.status || w.Body.String() != c.want {
				t.Errorf("응답 %d %s, 기대값 %d %s", w.Code, w.Body, c.status, c.want)
			}
		})
	}
	// 200과 503은 DB가 있어야 해 TestProposalsPostgres가 봄
	statuses, _ := documentedQuery(t, "/v1/proposals/{id}", "get")
	if want := map[int]bool{200: true, 400: true, 401: true, 403: true, 404: true, 413: true, 503: true}; !maps.Equal(statuses, want) {
		t.Errorf("openapi.yaml의 상태 %v", statuses)
	}
}

func TestProposalStatusRefuses(t *testing.T) {
	keys := queryKeys(t)
	keys["guard"], keys["bot-record"] = []reqauth.Key{testKey(t, "0f")}, []reqauth.Key{testKey(t, "0b")}
	mux := http.NewServeMux()
	mux.Handle("GET /v1/proposals/{id}/status", ProposalStatus(nil, keys, slog.New(slog.DiscardHandler)))
	for name, c := range map[string]struct {
		id, caller, key, body string
		status                int
		want                  string
	}{
		"서명이 틀림":      {"p-1", statusReader, "0d", "", 401, `{"code":"unauthorized"}`},
		"승인 게이트":      {"p-1", "approval", "0d", "", 403, `{"code":"wrong_caller"}`},
		"실행기":         {"p-1", "guard", "0f", "", 403, `{"code":"wrong_caller"}`},
		"기록 저장소":      {"p-1", "bot-record", "0b", "", 403, `{"code":"wrong_caller"}`},
		"모르는 글자":      {"a%2Fb", statusReader, "0a", "", 404, `{"code":"unknown_proposal"}`},
		"4KiB를 넘는 본문": {"p-1", statusReader, "0a", strings.Repeat(" ", 4<<10+1), 413, `{"code":"too_large"}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/v1/proposals/"+c.id+"/status", strings.NewReader(c.body))
			reqauth.Sign(r, []byte(c.body), c.caller, testKey(t, c.key), time.Now())
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != c.status || w.Body.String() != c.want {
				t.Errorf("응답 %d %s, 기대값 %d %s", w.Code, w.Body, c.status, c.want)
			}
		})
	}
	// 200과 503은 DB가 있어야 해 TestProposalsPostgres가 봄
	statuses, _ := documentedQuery(t, "/v1/proposals/{id}/status", "get")
	if want := map[int]bool{200: true, 401: true, 403: true, 404: true, 413: true, 503: true}; !maps.Equal(statuses, want) {
		t.Errorf("openapi.yaml의 상태 %v", statuses)
	}
}

type fakeSignChecker struct{ err error }

func (f fakeSignChecker) Check(_ context.Context, id string, _ func(defs.Object) string) (proposals.SignCheck, error) {
	return proposals.SignCheck{ID: id, Checked: []string{}}, f.err
}

func TestSignCheckAnswers(t *testing.T) {
	keys := queryKeys(t)
	keys["publisher"] = []reqauth.Key{testKey(t, "0f")}
	seen := map[int]bool{}
	for name, c := range map[string]struct {
		id, caller, key, body string
		err                   error
		status                int
		want                  string
	}{
		"판정함":          {id: "p-1", status: 200, want: `{"proposal_id":"p-1","action_type_version":"","checked":[],"refused":"","current_sha":"","stale":false}`},
		"서명이 틀림":       {id: "p-1", key: "0a", status: 401, want: `{"code":"unauthorized"}`},
		"approval이 아님": {id: "p-1", caller: "publisher", key: "0f", status: 403, want: `{"code":"wrong_caller"}`},
		"모르는 글자":       {id: "a%2Fb", status: 404, want: `{"code":"unknown_proposal"}`},
		"없는 제안":        {id: "p-1", err: proposals.ErrNotFound, status: 404, want: `{"code":"unknown_proposal"}`},
		"정의가 바뀜":       {id: "p-1", err: proposals.ErrActionChanged, status: 409, want: `{"code":"action_changed"}`},
		"4KiB를 넘는 본문":  {id: "p-1", body: strings.Repeat(" ", 4<<10+1), status: 413, want: `{"code":"too_large"}`},
		"커밋을 모름":       {id: "p-1", err: proposals.ErrCommitUnknown, status: 503, want: `{"code":"sign_check_unavailable"}`},
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.Handle("GET /v1/proposals/{id}/sign-check", SignCheck(fakeSignChecker{c.err}, keys, slog.New(slog.DiscardHandler)))
			r := httptest.NewRequest(http.MethodGet, "/v1/proposals/"+c.id+"/sign-check", strings.NewReader(c.body))
			reqauth.Sign(r, []byte(c.body), cmp.Or(c.caller, proposalReader), testKey(t, cmp.Or(c.key, "0d")), time.Now())
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != c.status || w.Body.String() != c.want {
				t.Errorf("응답 %d %s, 기대값 %d %s", w.Code, w.Body, c.status, c.want)
			}
			seen[w.Code] = true
		})
	}
	statuses, codes := documentedQuery(t, "/v1/proposals/{id}/sign-check", "get")
	if !maps.Equal(seen, statuses) || !codes["sign_check_unavailable"] {
		t.Errorf("테스트한 상태 %v, openapi.yaml의 상태 %v, code %v", seen, statuses, codes)
	}
}
