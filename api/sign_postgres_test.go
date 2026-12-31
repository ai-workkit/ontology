//go:build integration

package api

import (
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"

	"ontology/defs"
	"ontology/proposals"
)

// signCheck는 승인 게이트가 서명 직전에 받은 답. 제안의 ID와 정의의 버전은 이름으로 바꿈.
func (e proposalEnv) signCheck(id, action string) string {
	e.Helper()
	r := httptest.NewRequest(http.MethodGet, "/v1/proposals/"+id+"/sign-check", nil)
	reqauth.Sign(r, nil, proposalReader, testKey(e.T, "0d"), time.Now())
	w := httptest.NewRecorder()
	e.reads.ServeHTTP(w, r)
	return fmt.Sprintf("%d %s", w.Code, strings.NewReplacer(id, "ID", `"`+e.versions[action]+`"`, "V").Replace(w.Body.String()))
}

// signed는 200인 답. checked는 쉼표로 이은 규칙.
func signed(checked, refused, sha string, stale bool) string {
	return fmt.Sprintf(`200 {"proposal_id":"ID","action_type_version":V,"checked":["%s"],"refused":%q,"current_sha":%q,"stale":%t}`,
		strings.ReplaceAll(checked, ",", `","`), refused, sha, stale)
}

// checkWith는 다른 확인기로 답하게 함.
func (e *proposalEnv) checkWith(checker SignChecker) {
	mux := http.NewServeMux()
	mux.Handle("GET /v1/proposals/{id}/sign-check", SignCheck(checker, queryKeys(e.T), slog.New(slog.DiscardHandler)))
	e.reads = mux
}

const blockRules = "public_only,max_width,not_allowlisted,no_active_overlap"

func testSignCheck(e proposalEnv) {
	a := e.propose(block("203.0.113.0/24", nil), nil)
	e.want("차단", a, 200, "")
	check := func(name, want string) {
		e.Helper()
		e.equal(name, e.signCheck(a.ProposalID, "block_ip"), want)
	}
	check("접수한 그대로", signed(blockRules, "", "", false))
	e.decide(a.ProposalID, `200 {"status":"pending"}`, approve("person:2"))
	check("한 명이 승인함", signed(blockRules, "", "", false))

	// 접수할 때의 판정을 돌려주지 않고 지금 상태로 다시 봄
	e.object("ip_block", "ip_block:1", "{security}", `{"cidr": "203.0.113.128/25"}`)
	e.exec("UPDATE obj_ip_block SET observed_at = now()")
	check("그 사이 겹친 차단", signed(blockRules, "no_active_overlap", "", false))
	e.exec("UPDATE obj_ip_block SET removed_at = now()")
	check("차단이 풀림", signed(blockRules, "", "", false))

	// 지금 정의에는 서명 단계가 없는 규칙이 없어 하나를 바꿈
	narrowed := e.actions["block_ip"]
	narrowed.Validation = slices.Clone(narrowed.Validation)
	narrowed.Validation[1].Stages = []string{"propose", "execute"}
	other := e
	other.checkWith(proposals.NewSignChecker(e.api, definitions(e.T), map[string]defs.Action{"block_ip": narrowed}, e.config))
	e.equal("서명 단계가 아닌 규칙", other.signCheck(a.ProposalID, "block_ip"), signed("public_only,not_allowlisted,no_active_overlap", "", "", false))

	// 자기 자신은 중복이 아니고 다른 대기 제안은 중복임
	issue := func(title string) proposalAnswer {
		return e.propose(map[string]any{"action": "create_issue", "reason": title, "evidence_refs": []string{"alert:1"},
			"attachments": []map[string]string{{"name": "body.md", "content": base64.StdEncoding.EncodeToString([]byte("본문"))}},
			"params":      map[string]any{"tracker": "github", "container": "acme/api", "title": title, "body": "body.md", "labels": []string{"slow"}, "dedupe_key": "k", "evidence": "alert:1"}}, nil)
	}
	first := issue("첫째")
	e.want("이슈", first, 200, "")
	const issueRules = "container_allowed,no_open_duplicate,no_customer_data"
	e.equal("이슈", e.signCheck(first.ProposalID, "create_issue"), signed(issueRules, "", "", true)) // 근거인 alert:1을 읽은 지 오래됨
	e.exec("UPDATE obj_alert SET observed_at = now()")
	e.equal("이슈", e.signCheck(first.ProposalID, "create_issue"), signed(issueRules, "", "", false))
	e.exec("UPDATE obj_alert SET markings = '{data:customer}'")
	e.equal("근거에 고객 표지가 붙음", e.signCheck(first.ProposalID, "create_issue"), signed(issueRules, "no_customer_data", "", false))
	e.exec(`INSERT INTO obj_proposal (id, source_system, source_version, observed_at, markings, action_type, params, status, expires_at)
		VALUES ('proposal:other', 'action', '1', now(), '{}', 'create_issue', '{"dedupe_key": "k"}', 'pending', now() + interval '1 hour')`)
	e.equal("중복", e.signCheck(first.ProposalID, "create_issue"), signed("container_allowed,no_open_duplicate", "no_open_duplicate", "", false))
}

// review는 PR pr:1#2의 head에 묶인 리뷰 제안.
func (e proposalEnv) review(head string) proposalAnswer {
	e.Helper()
	e.repo("repo:1", "public")
	e.object("pull_request", "pr:1#2", "{}", fmt.Sprintf(`{"head_sha": %q, "changed_paths": ["a.go"], "state": "open"}`, head))
	e.link("pr_in", "pr:1#2", "repo:1")
	e.object("bot_run", "bot_run:"+trace, "{}", `{}`)
	e.link("run_on", "bot_run:"+trace, "pr:1#2")
	e.exec("UPDATE obj_pull_request SET observed_at = now()")
	a := e.propose(map[string]any{"action": "post_review_comment", "reason": "리뷰",
		"attachments": []map[string]string{{"name": "c.json", "content": base64.StdEncoding.EncodeToString([]byte(`[{"path": "a.go", "line": 1, "body": "b"}]`))}},
		"params":      map[string]any{"pr": "pr:1#2", "head_sha": head, "comments": "c.json", "summary": "요약"}},
		map[string]any{"sub": "bot:review-bot", "act_chain": []string{"slack:T1/U1", "bot:review-bot"}})
	e.want("리뷰", a, 200, "")
	return a
}

func testSignCheckCommit(e proposalEnv) {
	head, next := strings.Repeat("a", 40), strings.Repeat("b", 40)
	a := e.review(head)
	check := func(name, want string) {
		e.Helper()
		e.equal(name, e.signCheck(a.ProposalID, "post_review_comment"), want)
	}
	// 첨부의 바이트를 저장하지 않아 paths_changed와 comment_count는 돌리지 못함
	check("접수한 그대로", signed("pr_of_run,head_sha_current,once_per_run", "", head, false))
	e.exec("UPDATE obj_pull_request SET observed_at = now() - interval '3 hours'")
	check("오래 읽지 못한 PR", signed("pr_of_run,head_sha_current,once_per_run", "", head, true))
	e.exec("UPDATE obj_pull_request SET observed_at = now(), head_sha = $1", next)
	check("새 커밋", signed("pr_of_run,head_sha_current", "head_sha_current", next, false))
	e.exec("UPDATE obj_pull_request SET head_sha = NULL")
	check("커밋을 모름", `503 {"code":"sign_check_unavailable"}`)
	e.exec("UPDATE obj_pull_request SET head_sha = $1, deleted_at = now()", head)
	check("지워진 PR", `503 {"code":"sign_check_unavailable"}`)
}

func testSignCheckStale(e proposalEnv) {
	a := e.propose(block("203.0.113.0/24", nil), nil)
	e.want("차단", a, 200, "")
	check := func(name, id, action, want string) {
		e.Helper()
		e.equal(name, e.signCheck(id, action), want)
	}
	e.object("ip_block", "ip_block:1", "{security}", `{"cidr": "198.18.0.0/24"}`)
	e.exec("UPDATE obj_ip_block SET observed_at = now() - interval '29 minutes'")
	check("목표 안", a.ProposalID, "block_ip", signed(blockRules, "", "", false))
	e.exec("UPDATE obj_ip_block SET observed_at = now() - interval '31 minutes'")
	check("목표를 넘긴 차단", a.ProposalID, "block_ip", signed(blockRules, "", "", true))
	e.exec("UPDATE obj_ip_block SET removed_at = now()")
	check("읽지 않은 차단", a.ProposalID, "block_ip", signed(blockRules, "", "", false))

	// 장애의 알림은 링크만 읽어도 링크를 쓴 알림의 신선도를 봄
	e.object("service", "service:a", "{}", `{"tier": 1}`)
	e.object("alert", "alert:2", "{}", `{"rule": "Slow", "severity": "page"}`)
	e.object("alert", "alert:3", "{}", `{"rule": "Other", "severity": "page"}`)
	e.object("incident", "incident:1", "{}", `{}`)
	for _, l := range [][3]string{{"alert_on", "alert:2", "service:a"}, {"alert_on", "alert:3", "service:a"}, {"incident_from", "incident:1", "alert:3"},
		{"service_in_repo", "service:a", "repo:1"}, {"repo_owned_by", "repo:1", "team:a"}} {
		e.link(l[0], l[1], l[2])
	}
	e.repo("repo:1", "public")
	e.object("team", "team:a", "{}", `{}`)
	e.exec("UPDATE obj_service SET observed_at = now(); UPDATE obj_repo SET observed_at = now(); UPDATE obj_incident SET observed_at = now(); UPDATE obj_alert SET observed_at = now()")
	mute := e.propose(map[string]any{"action": "mute_alert", "reason": "장애 대응", "evidence_refs": []string{"alert:2"},
		"params": map[string]any{"alert": "alert:2", "matchers": []string{"alertname=Slow"}, "duration": 3600, "reason": "장애 대응"}},
		map[string]any{"actions": []string{"mute_alert"}})
	e.want("음소거", mute, 200, "")
	const muteRules = "single_alert,slo_needs_incident,active_mutes"
	check("음소거", mute.ProposalID, "mute_alert", signed(muteRules, "", "", false))
	e.exec("UPDATE obj_alert SET observed_at = now() - interval '31 minutes' WHERE id = 'alert:3'")
	check("링크를 읽은 알림이 오래됨", mute.ProposalID, "mute_alert", signed(muteRules, "", "", true))
	e.exec("UPDATE obj_alert SET resolved_at = now() WHERE id = 'alert:3'")
	check("다시 읽지 않는 알림", mute.ProposalID, "mute_alert", signed(muteRules, "", "", false))
}

func testSignCheckUnavailable(e proposalEnv) {
	propose := func(cidr string) string {
		e.Helper()
		a := e.propose(block(cidr, nil), nil)
		e.want(cidr, a, 200, "")
		return a.ProposalID
	}
	const unknown = `404 {"code":"unknown_proposal"}`
	e.equal("없는 제안", e.signCheck("p-nothing", ""), unknown)
	rejected := propose("203.0.113.0/28")
	e.decide(rejected, `200 {"status":"rejected"}`, map[string]any{"kind": "rejected", "actor": "person:2", "role": "security-approver", "at": finished})
	e.equal("거절된 제안", e.signCheck(rejected, "block_ip"), unknown)

	// 기록한 제안은 고칠 수 없어 버전만 다른 사본을 넣음
	e.exec(`INSERT INTO obj_proposal SELECT (jsonb_populate_record(p, '{"id": "proposal:p-old", "action_type_version": "old"}')).* FROM obj_proposal p WHERE id = 'proposal:' || $1`,
		propose("203.0.113.16/28"))
	e.equal("정의가 바뀜", e.signCheck("p-old", "block_ip"), `409 {"code":"action_changed"}`)

	const unavailable = `503 {"code":"sign_check_unavailable"}`
	broken := propose("203.0.113.32/28")
	other := e
	other.checkWith(proposals.NewSignChecker(e.admin, definitions(e.T), e.actions, e.config))
	e.equal("행 보안을 받지 않는 접속", other.signCheck(broken, "block_ip"), unavailable)

	e.object("ip_block", "ip_block:1", "{security}", `{"cidr": "대역이 아님"}`)
	e.equal("돌리지 못한 규칙", e.signCheck(broken, "block_ip"), unavailable)
}
