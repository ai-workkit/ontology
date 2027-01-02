//go:build integration

package api

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"ontology/proposals"
)

// past는 viewer가 보는 지난 제안. 제안마다 한 줄.
func (e proposalEnv) past(id, viewer string) []string {
	e.Helper()
	status, body := e.get(id + "?viewer=" + viewer)
	var a struct {
		Past []struct {
			EndedAt   int64  `json:"ended_at"`
			Status    string `json:"status"`
			Refusal   string `json:"refusal"`
			Execution *struct {
				Result     string `json:"result"`
				ReadbackOK bool   `json:"readback_ok"`
			} `json:"execution"`
			Outcomes []struct {
				Kind  string `json:"kind"`
				Value any    `json:"value"`
			} `json:"outcomes"`
		} `json:"past"`
	}
	// 정한 필드 말고는 사람도 제안 ID도 나오지 않음
	_, past, found := strings.Cut(body, `"past":`)
	if status != 200 || !found || json.Unmarshal([]byte(`{"past":`+past), &a, json.RejectUnknownMembers(true)) != nil {
		e.Fatalf("응답 %d %s", status, body)
	}
	lines := []string{}
	for _, p := range a.Past {
		execution := "-"
		if p.Execution != nil {
			execution = fmt.Sprintf("%s/%t", p.Execution.Result, p.Execution.ReadbackOK)
		}
		lines = append(lines, fmt.Sprintf("%d %s %s %s %v", p.EndedAt-finished, p.Status, p.Refusal, execution, p.Outcomes))
	}
	return lines
}

func (e proposalEnv) history(what, id, viewer string, want ...string) {
	e.Helper()
	e.equal(what, strings.Join(e.past(id, viewer), "\n"), strings.Join(want, "\n"))
}

// ended는 finished에서 at초 지난 때 끝난 제안. status가 pending이면 끝나지 않은 제안.
func (e proposalEnv) ended(id, action, target, markings, status, refusal string, at int64) {
	e.Helper()
	e.object("proposal", "proposal:"+id, markings, fmt.Sprintf(`{"action_type": %q, "action_type_version": "1", "target_ref": %q, "status": "pending",
		"params": {}, "reason": "지난 이유", "requested_by": "bot:ops-board", "on_behalf_of": "person:8"}`, action, target))
	if status != "pending" {
		e.exec("INSERT INTO proposal_event (id, proposal, status, refusal, actor, occurred_at) VALUES ('proposal_event:' || $1, 'proposal:' || $1, $2, nullif($3, ''), 'person:9', to_timestamp($4))", id, status, refusal, finished+at)
	}
}

func (e proposalEnv) judged(id, markings, kind, value string) {
	e.Helper()
	outcome := "outcome:" + kind + ":proposal:" + id
	e.object("outcome", outcome, markings, fmt.Sprintf(`{"subject": "proposal:%s", "kind": %q, "value": %s, "decided_by": "rule"}`, id, kind, value))
	e.link("outcome_of", outcome, "proposal:"+id)
}

func testPastDecisions(e proposalEnv) {
	const target = "203.0.113.0/24"
	first := e.propose(block(target, map[string]any{"reason": "처음"}), nil).ProposalID
	e.history("지난 제안이 없음", first, "person:1")
	if _, body := e.get(first); strings.Contains(body, `"past"`) {
		e.Errorf("viewer가 없는 응답: %s", body)
	}
	e.decide(first, `200 {"status":"rejected"}`, reject("person:2", "wrong_target"))
	second := e.propose(block(target, map[string]any{"reason": "둘째"}), nil).ProposalID
	e.execute(second, "guard", `200 {"status":"failed"}`, ran(map[string]any{"result": "failed", "reason": "readback_absent", "finished_at": finished + 1}))

	now := e.propose(block(target, nil), nil).ProposalID
	rejected, failed := "0 rejected wrong_target - []", "1 failed readback_absent failed/false []"
	e.history("기록한 대로", now, "person:1", failed, rejected)
	e.decide(now, `200 {"status":"approved"}`, map[string]any{"kind": "signed", "at": finished})
	e.history("승인된 제안은 끝난 것이 아님", now, "person:1", failed, rejected)

	// 다른 액션, 다른 대상, 끝나지 않은 제안, 접수 때 거부한 제안, 지워진 제안은 빠짐
	e.ended("action", "unblock_ip", target, "{}", "rejected", "other", 50)
	e.ended("target", "block_ip", "203.0.113.0/25", "{}", "rejected", "other", 50)
	e.ended("open", "block_ip", target, "{}", "pending", "", 50)
	e.ended("approved", "block_ip", target, "{}", "approved", "", 50)
	e.ended("refused", "block_ip", target, "{}", "refused", "limit:per_target_open_proposals", 50)
	e.object("proposal", "proposal:gone", "{}", `{"action_type": "block_ip", "target_ref": "`+target+`", "status": "pending", "deleted_at": "2026-12-30T00:00:00Z"}`)
	e.exec("INSERT INTO proposal_event (id, proposal, status, actor, occurred_at) VALUES ('proposal_event:gone', 'proposal:gone', 'rejected', 'person:9', to_timestamp($1))", finished+50)
	e.history("빠지는 제안", now, "person:1", failed, rejected)

	e.ended("expired", "block_ip", target, "{}", "expired", "", 2)
	e.ended("plain", "block_ip", target, "{}", "rejected", "", 3)
	e.ended("unsigned", "block_ip", target, "{}", "failed", "sign_failed", 4)
	e.ended("done", "block_ip", target, "{}", "executed", "", 9)
	e.object("execution", "execution:done", "{}", `{"proposal": "proposal:done", "result": "succeeded", "readback_ok": true, "external_ref": "edge/비밀"}`)
	e.link("execution_of", "execution:done", "proposal:done")
	e.judged("done", "{}", "wrong_block", "true")
	e.judged("done", "{}", "another", "false")
	e.object("outcome", "outcome:gone", "{}", `{"subject": "proposal:done", "kind": "gone", "value": true, "deleted_at": "2026-12-30T00:00:00Z"}`)
	e.link("outcome_of", "outcome:gone", "proposal:done")
	// 뒤에 온 사건은 끝난 때와 이유를 바꾸지 않음
	e.exec("INSERT INTO proposal_event (id, proposal, status, refusal, actor, occurred_at) VALUES ('proposal_event:late', 'proposal:done', 'failed', 'late', 'person:9', to_timestamp($1))", finished+90)
	e.history("최근에 끝난 다섯", now, "person:1", "9 executed  succeeded/true [{another false} {wrong_block true}]",
		"4 failed sign_failed - []", "3 rejected  - []", "2 expired  - []", failed)

	// 보는 동안 끝난 제안은 자기의 지난 제안이 아님
	self, err := proposals.Read(e.Context(), e.api, now)
	if err != nil {
		e.Fatal(err)
	}
	e.decide(now, `200 {"status":"rejected"}`, map[string]any{"kind": "rejected", "actor": "person:2", "role": "member", "at": finished + 99})
	ctx, cancel := context.WithTimeout(e.Context(), time.Minute)
	defer cancel()
	_, past, err := viewedBy(ctx, e.decider, definitions(e.T), "person:1", self)
	if err != nil || len(past) != maxPast || past[0].EndedAt != finished+9 {
		e.Errorf("보는 동안 끝난 제안: %+v, 오류 %v", past, err)
	}
}

// 볼 수 없는 제안과 판정은 있다는 것도 알리지 않음.
func testPastHidden(e proposalEnv) {
	const target = "203.0.113.0/24"
	e.repo("repo:closed", "private", "person:1")
	e.person("person:2")
	now := e.propose(block(target, nil), nil).ProposalID
	e.ended("open", "block_ip", target, "{}", "executed", "", 1)
	e.judged("open", "{repo:closed}", "wrong_block", "true")
	for i := range maxPast {
		e.ended(fmt.Sprintf("closed-%d", i), "block_ip", target, "{repo:closed}", "rejected", "bad_timing", int64(10+i))
	}
	e.history("저장소를 읽는 사람", now, "person:1", "14 rejected bad_timing - []", "13 rejected bad_timing - []", "12 rejected bad_timing - []", "11 rejected bad_timing - []", "10 rejected bad_timing - []")
	e.exec("DELETE FROM repo_access") // 권한이 없어지면 바로 안 보임
	e.exec("INSERT INTO repo_access VALUES ('repo:closed', 'private', '{}', now())")
	for _, viewer := range []string{"person:1", "person:2"} {
		e.history("저장소를 못 읽는 사람", now, viewer, "1 executed  - []")
	}
	e.history("모르는 사람", now, "person:nobody")
	if _, body := e.get(now + "?viewer=person:nobody"); !strings.Contains(body, `"past":[]`) {
		e.Errorf("모르는 사람의 응답: %s", body)
	}

	// 읽지 못했으면 지난 제안이 없는 것처럼 답하지 않음
	e.exec("ALTER TABLE proposal_event RENAME TO moved")
	status, body := e.get(now + "?viewer=person:1")
	e.exec("ALTER TABLE moved RENAME TO proposal_event")
	if status != 503 || body != `{"code":"proposal_unavailable"}` {
		e.Errorf("지난 제안을 못 읽은 응답 %d %s", status, body)
	}
}
