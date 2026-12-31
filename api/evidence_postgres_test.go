//go:build integration

package api

import (
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"ontology/authz"
)

type evidenceAnswer struct {
	Evidence []struct {
		State   string         `json:"state"`
		Type    string         `json:"type"`
		ID      string         `json:"id"`
		Stale   *bool          `json:"stale"`
		Changed []string       `json:"changed"`
		Omitted []string       `json:"omitted"`
		Now     map[string]any `json:"now"`
		Then    map[string]any `json:"then"`
	} `json:"evidence"`
}

// evidence는 viewer가 보는 근거. 근거마다 상태, ID, 바뀐 속성, 뺀 속성, 낡음을 한 줄로 적은 것도 돌려줌.
func (e proposalEnv) evidence(id, viewer string) (evidenceAnswer, []string) {
	e.Helper()
	status, body := e.get(id + "?viewer=" + viewer)
	var a evidenceAnswer
	if err := json.Unmarshal([]byte(body), &a); status != 200 || err != nil {
		e.Fatalf("응답 %d %s: %v", status, body, err)
	}
	lines := []string{}
	for _, v := range a.Evidence {
		stale := "-"
		if v.Stale != nil {
			stale = fmt.Sprint(*v.Stale)
		}
		lines = append(lines, fmt.Sprintf("%s %s %s %v %v %s", v.State, v.Type, v.ID, v.Changed, v.Omitted, stale))
	}
	return a, lines
}

func (e proposalEnv) seen(what, id, viewer string, want ...string) evidenceAnswer {
	e.Helper()
	a, got := e.evidence(id, viewer)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		e.Fatalf("%s: 근거\n%s\n기대값\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	return a
}

func testEvidenceChanged(e proposalEnv) {
	e.object("alert", "alert:2", "{}", `{"rule": "Slow", "fired_at": "2026-12-20T00:00:00Z", "reactions": {"b": 1, "a": 2}}`)
	e.exec("UPDATE obj_alert SET observed_at = now()")
	e.exec("UPDATE obj_alert SET severity = 'low', fired_at = '2026-12-20T00:00:00Z' WHERE id = 'alert:1'") // 제안하기 전의 변경은 근거의 변경이 아님
	id := e.propose(block("203.0.113.0/24", map[string]any{"evidence_refs": []string{"alert:2", "alert:1"}}), nil).ProposalID
	a := e.seen("제안한 직후", id, "person:1", "same Alert alert:2 [] [] false", "same Alert alert:1 [] [] false")
	if now, then := a.Evidence[1].Now["severity"], a.Evidence[1].Then["severity"]; now != "low" || then != "low" {
		e.Errorf("제안한 직후의 값 %v, %v", now, then)
	}
	if status, body := e.get(id); status != 200 || strings.Contains(body, `"evidence":[`) {
		e.Errorf("viewer가 없는 응답 %d %s", status, body)
	}

	// 다시 읽기만 한 객체는 바뀐 것이 아님. 여러 번 바뀌어도 제안한 때의 값과 견줌
	e.exec("UPDATE obj_alert SET observed_at = now(), source_version = '2' WHERE id = 'alert:2'")
	e.exec("UPDATE obj_alert SET severity = 'high' WHERE id = 'alert:1'")
	e.exec("UPDATE obj_alert SET severity = 'page', resolved_at = '2026-12-31T00:00:00Z' WHERE id = 'alert:1'")
	e.exec("SELECT pg_sleep(0.01)")
	// 상태가 바뀌어 제안의 행이 새로 써져도 기준은 제안한 때
	e.exec("INSERT INTO proposal_event (id, proposal, status, actor, occurred_at) VALUES ('proposal_event:1', $1, 'approved', 'svc:approval', now())", "proposal:"+id)
	a = e.seen("바뀐 뒤", id, "person:1", "same Alert alert:2 [] [] false", "changed Alert alert:1 [resolved_at severity] [] -")
	if v := a.Evidence[1]; v.Now["severity"] != "page" || v.Then["severity"] != "low" || v.Now["resolved_at"] != "2026-12-31T00:00:00+00:00" || v.Then["resolved_at"] != nil {
		e.Errorf("지금 %v, 제안한 때 %v", v.Now, v.Then)
	}
	e.exec("UPDATE obj_alert SET severity = 'low', resolved_at = NULL, observed_at = now() - interval '31 minutes' WHERE id = 'alert:1'")
	e.seen("되돌아온 값과 낡은 객체", id, "person:1", "same Alert alert:2 [] [] false", "same Alert alert:1 [] [] true")

	e.exec("UPDATE obj_alert SET deleted_at = now(), severity = 'gone' WHERE id = 'alert:1'")
	a = e.seen("지워진 근거", id, "person:1", "same Alert alert:2 [] [] false", "deleted Alert alert:1 [] [] -")
	if v := a.Evidence[1]; v.Now != nil || v.Then["severity"] != "low" {
		e.Errorf("지워진 근거의 지금 %v, 제안한 때 %v", v.Now, v.Then)
	}
	e.exec("DELETE FROM obj_alert WHERE id = 'alert:1'") // 보관 기간이 지나 행까지 없어짐
	e.seen("없어진 근거", id, "person:1", "same Alert alert:2 [] [] false", "unavailable   [] [] -")
}

// 승인자가 못 보는 근거는 있다는 것만 알리고 ID와 값을 주지 않음.
func testEvidenceHidden(e proposalEnv) {
	e.repo("repo:closed", "private", "person:1")
	e.object("team", "team:security", "{}", `{}`)
	e.person("person:2", "team:security")
	e.object("pull_request", "pr:closed#1", "{repo:closed}", `{"title": "비밀 제목", "author": "octocat"}`)
	e.object("person", "person:3", "{}", `{"active": true, "display_name": "이름", "github_login": "octocat"}`)
	id := e.propose(block("203.0.113.0/24", map[string]any{"evidence_refs": []string{"pr:closed#1", "person:3"}}), nil).ProposalID
	e.seen("저장소를 읽는 사람", id, "person:1", "same PullRequest pr:closed#1 [] [author] true", "same Person person:3 [] [github_login jira_account_id slack_user_id] true")
	hidden := []string{"unavailable   [] [] -", "same Person person:3 [] [github_login jira_account_id slack_user_id] true"}
	e.seen("저장소를 못 읽는 사람", id, "person:2", hidden...)
	e.seen("모르는 사람", id, "person:nobody", "unavailable   [] [] -", "unavailable   [] [] -")

	// 제안한 때는 볼 수 있었어도 지금 표지로 판단함
	e.exec("UPDATE obj_person SET markings = '{security}' WHERE id = 'person:3'")
	e.seen("표지가 붙은 뒤", id, "person:1", "same PullRequest pr:closed#1 [] [author] true", "unavailable   [] [] -")
	e.exec("UPDATE obj_pull_request SET deleted_at = now() WHERE id = 'pr:closed#1'")
	e.seen("못 읽는 사람에게는 지워진 것도 같음", id, "person:2", "unavailable   [] [] -", "same Person person:3 [] [github_login jira_account_id slack_user_id] true")
	for _, viewer := range []string{"person:2", "person:nobody"} {
		if _, body := e.get(id + "?viewer=" + viewer); strings.Contains(body, "closed") || strings.Contains(body, "비밀") || strings.Contains(body, "octocat") {
			e.Errorf("%s의 응답에 못 볼 값이 있음: %s", viewer, body)
		}
	}
	// 근거를 확인하지 못했으면 근거가 없는 것처럼 답하지 않음
	mux := http.NewServeMux()
	mux.Handle("GET /v1/proposals/{id}", Proposal(e.api, authz.NewDecider(e.admin, authz.Config{}), definitions(e.T), queryKeys(e.T), slog.New(slog.DiscardHandler)))
	e.reads = mux
	if status, body := e.get(id + "?viewer=person:1"); status != 503 || body != `{"code":"proposal_unavailable"}` {
		e.Errorf("근거를 못 읽은 응답 %d %s", status, body)
	}
}

// 승인 게이트의 클라이언트는 256KiB를 넘는 응답을 버림.
func testEvidenceSize(e proposalEnv) {
	const clientLimit = 256 << 10
	refs := []string{}
	for i := range 100 {
		id := fmt.Sprintf("endpoint:%d", i)
		e.object("endpoint", id, "{}", fmt.Sprintf(`{"service": %q, "p50_ms_by_hour": %q, "slow_hours_14d": 1}`, strings.Repeat("s", 1000), strings.Repeat("9", 2000)))
		refs = append(refs, id)
	}
	id := e.propose(block("203.0.113.0/24", map[string]any{"evidence_refs": refs}), nil).ProposalID
	e.exec("UPDATE obj_endpoint SET p50_ms_by_hour = '[1]', slow_hours_14d = 2")
	_, body := e.get(id + "?viewer=person:1")
	if len(body) > clientLimit {
		e.Errorf("응답이 %d바이트", len(body))
	}
	a, lines := e.evidence(id, "person:1")
	if want := "changed Endpoint endpoint:0 [p50_ms_by_hour slow_hours_14d] [p50_ms_by_hour] true"; len(lines) != 100 || lines[0] != want {
		e.Errorf("근거 %d개, 처음 %q", len(lines), lines[0])
	}
	if v := a.Evidence[0]; v.Now["slow_hours_14d"] != 2.0 || v.Then["slow_hours_14d"] != 1.0 {
		e.Errorf("지금 %v, 제안한 때 %v", v.Now, v.Then)
	}
	last := a.Evidence[99]
	if len(last.Changed) != 2 || len(last.Omitted) != 8 || len(last.Now) != 0 {
		e.Errorf("상한 뒤의 근거 %+v", last)
	}
}
