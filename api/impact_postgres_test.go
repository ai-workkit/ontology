//go:build integration

package api

import (
	"encoding/json/v2"
	"fmt"
	"strings"
)

const alertQuery = "impact?fingerprint=f1&fired_ms=1766880000000" // 2025-12-28T00:00:00Z

// impact는 영향 범위의 응답을 갈래마다 "이름: ID ID"로 줄인 것.
func (e storedEnv) impact(slack, query string) string {
	e.Helper()
	status, got := e.ask(slack, query, nil)
	var p struct {
		Objects []struct {
			Branch string `json:"branch"`
			ID     string `json:"id"`
		} `json:"objects"`
	}
	if err := json.Unmarshal([]byte(got), &p); status != 200 || err != nil {
		e.Fatalf("%s: 응답 %d %s", query, status, got)
	}
	var out []string
	last := "-"
	for _, o := range p.Objects {
		_, id, _ := strings.Cut(o.ID, ":")
		if o.Branch != last {
			out = append(out, o.Branch+":")
			last = o.Branch
		}
		out[len(out)-1] += " " + id
	}
	return strings.Join(out, ", ")
}

// services는 서비스마다 엔드포인트 하나, 저장소 하나, 담당 팀 하나.
func (e storedEnv) services(names ...string) {
	e.Helper()
	for _, name := range names {
		e.object("service", "service:"+name, "{}", fmt.Sprintf(`{"name": %q}`, name))
		e.object("endpoint", "endpoint:"+name, "{}", fmt.Sprintf(`{"service": %q}`, name))
		e.object("team", "team:"+name, "{}", fmt.Sprintf(`{"slug": %q}`, name))
		e.repo("repo:"+name, "public")
		e.link("endpoint_of", "endpoint:"+name, "service:"+name)
		e.link("service_in_repo", "service:"+name, "repo:"+name)
		e.link("repo_owned_by", "repo:"+name, "team:"+name)
	}
}

func (e storedEnv) alert(on string) {
	e.Helper()
	e.object("alert", "alert:f1/1766880000000", "{}", `{"fired_at": "2025-12-28T00:00:00Z"}`)
	if on != "" {
		e.link("alert_on", "alert:f1/1766880000000", on)
	}
}

func testImpact(e storedEnv) {
	// e → d → c → b → a로 부르고 a에서 알림이 울림. x는 a가 부르는 쪽이라 영향을 받지 않음
	e.services("a", "b", "c", "d", "e", "f", "x")
	for _, call := range []string{"b a", "c b", "d c", "e d", "f e", "a x"} {
		from, to, _ := strings.Cut(call, " ")
		e.link("calls", "endpoint:"+from, "endpoint:"+to)
	}
	e.alert("endpoint:a")
	e.object("alert", "alert:f1/1766880000001", "{}", `{"fired_at": "2025-12-28T00:00:00.001Z"}`) // 같은 지문이 다시 울린 알림
	e.link("alert_on", "alert:f1/1766880000001", "endpoint:x")
	for id, c := range map[string]struct{ service, at string }{
		"early":  {"a", "2025-12-27T17:59:59Z"},
		"first":  {"a", "2025-12-27T18:00:00Z"},
		"last":   {"a", "2025-12-28T00:00:00Z"},
		"late":   {"a", "2025-12-28T00:00:01Z"},
		"caller": {"b", "2025-12-27T23:00:00Z"},
	} {
		e.object("deploy", "deploy:"+id, "{}", fmt.Sprintf(`{"service": %q, "started_at": %q}`, c.service, c.at))
		e.link("deploy_of", "deploy:"+id, "service:"+c.service)
		e.object("commit", "commit:a@"+id, "{}", `{}`)
		e.link("deploy_includes", "deploy:"+id, "commit:a@"+id)
		e.object("pull_request", "pr:a#"+id, "{}", `{"number": 1}`)
		e.link("pr_contains", "pr:a#"+id, "commit:a@"+id)
	}
	e.object("deploy", "deploy:unknown", "{}", `{"service": "a"}`) // 시작 시각을 모름
	e.link("deploy_of", "deploy:unknown", "service:a")
	const upstream = "endpoints: a, services: a, deploys: first last, pull_requests: a#first a#last, "
	for query, want := range map[string]string{
		alertQuery:             upstream + "callers: b c d e, calling_services: b c d e, teams: a b c d e",
		alertQuery + "&hops=4": upstream + "callers: b c d e, calling_services: b c d e, teams: a b c d e",
		alertQuery + "&hops=1": upstream + "callers: b, calling_services: b, teams: a b",
		"impact?fingerprint=f1&fired_ms=1766880000001": "endpoints: x, services: x, callers: a b c d, calling_services: a b c d, teams: a b c d x",
		"impact?fingerprint=f1&fired_ms=1":             "",
	} {
		if got := e.impact("U1", query); got != want {
			e.Errorf("%s: %q, 기대값 %q", query, got, want)
		}
	}
	e.answers(alertQuery+"&hops=5", nil, 400, `{"code":"bad_request","reason":"파라미터 hops가 1 이상 4 이하의 정수가 아님"}`)

	// 서비스에 건 알림이면 그 서비스의 엔드포인트를 부르는 쪽을 모두 봄
	e.object("endpoint", "endpoint:a2", "{}", `{"service": "a"}`)
	e.link("endpoint_of", "endpoint:a2", "service:a")
	e.link("calls", "endpoint:f", "endpoint:a2")
	e.exec("UPDATE link_alert_on SET to_id = 'service:a' WHERE to_id = 'endpoint:a'")
	want := "endpoints: a a2, services: a, deploys: first last, pull_requests: a#first a#last, callers: b f, calling_services: b f, teams: a b f"
	if got := e.impact("U1", alertQuery+"&hops=1"); got != want {
		e.Errorf("서비스에 건 알림: %q, 기대값 %q", got, want)
	}
}

func testImpactCycle(e storedEnv) {
	// a → b → c → a로 돌고 c는 자기를 부름
	e.services("a", "b", "c")
	for _, call := range []string{"a b", "b c", "c a", "c c"} {
		from, to, _ := strings.Cut(call, " ")
		e.link("calls", "endpoint:"+from, "endpoint:"+to)
	}
	e.alert("endpoint:a")
	const want = "endpoints: a, services: a, callers: a b c, calling_services: a b c, teams: a b c"
	if got := e.impact("U1", alertQuery); got != want {
		e.Errorf("고리: %q, 기대값 %q", got, want)
	}
	// 60개가 모두 서로 부름. 길로 세면 60^4이라 5초 안에 끝나지 않음
	e.exec(`INSERT INTO obj_endpoint (id, source_system, source_version, observed_at, markings)
		SELECT 'endpoint:m' || n, 'test', '1', now(), '{}' FROM generate_series(1, 60) n`)
	e.exec(`INSERT INTO link_calls (from_id, to_id, source_version, observed_at)
		SELECT 'endpoint:m' || a, 'endpoint:m' || b, '1', now() FROM generate_series(1, 60) a, generate_series(1, 60) b`)
	e.link("calls", "endpoint:m1", "endpoint:a")
	got := e.impact("U1", alertQuery)
	if n := strings.Count(got, " m"); n != 60 {
		e.Errorf("서로 부르는 엔드포인트 %d개, 기대값 60개", n)
	}
}

func testImpactHidden(e storedEnv) {
	e.requester("person:member", "U2")
	e.services("a", "b", "c")
	e.alert("endpoint:a")
	e.link("calls", "endpoint:b", "endpoint:a")
	before := e.impact("U1", alertQuery)

	e.repo("repo:closed", "private", "person:member")
	const closed = "{repo:closed}"
	e.object("endpoint", "endpoint:hidden", closed, `{}`) // c는 숨은 엔드포인트를 거쳐서만 닿음
	e.link("calls", "endpoint:hidden", "endpoint:a")
	e.link("calls", "endpoint:c", "endpoint:hidden")
	e.object("service", "service:hidden", closed, `{}`)
	e.link("endpoint_of", "endpoint:hidden", "service:hidden")
	e.link("service_in_repo", "service:hidden", "repo:closed")
	e.link("repo_owned_by", "repo:closed", "team:c")
	e.object("deploy", "deploy:hidden", closed, `{"started_at": "2025-12-27T23:00:00Z"}`)
	e.link("deploy_of", "deploy:hidden", "service:a")
	e.object("commit", "commit:closed@1", closed, `{}`)
	e.link("deploy_includes", "deploy:hidden", "commit:closed@1")
	e.object("pull_request", "pr:a#1", "{}", `{}`)
	e.link("pr_contains", "pr:a#1", "commit:closed@1")
	if got := e.impact("U1", alertQuery); got != before {
		e.Errorf("숨은 객체를 넣기 전 %q, 뒤 %q", before, got)
	}
	const want = "endpoints: a, services: a, deploys: hidden, pull_requests: a#1, callers: b c hidden, calling_services: b c hidden, teams: a b c"
	if got := e.impact("U2", alertQuery); got != want {
		e.Errorf("구성원: %q, 기대값 %q", got, want)
	}

	// 알림을 볼 수 없으면 아무것도 나오지 않음
	e.exec("UPDATE obj_alert SET markings = '{security}'")
	if got := e.impact("U2", alertQuery); got != "" {
		e.Errorf("숨은 알림: %q", got)
	}
}

func testImpactLimit(e storedEnv) {
	callers := func(from, to int, markings string) {
		e.Helper()
		e.exec(`INSERT INTO obj_endpoint (id, source_system, source_version, observed_at, markings)
			SELECT 'endpoint:' || n, 'test', '1', now(), $3::text::text[] FROM generate_series($1::int, $2::int) n`, from, to, markings)
		e.exec(`INSERT INTO link_calls (from_id, to_id, source_version, observed_at)
			SELECT 'endpoint:' || n, 'endpoint:a', '1', now() FROM generate_series($1::int, $2::int) n`, from, to)
	}
	e.object("endpoint", "endpoint:a", "{}", `{}`)
	e.alert("endpoint:a")
	callers(1, 999, "{}") // 알림이 울린 엔드포인트까지 1,000개
	callers(2001, 2100, "{security}")
	if got := len(strings.Fields(e.impact("U1", alertQuery))); got != 1002 { // 갈래의 이름 둘과 객체 1,000개
		e.Errorf("낱말 %d개, 기대값 1002개", got)
	}
	callers(1000, 1000, "{}")
	e.answers(alertQuery, nil, 422, `{"code":"too_many_objects"}`)
}

var impactTests = map[string]func(storedEnv){
	"영향_범위":            testImpact,
	"영향_범위의_고리":        testImpactCycle,
	"영향_범위의_볼_수_없는_객체": testImpactHidden,
	"영향_범위의_상한":        testImpactLimit,
	"영향_범위의_수집":        testImpactCollected,
}
