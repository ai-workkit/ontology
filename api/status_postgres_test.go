//go:build integration

package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
)

// status는 런타임이 읽은 상태. 기한은 제안마다 달라 이름으로 바꿈.
func (e proposalEnv) status(id string, expires int64) string {
	e.Helper()
	r := httptest.NewRequest(http.MethodGet, "/v1/proposals/"+id+"/status", nil)
	reqauth.Sign(r, nil, statusReader, recordKeys(e.T)[statusReader][0], time.Now())
	w := httptest.NewRecorder()
	e.reads.ServeHTTP(w, r)
	body := strings.ReplaceAll(w.Body.String(), id, "ID")
	return fmt.Sprintf("%d %s", w.Code, strings.ReplaceAll(body, fmt.Sprintf(`"expires_at":%d`, expires), `"expires_at":T`))
}

func testProposalStatus(e proposalEnv) {
	next := 0
	propose := func() proposalAnswer {
		next++
		a := e.propose(block(fmt.Sprintf("203.0.113.%d/32", next), nil), nil)
		if a.status != http.StatusOK || a.ExpiresAt == 0 {
			e.Fatalf("제안 %+v", a)
		}
		return a
	}
	// 요청자는 어느 상태에서나 같은 값으로 나옴
	check := func(a proposalAnswer, want string) {
		e.Helper()
		want = strings.Replace(want, `"expires_at":T`, `"requested_by":"bot:ops-board","on_behalf_of":"person:1","expires_at":T`, 1)
		e.equal("상태", e.status(a.ProposalID, a.ExpiresAt), want)
	}
	signed := map[string]any{"kind": "signed", "at": finished - 10}

	a := propose()
	const pending = `200 {"proposal_id":"ID","status":"pending","expires_at":T}`
	check(a, pending)
	e.decide(a.ProposalID, `200 {"status":"pending"}`, approve("person:2"))
	check(a, pending)
	e.decide(a.ProposalID, `200 {"status":"approved"}`, signed)
	check(a, `200 {"proposal_id":"ID","status":"approved","expires_at":T}`)
	// 외부 ID에 든 차단 대역은 나오지 않음
	e.execute(a.ProposalID, "guard", `200 {"status":"executed"}`, ran(map[string]any{"external_ref": "edge/203.0.113.1/32"}))
	const execution = `,"execution":{"result":"%s","readback_ok":%t,"started_at":1799999997,"finished_at":1800000000}}`
	check(a, `200 {"proposal_id":"ID","status":"executed","expires_at":T`+fmt.Sprintf(execution, "succeeded", true))

	a = propose()
	e.execute(a.ProposalID, "guard", `200 {"status":"executed"}`, ran(map[string]any{"nonce": strings.Repeat("0b", 16), "reason": "human"}))
	check(a, `200 {"proposal_id":"ID","status":"executed","expires_at":T`+fmt.Sprintf(execution, "succeeded", false))

	a = propose()
	e.execute(a.ProposalID, "guard", `200 {"status":"failed"}`, ran(map[string]any{"nonce": strings.Repeat("0c", 16), "result": "failed", "reason": "readback_absent", "external_ref": ""}))
	check(a, `200 {"proposal_id":"ID","status":"failed","refusal":"readback_absent","expires_at":T`+fmt.Sprintf(execution, "failed", false))

	a = propose()
	e.decide(a.ProposalID, `200 {"status":"failed"}`, map[string]any{"kind": "failed", "refusal": "sign_failed", "at": finished})
	check(a, `200 {"proposal_id":"ID","status":"failed","refusal":"sign_failed","expires_at":T}`)

	a = propose()
	e.decide(a.ProposalID, `200 {"status":"rejected"}`, map[string]any{"kind": "rejected", "actor": "person:2", "role": "security-approver", "at": finished})
	check(a, `200 {"proposal_id":"ID","status":"rejected","expires_at":T}`)

	a = propose()
	e.decide(a.ProposalID, `200 {"status":"rejected"}`, reject("person:2", "weak_evidence"))
	check(a, `200 {"proposal_id":"ID","status":"rejected","refusal":"weak_evidence","expires_at":T}`)

	a = propose()
	e.exec("INSERT INTO proposal_event (id, proposal, status, actor, occurred_at) VALUES ('proposal_event:x', 'proposal:' || $1, 'expired', 'svc:approval', now())", a.ProposalID)
	check(a, `200 {"proposal_id":"ID","status":"expired","expires_at":T}`)

	// 사람이 요청하지 않은 제안도 필드를 빼지 않음. 요청자를 주지 않는 옛 서버와 구분됨
	e.object("team", "team:ops", "{}", `{}`)
	scheduled := e.propose(block("203.0.113.200/32", nil), map[string]any{"trigger": "schedule", "on_behalf_of": nil, "act_chain": []string{"bot:ops-board"}})
	e.equal("예약 실행의 상태", e.status(scheduled.ProposalID, scheduled.ExpiresAt),
		`200 {"proposal_id":"ID","status":"pending","requested_by":"bot:ops-board","on_behalf_of":"","expires_at":T}`)

	refused := e.propose(block("10.0.0.0/24", nil), nil)
	if refused.Refusal == "" {
		e.Fatalf("거부되지 않음: %+v", refused)
	}
	got := e.status(refused.ProposalID, 0)
	if want := `200 {"proposal_id":"ID","status":"refused","refusal":"` + refused.Refusal + `"`; !strings.HasPrefix(got, want) {
		e.Errorf("거부된 제안: %s, 기대값 %s…", got, want)
	}

	// 끝난 제안은 승인 게이트에는 여전히 없는 것이고, 없는 제안은 둘 다에 없음
	if code, body := e.get(a.ProposalID); code != http.StatusNotFound {
		e.Errorf("승인 게이트가 읽은 끝난 제안 %d %s", code, body)
	}
	e.equal("없는 제안", e.status("p-nothing", 0), `404 {"code":"unknown_proposal"}`)
	e.exec("UPDATE obj_proposal SET deleted_at = now() WHERE id = 'proposal:' || $1", a.ProposalID)
	check(a, `404 {"code":"unknown_proposal"}`)
	e.exec("UPDATE obj_proposal SET deleted_at = NULL WHERE id = 'proposal:' || $1", a.ProposalID)

	mux := http.NewServeMux()
	mux.Handle("GET /v1/proposals/{id}/status", ProposalStatus(e.admin, recordKeys(e.T), slog.New(slog.DiscardHandler)))
	e.reads = mux
	check(a, `503 {"code":"proposal_unavailable"}`) // 행 보안을 받지 않는 접속
}
