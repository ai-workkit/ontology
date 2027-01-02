//go:build integration

package api

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func recordKeys(t *testing.T) map[string][]reqauth.Key {
	t.Helper()
	return map[string][]reqauth.Key{"approval": {testKey(t, "01")}, "bot-runtime": {testKey(t, "04")}, "guard": {testKey(t, "02")}, "publisher": {testKey(t, "03")}}
}

// save는 기록 하나를 보낸 응답.
func (e proposalEnv) save(id, path, caller string, value map[string]any) string {
	e.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		e.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/proposals/"+id+"/"+path, bytes.NewReader(body))
	reqauth.Sign(r, body, caller, recordKeys(e.T)[caller][0], time.Now())
	w := httptest.NewRecorder()
	e.record.ServeHTTP(w, r)
	return fmt.Sprintf("%d %s", w.Code, w.Body)
}

func (e proposalEnv) decide(id, want string, decision map[string]any) {
	e.Helper()
	if got := e.save(id, "decisions", "approval", decision); got != want {
		e.Errorf("%v: %s, 기대값 %s", decision, got, want)
	}
}

const finished = 1_800_000_000

func approve(who string) map[string]any {
	return map[string]any{"kind": "approval", "actor": who, "role": "security-approver", "at": finished - 20}
}

// ran은 성공한 실행. change는 바꿀 값.
func ran(change map[string]any) map[string]any {
	e := map[string]any{"nonce": strings.Repeat("0a", 16), "key_id": "approval-2026", "executor_version": "0.1.0", "started_at": finished - 3, "finished_at": finished,
		"result": "succeeded", "reason": "readback_ok", "external_ref": "block:1"}
	maps.Copy(e, change)
	return e
}

func (e proposalEnv) execute(id, caller, want string, execution map[string]any) {
	e.Helper()
	if got := e.save(id, "executions", caller, execution); got != want {
		e.Errorf("%v: %s, 기대값 %s", execution, got, want)
	}
}

func (e proposalEnv) equal(what, got, want string) {
	e.Helper()
	if got != want {
		e.Errorf("%s: %q, 기대값 %q", what, got, want)
	}
}

func testRecordDecisions(e proposalEnv) {
	id := e.propose(block("203.0.113.0/24", nil), nil).ProposalID
	e.decide(id, `200 {"status":"pending"}`, approve("person:2"))
	e.decide(id, `200 {"status":"pending"}`, approve("person:2"))
	e.decide(id, `200 {"status":"pending"}`, approve("person:3"))
	signed := map[string]any{"kind": "signed", "at": finished - 10}
	e.decide(id, `200 {"status":"approved"}`, signed)
	e.decide(id, `200 {"status":"approved"}`, signed)
	e.decide(id, `200 {"status":"approved"}`, approve("person:4")) // 늦게 온 승인
	e.equal("승인", e.one("SELECT string_agg(concat_ws(' ', approver, decision, role_at_decision, extract(epoch FROM decided_at)::bigint, markings), ', ' ORDER BY approver) FROM obj_approval WHERE proposal = $1", "proposal:"+id),
		"person:2 approve security-approver 1799999980 {}, person:3 approve security-approver 1799999980 {}, person:4 approve security-approver 1799999980 {}")
	e.count("link_approval_of WHERE to_id = $1", "3", "proposal:"+id)
	e.equal("사건", e.one("SELECT string_agg(concat_ws(' ', status, actor, refusal), ', ') FROM proposal_event"), "approved svc:approval")
	e.decide("p-nothing", `404 {"code":"unknown_proposal"}`, signed)

	refused := e.propose(block("10.0.0.0/24", nil), nil).ProposalID
	e.decide(refused, `409 {"code":"proposal_closed"}`, approve("person:2"))
	e.decide(refused, `409 {"code":"proposal_closed"}`, signed)
	e.count("obj_approval WHERE proposal = $1", "0", "proposal:"+refused)
}

func testRecordRejection(e proposalEnv) {
	id := e.propose(block("203.0.113.0/24", nil), nil).ProposalID
	e.decide(id, `200 {"status":"pending"}`, approve("person:2"))
	e.decide(id, `200 {"status":"rejected"}`, map[string]any{"kind": "rejected", "actor": "person:2", "role": "security-approver", "at": finished}) // 승인한 사람이 마음을 바꿈
	e.equal("결정", e.one("SELECT string_agg(decision, ' ' ORDER BY decision) FROM obj_approval"), "approve reject")
	e.equal("사건", e.one("SELECT concat_ws(' ', status, actor) FROM proposal_event"), "rejected person:2")
	e.execute(id, "guard", `409 {"code":"proposal_closed"}`, ran(nil))
	e.count("obj_execution", "0")
	e.count("obj_ip_block", "0")

	other := e.propose(block("203.0.112.0/24", nil), nil).ProposalID
	e.decide(other, `200 {"status":"failed"}`, map[string]any{"kind": "failed", "refusal": "sign_failed", "at": finished})
	e.equal("실패", e.one("SELECT concat_ws(' ', status, refusal, actor) FROM proposal_event WHERE proposal = $1", "proposal:"+other), "failed sign_failed svc:approval")
}

func reject(who, refusal string) map[string]any {
	d := map[string]any{"kind": "rejected", "actor": who, "role": "security-approver", "at": finished}
	if refusal != "" {
		d["refusal"] = refusal
	}
	return d
}

func testRecordRefusal(e proposalEnv) {
	const rejected = `200 {"status":"rejected"}`
	event := func(id string) string {
		e.Helper()
		return e.one("SELECT string_agg(concat_ws(' ', status, coalesce(refusal, '-'), actor), ', ') FROM proposal_event WHERE proposal = $1", "proposal:"+id)
	}
	for i, code := range []string{"wrong_target", "weak_evidence", "already_done", "not_needed", "bad_timing", "other"} {
		id := e.propose(block(fmt.Sprintf("203.0.113.%d/32", i), nil), nil).ProposalID
		e.decide(id, rejected, reject("person:2", code))
		e.equal(code, event(id), "rejected "+code+" person:2")
	}

	id := e.propose(block("203.0.113.100/32", nil), nil).ProposalID
	if got := e.save(id, "decisions", "approval", reject("person:2", "typo")); !strings.HasPrefix(got, `400 {"code":"bad_request","reason":"`) {
		e.Errorf("모르는 이유: %s", got)
	}
	e.count("obj_approval WHERE proposal = $1", "0", "proposal:"+id)
	// 다시 온 결정도, 이유만 다른 결정도 처음 기록을 바꾸지 않음
	e.decide(id, rejected, reject("person:2", "bad_timing"))
	e.decide(id, rejected, reject("person:2", "bad_timing"))
	e.decide(id, rejected, reject("person:2", "other"))
	e.decide(id, rejected, reject("person:2", ""))
	e.decide(id, rejected, reject("person:3", "not_needed"))
	e.equal("처음 이유", event(id), "rejected bad_timing person:2")
	e.equal("거절한 사람", e.one("SELECT string_agg(approver, ' ' ORDER BY approver) FROM obj_approval WHERE proposal = $1", "proposal:"+id), "person:2 person:3")

	// 이유 없이 기록한 거절에 이유를 나중에 채우지 않음
	old := e.propose(block("203.0.113.101/32", nil), nil).ProposalID
	e.decide(old, rejected, reject("person:2", ""))
	e.decide(old, rejected, reject("person:2", "other"))
	e.equal("이유 없는 거절", event(old), "rejected - person:2")
}

// 거절 이유를 세는 질의는 문서에 있는 것을 그대로 실행함.
func testCountRefusals(e proposalEnv) {
	text, err := os.ReadFile("../docs/design/proposals.md")
	if err != nil {
		e.Fatal(err)
	}
	_, section, _ := strings.Cut(string(text), "\n## 거절 이유 세기\n")
	_, query, _ := strings.Cut(section, "```sql\n")
	query, _, found := strings.Cut(query, "```")
	if !found {
		e.Fatal("문서에 거절 이유를 세는 질의가 없음")
	}
	n := 0
	ended := func(action, by, status, refusal, at string) {
		n++
		id := fmt.Sprintf("count-%d", n)
		e.exec(`INSERT INTO obj_proposal (id, source_system, source_version, observed_at, markings, action_type, action_type_version, params, reason, requested_by)
			VALUES ('proposal:' || $1, 'action', '1', now(), '{}', $2, '1', '{}', '이유', $3)`, id, action, by)
		e.exec("INSERT INTO proposal_event (id, proposal, status, refusal, actor, occurred_at) VALUES ('proposal_event:' || $1, 'proposal:' || $1, $2, nullif($3, ''), 'person:2', $4)", id, status, refusal, at)
	}
	ended("block_ip", "bot:a", "rejected", "wrong_target", "2026-12-21T00:00:00Z") // 월요일
	ended("block_ip", "bot:a", "rejected", "wrong_target", "2026-12-27T23:59:59Z")
	ended("block_ip", "bot:a", "rejected", "wrong_target", "2026-12-28T00:00:00Z")
	ended("block_ip", "bot:a", "rejected", "other", "2026-12-28T00:00:00Z")
	ended("block_ip", "bot:b", "rejected", "", "2026-12-28T00:00:00Z")
	ended("mute_alert", "bot:b", "rejected", "other", "2026-12-28T00:00:00Z")
	ended("block_ip", "bot:a", "failed", "sign_failed", "2026-12-28T00:00:00Z")
	ended("block_ip", "bot:a", "refused", "limit:per_day", "2026-12-28T00:00:00Z")
	ended("block_ip", "person:9", "rejected", "other", "2026-12-28T00:00:00Z") // 사람별로는 세지 않음
	// 끝난 뒤에 온 거절은 제안을 끝낸 것이 아님
	e.exec("INSERT INTO proposal_event (id, proposal, status, refusal, actor, occurred_at) VALUES ('proposal_event:late', 'proposal:count-7', 'rejected', 'other', 'person:2', '2026-12-28T00:00:00Z')")

	conn, err := e.admin.Acquire(e.Context())
	if err != nil {
		e.Fatal(err)
	}
	defer conn.Release()
	for _, zone := range []string{"UTC", "America/Los_Angeles"} {
		if _, err := conn.Exec(e.Context(), "SELECT set_config('TimeZone', $1, false)", zone); err != nil {
			e.Fatal(err)
		}
		rows, err := conn.Query(e.Context(), query)
		if err != nil {
			e.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			values, err := row.Values()
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%s %v", values[0].(time.Time).Format(time.DateOnly), values[1:]), nil
		})
		if err != nil {
			e.Fatal(err)
		}
		e.equal(zone, strings.Join(lines, "\n"), strings.Join([]string{
			"2026-12-28 [block_ip a other 1]", "2026-12-28 [block_ip a wrong_target 1]", "2026-12-28 [block_ip b - 1]", "2026-12-28 [mute_alert b other 1]",
			"2026-12-21 [block_ip a wrong_target 2]"}, "\n"))
	}
	if _, err := conn.Exec(e.Context(), "RESET TimeZone"); err != nil {
		e.Fatal(err)
	}
}

func testRecordExecution(e proposalEnv) {
	e.exec("UPDATE obj_alert SET markings = '{team:sec}' WHERE id = 'alert:1'")
	e.object("team", "team:sec", "{}", `{}`)
	e.link("member_of", "person:1", "team:sec")
	id := e.propose(block("203.0.113.0/24", nil), nil).ProposalID
	// 서명했다는 사건보다 실행 결과가 먼저 올 수 있음
	var wait sync.WaitGroup
	for range 4 {
		wait.Go(func() { e.execute(id, "guard", `200 {"status":"executed"}`, ran(nil)) })
	}
	wait.Wait()
	e.decide(id, `200 {"status":"executed"}`, map[string]any{"kind": "signed", "at": finished - 10})
	e.equal("실행", e.one("SELECT concat_ws(' ', id, envelope_nonce, key_id, executor_version, extract(epoch FROM started_at)::bigint, result, readback_ok, external_ref, markings) FROM obj_execution"),
		"execution:"+strings.Repeat("0a", 16)+" "+strings.Repeat("0a", 16)+" approval-2026 0.1.0 1799999997 succeeded t block:1 {team:sec}")
	e.count("link_execution_of WHERE to_id = $1", "1", "proposal:"+id)
	e.equal("차단", e.one(`SELECT concat_ws(' ', id, cidr, gateway, reason, extract(epoch FROM applied_at)::bigint, extract(epoch FROM expires_at)::bigint, readback_ok, markings, source_system,
		extract(epoch FROM source_version::timestamptz)::bigint) FROM obj_ip_block`),
		"ip_block:"+id+" 203.0.113.0/24 edge 로그인 실패 203.0.113.0/24 1800000000 1800003600 t {security} action 1800000000")
	e.equal("근거", e.one("SELECT concat_ws(' ', from_id, to_id) FROM link_block_for"), "ip_block:"+id+" alert:1")
	e.execute(id, "guard", `409 {"code":"execution_conflict"}`, ran(map[string]any{"external_ref": "block:2"}))
	e.execute(id, "guard", `409 {"code":"proposal_closed"}`, ran(map[string]any{"nonce": strings.Repeat("0b", 16)}))
	e.count("obj_ip_block", "1")
}

// unread는 액션마다의 ontology_execution_readback_failed_total 가운데 0이 아닌 것. 0도 모든 액션에 있어야 함.
func (e proposalEnv) unread(what, want string) {
	e.Helper()
	var data metricdata.ResourceMetrics
	if err := e.meters.Collect(e.Context(), &data); err != nil {
		e.Fatal(err)
	}
	var got []string
	points := data.ScopeMetrics[0].Metrics[0].Data.(metricdata.Sum[int64]).DataPoints
	for _, p := range points {
		if action, _ := p.Attributes.Value("action"); p.Value > 0 {
			got = append(got, fmt.Sprint(action.AsString(), " ", p.Value))
		}
	}
	e.equal(what, strings.Join(got, ", "), want)
	if len(points) != len(e.versions) {
		e.Errorf("%s: 시계열이 액션 %d개 가운데 %d개에만 있음", what, len(e.versions), len(points))
	}
}

func testRecordFailure(e proposalEnv) {
	id := e.propose(block("203.0.113.0/24", nil), nil).ProposalID
	failed := ran(map[string]any{"result": "failed", "reason": "readback_absent", "external_ref": ""})
	e.execute(id, "guard", `200 {"status":"failed"}`, failed)
	e.execute(id, "guard", `200 {"status":"failed"}`, failed)
	e.equal("사건", e.one("SELECT concat_ws(' ', status, refusal, actor) FROM proposal_event"), "failed readback_absent svc:guard")
	e.unread("다시 보낸 실패", "block_ip 1")

	// 실행하기 전에 멈춘 실패는 되읽기의 실패가 아님
	other := e.propose(block("203.0.112.0/24", nil), nil).ProposalID
	e.execute(other, "guard", `200 {"status":"failed"}`, ran(map[string]any{"nonce": strings.Repeat("0b", 16), "result": "failed", "reason": "no_handler", "external_ref": ""}))
	e.unread("실행하지 못한 실패", "block_ip 1")
	e.equal("실행", e.one("SELECT string_agg(concat_ws(' ', result, readback_ok), ', ') FROM obj_execution"), "failed f, failed f")
	e.count("obj_ip_block", "0")
}

// seed는 사람만 제안하는 액션의 승인된 제안. 사람의 제안을 받는 길이 아직 없어 기록을 직접 넣음.
func (e proposalEnv) seed(id, action, params string) {
	e.Helper()
	version := e.versions[action]
	if version == "" {
		e.Fatalf("없는 액션 %s", action)
	}
	e.exec(`INSERT INTO obj_proposal (id, source_system, source_version, observed_at, markings, action_type, action_type_version, params, reason, requested_by)
		VALUES ('proposal:' || $1, 'action', '1', now(), '{}', $2, $3, $4::text::jsonb, '이유', 'person:1')`, id, action, version, params)
}

func testRecordUpdate(e proposalEnv) {
	e.object("ip_block", "ip_block:1", "{security}", `{"cidr": "203.0.113.0/24"}`)
	e.object("ip_block", "ip_block:2", "{security}", `{"cidr": "203.0.112.0/24"}`)
	e.seed("p-u", "unblock_ip", `{"ip_block": "ip_block:1", "cause": "false_positive"}`)
	e.execute("p-u", "guard", `200 {"status":"executed"}`, ran(nil))
	e.equal("푼 차단", e.one("SELECT string_agg(concat_ws(' ', id, extract(epoch FROM removed_at)::bigint, cidr), ', ' ORDER BY id) FROM obj_ip_block"),
		"ip_block:1 1800000000 203.0.113.0/24, ip_block:2 203.0.112.0/24")
}

func testRecordMute(e proposalEnv) {
	e.repo("repo:1", "public")
	e.object("service", "service:web", "{}", `{}`)
	e.object("team", "team:web", "{}", `{}`)
	e.link("alert_on", "alert:1", "service:web")
	e.link("service_in_repo", "service:web", "repo:1")
	e.link("repo_owned_by", "repo:1", "team:web")
	a := e.propose(map[string]any{"action": "mute_alert", "reason": "시끄러움",
		"params": map[string]any{"alert": "alert:1", "matchers": []string{"alertname=LoginFailures", "service=web"}, "duration": 3600, "reason": "배포 중"}},
		map[string]any{"actions": []string{"mute_alert"}})
	if a.status != 200 {
		e.Fatalf("음소거 제안 %+v", a)
	}
	e.execute(a.ProposalID, "guard", `200 {"status":"executed"}`, ran(nil))
	e.equal("음소거", e.one("SELECT concat_ws(' ', id, scope, extract(epoch FROM until)::bigint, reason, markings) FROM obj_mute"),
		"mute:"+a.ProposalID+" {alertname=LoginFailures,service=web} 1800003600 배포 중 {}")
	e.equal("mute_of", e.one("SELECT concat_ws(' ', from_id, to_id) FROM link_mute_of"), "mute:"+a.ProposalID+" alert:1")
}

func testRecordRefused(e proposalEnv) {
	id := e.propose(block("203.0.113.0/24", nil), nil).ProposalID
	e.execute(id, "publisher", `403 {"code":"wrong_caller"}`, ran(nil))
	e.execute("p-nothing", "guard", `404 {"code":"unknown_proposal"}`, ran(nil))
	refused := e.propose(block("10.0.0.0/24", nil), nil).ProposalID
	e.execute(refused, "guard", `409 {"code":"proposal_closed"}`, ran(nil))
	e.count("obj_execution", "0")
	other := e.propose(block("203.0.112.0/24", nil), nil).ProposalID
	e.execute(id, "guard", `200 {"status":"executed"}`, ran(nil))
	e.execute(other, "guard", `409 {"code":"execution_conflict"}`, ran(nil)) // 다른 제안에 쓴 nonce
	e.count("obj_ip_block", "1")
	// 사람이 확정한 성공은 되읽어 확인한 것이 아님
	e.execute(other, "guard", `200 {"status":"executed"}`, ran(map[string]any{"nonce": strings.Repeat("0b", 16), "reason": "human"}))
	e.equal("확정", e.one("SELECT concat_ws(' ', result, readback_ok) FROM obj_execution WHERE proposal = $1", "proposal:"+other), "succeeded f")
}

// 편집하지 못하면 실행도 기록하지 않아 다시 보낼 수 있음.
func testRecordEditFails(e proposalEnv) {
	e.seed("p-u", "unblock_ip", `{"ip_block": "ip_block:1", "cause": "false_positive"}`)
	e.execute("p-u", "guard", `503 {"code":"record_unavailable"}`, ran(nil))
	e.count("obj_execution", "0")
	e.count("proposal_event", "0")
	e.object("ip_block", "ip_block:1", "{security}", `{"cidr": "203.0.113.0/24"}`)
	e.execute("p-u", "guard", `200 {"status":"executed"}`, ran(nil))
}

func testRecordActionChanged(e proposalEnv) {
	e.versions = map[string]string{"block_ip": "0123456789abcdef"}
	params := `{"cidr": "203.0.113.0/24", "ttl": 60, "gateway": "edge", "evidence": "alert:1"}`
	e.seed("p-old", "block_ip", params)
	e.execute("p-old", "guard", `409 {"code":"action_changed"}`, ran(nil))
	e.count("obj_execution", "0")
	e.execute("p-old", "guard", `200 {"status":"failed"}`, ran(map[string]any{"result": "failed", "reason": "readback_absent"})) // 편집이 없어 기록할 수 있음
}
