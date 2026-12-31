//go:build integration

package api

import (
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"

	"ontology/authz"
)

// issueFor는 endpoint를 근거로 이슈를 만들자는 제안의 요청.
func issueFor(endpoint string, change map[string]any) map[string]any {
	request := map[string]any{"action": "create_issue", "reason": "p50 300ms 이상", "evidence_refs": []string{endpoint},
		"params":      map[string]any{"tracker": "github", "container": "acme/api", "title": "느림", "body": "body", "dedupe_key": endpoint, "evidence": endpoint},
		"attachments": []map[string]any{{"name": "body", "content": []byte("느린 엔드포인트")}}}
	for name, v := range change {
		request[name] = v
	}
	return request
}

// stored는 같은 DB에 저장된 질의를 부르는 쪽.
func (e proposalEnv) stored() storedEnv {
	e.Helper()
	bots, err := authz.NewBots(e.decider, e.key.public, []string{"slack:T1"})
	if err != nil {
		e.Fatal(err)
	}
	return storedEnv{env: e.env, bots: bots, key: e.key, queries: storedDefinitions(e.T)}
}

// issue는 이슈 수집기가 쓴 이슈. 이미 있으면 상태를 고침.
func (e proposalEnv) issue(id, key, category, markings string) {
	e.Helper()
	e.exec(`INSERT INTO obj_issue (id, source_system, source_version, observed_at, markings, key, status_category) VALUES ($1, 'github', '1', now(), $4::text::text[], $2, $3)
		ON CONFLICT (id) DO UPDATE SET status_category = excluded.status_category, observed_at = excluded.observed_at`, id, key, category, markings)
	e.exec("INSERT INTO link_issue_in (from_id, to_id, source_version, observed_at) VALUES ($1, 'repo:api', '1', now()) ON CONFLICT DO NOTHING", id)
}

func (e proposalEnv) links(what, want string) {
	e.Helper()
	e.equal(what, e.one(`SELECT coalesce(string_agg(l, ', ' ORDER BY l COLLATE "C"), '') FROM (
		SELECT 'evidence ' || from_id || ' ' || to_id AS l FROM link_proposal_evidence UNION ALL SELECT 'created ' || from_id || ' ' || to_id FROM link_execution_created) x`), want)
}

func testEndpointInProgress(e proposalEnv) {
	const endpoint, nonce = "endpoint:slow", "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"
	e.object("endpoint", endpoint, "{}", `{"route": "/slow", "slow_hours_14d": 100}`)
	e.object("endpoint", "endpoint:other", "{}", `{"route": "/other", "slow_hours_14d": 50}`)
	e.repo("repo:api", "public")
	stored := e.stored()
	issue := func(change map[string]any) string {
		e.Helper()
		a := e.propose(issueFor(endpoint, change), nil)
		e.want("이슈 제안", a, 200, "")
		return a.ProposalID
	}
	is := func(what, want string) {
		e.Helper()
		if got := stored.found("slow-endpoints").ids(); got != want {
			e.Errorf("%s: %q, 기대값 %q", what, got, want)
		}
	}
	is("제안이 없음", "slow other")

	id := issue(nil)
	is("기다리는 제안", "other")
	e.exec("UPDATE obj_proposal SET expires_at = expires_at - interval '2 days'")
	is("기한이 지난 제안", "slow other")
	e.exec("UPDATE obj_proposal SET expires_at = expires_at + interval '2 days'")
	e.decide(id, `200 {"status":"approved"}`, map[string]any{"kind": "signed", "at": finished - 10})
	is("승인된 제안", "other")
	e.execute(id, "guard", `200 {"status":"executed"}`, ran(map[string]any{"nonce": nonce, "external_ref": "acme/api#7"}))
	is("이슈를 아직 수집하지 않음", "other")
	e.links("수집하기 전", "evidence proposal:"+id+" "+endpoint)
	e.issue("issue:I_8", "acme/api#8", "done", "{}")
	is("다른 이슈가 닫힘", "other")
	e.issue("issue:I_7", "acme/api#7", "todo", "{}")
	e.links("수집한 뒤", "created execution:"+nonce+" issue:I_7, evidence proposal:"+id+" "+endpoint)
	is("열린 이슈", "other")
	e.issue("issue:I_7", "acme/api#7", "done", "{}")
	is("닫힌 이슈", "slow other")
	e.issue("issue:I_7", "acme/api#7", "in_progress", "{}")
	is("다시 연 이슈", "other")
	e.issue("issue:I_7", "acme/api#7", "done", "{}")

	// 끝난 제안은 이슈가 없으면 빼지 않음
	rejected := issue(map[string]any{"reason": "거절될 제안"})
	is("다시 낸 제안", "other")
	e.decide(rejected, `200 {"status":"rejected"}`, map[string]any{"kind": "rejected", "actor": "person:2", "role": "member", "at": finished})
	is("거절한 제안", "slow other")
	failed := issue(map[string]any{"reason": "만들지 못할 제안"})
	broken := map[string]any{"nonce": strings.Repeat("0b", 16), "result": "failed", "reason": "readback_absent", "external_ref": ""}
	e.execute(failed, "guard", `200 {"status":"failed"}`, ran(broken))
	is("만든 것이 없는 실패", "slow other")

	// 만든 이슈가 제안과 다르면 실패로 남지만 이슈는 열려 있음. 수집이 실행 기록보다 빨라도 이어짐
	e.issue("issue:I_9", "acme/api#9", "todo", "{}")
	mismatched := issue(map[string]any{"reason": "다르게 만들어질 제안"})
	e.execute(mismatched, "guard", `200 {"status":"failed"}`, ran(map[string]any{"nonce": strings.Repeat("0c", 16), "result": "failed", "reason": "readback_mismatch", "external_ref": "acme/api#9"}))
	is("다르게 만들어진 열린 이슈", "other")
	e.issue("issue:I_9", "acme/api#9", "done", "{}")
	is("다르게 만들어진 닫힌 이슈", "slow other")

	e.propose(block("203.0.113.0/24", map[string]any{"evidence_refs": []string{endpoint}}), nil)
	is("이슈를 만들지 않는 액션의 근거", "slow other")
}

func testRecordLinks(e proposalEnv) {
	e.object("endpoint", "endpoint:1", "{}", "{}")
	e.object("bot_run", "bot_run:1", "{}", "{}")
	// 파라미터의 근거와 evidence_refs를 한 번씩 이음. 링크의 끝이 아닌 유형은 잇지 않음
	blocked := e.propose(block("203.0.113.0/24", map[string]any{"evidence_refs": []string{"endpoint:1", "bot_run:1"}}), nil).ProposalID
	e.repo("repo:1", "public")
	e.object("service", "service:web", "{}", "{}")
	e.object("team", "team:web", "{}", "{}")
	e.link("alert_on", "alert:1", "service:web")
	e.link("service_in_repo", "service:web", "repo:1")
	e.link("repo_owned_by", "repo:1", "team:web")
	muted := e.propose(map[string]any{"action": "mute_alert", "reason": "점검", "params": map[string]any{
		"alert": "alert:1", "matchers": []string{"alertname=LoginFailures"}, "duration": 3600, "reason": "배포 중"}}, map[string]any{"actions": []string{"mute_alert"}})
	e.want("음소거 제안", muted, 200, "")
	issued := e.propose(issueFor("endpoint:1", nil), nil).ProposalID
	e.issue("issue:I_7", "acme/api#7", "todo", "{}")
	e.issue("issue:I_8", "acme/api#8", "todo", "{}")
	e.execute(blocked, "guard", `200 {"status":"executed"}`, ran(map[string]any{"nonce": strings.Repeat("01", 16), "external_ref": "edge/203.0.113.0/24"}))
	e.execute(muted.ProposalID, "guard", `200 {"status":"executed"}`, ran(map[string]any{"nonce": strings.Repeat("02", 16), "external_ref": "acme/api#8"})) // 이슈의 키와 같은 값
	e.execute(issued, "guard", `200 {"status":"executed"}`, ran(map[string]any{"nonce": strings.Repeat("03", 16), "external_ref": "acme/api#7"}))

	var want []string
	for i, id := range []string{"ip_block:" + blocked, "mute:" + muted.ProposalID, "issue:I_7"} {
		want = append(want, fmt.Sprintf("created execution:%s %s", strings.Repeat(fmt.Sprintf("0%d", i+1), 16), id))
	}
	evidence := []string{"evidence proposal:" + blocked + " alert:1", "evidence proposal:" + blocked + " endpoint:1", "evidence proposal:" + issued + " endpoint:1"}
	if issued < blocked {
		evidence = append(evidence[2:], evidence[:2]...)
	}
	all := strings.Join(append(want, evidence...), ", ")
	e.links("기록할 때", all)
	// 옛 이름을 새로 쓴 저장소의 이슈가 같은 키로 와도 처음 이은 것을 둠
	e.issue("issue:I_0", "acme/api#7", "todo", "{}")
	e.links("같은 키의 다른 이슈", all)
	e.exec("DELETE FROM obj_issue WHERE id = 'issue:I_0'")
	// 실행 기록과 이슈가 같은 때 커밋돼 서로 못 보면 이슈를 다음에 쓸 때 이음
	e.exec("DELETE FROM link_execution_created WHERE to_id = 'issue:I_7'")
	e.issue("issue:I_7", "acme/api#7", "done", "{}")
	e.links("이슈를 다시 씀", all)

	// 마이그레이션이 이미 있던 기록에 하는 일
	data, err := os.ReadFile("../migrations/0030_evidence_links.sql")
	if err != nil {
		e.Fatal(err)
	}
	_, fill, ok := strings.Cut(string(data), "-- 이미 있는 기록을 이음\n")
	if !ok {
		e.Fatal("채우는 문장을 찾지 못함")
	}
	e.exec("TRUNCATE link_proposal_evidence, link_execution_created")
	for range 2 {
		tx, err := e.admin.Begin(e.Context())
		if err != nil {
			e.Fatal(err)
		}
		if _, err := tx.Exec(e.Context(), fill, pgx.QueryExecModeSimpleProtocol); err != nil {
			e.Fatal(err)
		}
		if err := tx.Commit(e.Context()); err != nil {
			e.Fatal(err)
		}
		e.links("채운 뒤", all)
	}
}

func testLinksHidden(e proposalEnv) {
	e.repo("repo:api", "public")
	e.repo("repo:closed", "private", "person:member")
	e.stored().requester("person:member", "U2")
	e.object("endpoint", "endpoint:1", "{}", `{"route": "/1", "slow_hours_14d": 90}`)
	e.object("endpoint", "endpoint:2", "{}", `{"route": "/2", "slow_hours_14d": 80}`)
	slow := func(slack string) string {
		e.Helper()
		status, got := e.stored().ask(slack, "slow-endpoints", nil)
		if status != 200 {
			e.Fatalf("응답 %d %s", status, got)
		}
		return got
	}
	before := slow("U1")
	member := map[string]any{"on_behalf_of": "slack:T1/U2", "act_chain": []string{"slack:T1/U2", "bot:ops-board"}}
	e.object("alert", "alert:closed", "{repo:closed}", "{}")
	hidden := e.propose(issueFor("endpoint:1", map[string]any{"evidence_refs": []string{"alert:closed"}}), member).ProposalID
	open := e.propose(issueFor("endpoint:2", nil), nil).ProposalID
	e.execute(open, "guard", `200 {"status":"executed"}`, ran(map[string]any{"external_ref": "acme/api#7"}))
	e.issue("issue:I_7", "acme/api#7", "done", "{repo:closed}") // 이슈는 볼 수 없는 저장소로 옮겨짐
	if after := slow("U1"); strings.Contains(after, "endpoint:2") || !strings.Contains(after, "endpoint:1") {
		e.Errorf("볼 수 없는 제안을 넣기 전 %s, 뒤 %s", before, after)
	}
	if got := slow("U2"); strings.Contains(got, "endpoint:1") || !strings.Contains(got, "endpoint:2") {
		e.Errorf("구성원의 답 %s", got)
	}

	// 제안한 뒤에 근거가 감춰짐. 제안은 보여도 링크는 보이지 않음
	e.exec("UPDATE obj_endpoint SET markings = '{repo:closed}' WHERE id = 'endpoint:2'")
	seen := func(person string) (links string) {
		e.Helper()
		if err := e.decider.As(e.Context(), person, func(tx pgx.Tx, _ authz.Subject) error {
			return tx.QueryRow(e.Context(), `SELECT coalesce(string_agg(l, ' ' ORDER BY l COLLATE "C"), '') FROM (
				SELECT from_id || '>' || to_id AS l FROM link_proposal_evidence UNION ALL SELECT from_id || '>' || to_id FROM link_execution_created) x`).Scan(&links)
		}); err != nil {
			e.Fatal(err)
		}
		return links
	}
	e.equal("밖의 사람이 보는 링크", seen("person:1"), "")
	for _, link := range []string{"proposal:" + hidden + ">alert:closed", "proposal:" + hidden + ">endpoint:1", "proposal:" + open + ">endpoint:2", "execution:" + strings.Repeat("0a", 16) + ">issue:I_7"} {
		if !strings.Contains(seen("person:member"), link) {
			e.Errorf("구성원에게 %s가 보이지 않음", link)
		}
	}
	for body, want := range map[string]string{
		`"type": "Proposal", "follow": [{"link": "proposal_evidence", "to": "Endpoint"}]`:                  "1 2",
		`"type": "Proposal", "follow": [{"link": "proposal_evidence", "to": "Alert"}]`:                     "closed",
		`"type": "Execution", "follow": [{"link": "execution_created", "to": "Issue"}]`:                    "I_7",
		`"type": "Endpoint", "follow": [{"link": "proposal_evidence", "reverse": true, "to": "Proposal"}]`: "",
	} {
		if got := e.page("person:1", body).ids(); got != "" {
			e.Errorf("밖의 사람의 %s: %q", body, got)
		}
		if got := e.page("person:member", body).ids(); got == "" || want != "" && got != want {
			e.Errorf("구성원의 %s: %q, 기대값 %q", body, got, want)
		}
	}
}
