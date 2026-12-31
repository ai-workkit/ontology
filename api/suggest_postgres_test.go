//go:build integration

package api

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"
)

const suggest = "owner-suggest?source_hash=abc"

// suggested는 담당 추천의 응답을 "갈래 ID 전체수(근거 근거)"로 줄인 것. branches만 봄.
func (e storedEnv) suggested(slack, query, branches string) string {
	e.Helper()
	status, got := e.ask(slack, query, nil)
	var p struct {
		Objects []struct {
			Branch   string `json:"branch"`
			ID       string `json:"id"`
			Evidence struct {
				Total int `json:"total"`
				Links []struct {
					Link       string         `json:"link"`
					ID         string         `json:"id"`
					Properties map[string]any `json:"properties"`
				} `json:"links"`
			} `json:"evidence"`
		} `json:"objects"`
	}
	if err := json.Unmarshal([]byte(got), &p); status != 200 || err != nil {
		e.Fatalf("%s: 응답 %d %s", query, status, got)
	}
	var out []string
	for _, o := range p.Objects {
		if !strings.Contains(" "+branches+" ", " "+o.Branch+" ") {
			continue
		}
		var links []string
		for _, l := range o.Evidence.Links {
			text := l.ID
			for _, name := range []string{"evidence_span", "pattern"} {
				if v := l.Properties[name]; v != nil {
					text += fmt.Sprint(v)
				}
			}
			links = append(links, text)
		}
		out = append(out, fmt.Sprintf("%s %d(%s)", o.ID, o.Evidence.Total, strings.Join(links, " ")))
	}
	return strings.Join(out, ", ")
}

func (e storedEnv) suggests(what, branches, want string) {
	e.Helper()
	if got := e.suggested("U1", suggest, branches); got != want {
		e.Errorf("%s: %q, 기대값 %q", what, got, want)
	}
}

func (e storedEnv) doc(id, hash string) {
	e.Helper()
	e.object("doc", id, "{}", fmt.Sprintf(`{"title": "기획", "source_hash": %q}`, hash))
}

func (e storedEnv) mention(doc, to, span string) {
	e.Helper()
	e.link("doc_mentions", doc, to)
	e.exec("UPDATE link_doc_mentions SET props = $3::text::jsonb WHERE from_id = $1 AND to_id = $2", doc, to, fmt.Sprintf(`{"evidence_span": [%q]}`, span))
}

// merged는 author가 쓴 PR. days는 병합한 지 지난 날의 수이고 음수면 병합하지 않음.
func (e storedEnv) merged(repo string, number int, author string, days int) {
	e.Helper()
	id := fmt.Sprintf("pr:%s#%d", repo, number)
	e.object("pull_request", id, "{}", fmt.Sprintf(`{"number": %d}`, number))
	if days >= 0 {
		e.exec("UPDATE obj_pull_request SET merged_at = $2 WHERE id = $1", id, time.Now().AddDate(0, 0, -days))
	}
	e.link("pr_in", id, "repo:"+repo)
	e.link("authored", author, id)
}

func testSuggest(e storedEnv) {
	e.services("a", "b", "c", "d", "x")
	e.doc("doc:1", "abc")
	e.doc("doc:other", "abd")
	e.mention("doc:1", "service:a", "L3")
	e.mention("doc:1", "endpoint:b", "L4")
	e.mention("doc:1", "repo:c", "L5")
	e.mention("doc:1", "repo:a", "L6")
	e.mention("doc:other", "service:x", "L1")
	e.exec("UPDATE link_repo_owned_by SET to_id = 'team:a' WHERE from_id = 'repo:b'")
	e.link("doc_owned_by", "doc:1", "team:d")
	e.suggests("엔드포인트", "endpoints", "endpoint:b 1(doc:1[L4])")
	e.suggests("서비스", "services", "service:a 1(doc:1[L3]), service:b 1(endpoint:b)")
	e.suggests("저장소", "repos", "repo:a 2(doc:1[L6] service:a), repo:c 1(doc:1[L5]), repo:b 1(service:b)")
	// 저장소를 둘 소유한 팀, 하나 소유한 팀, 문서의 담당 팀 순서
	e.suggests("팀", "teams", "team:a 2(repo:a repo:b), team:c 1(repo:c), team:d 1(doc:1)")

	// 후보는 셋까지
	e.object("repo", "repo:e", "{}", `{"visibility": "public"}`)
	e.exec("INSERT INTO repo_access VALUES ('repo:e', 'public', '{}', now())")
	e.mention("doc:1", "repo:e", "L7")
	e.link("repo_owned_by", "repo:e", "team:x")
	e.suggests("네 번째 팀", "teams", "team:a 2(repo:a repo:b), team:c 1(repo:c), team:x 1(repo:e)")

	e.object("unit", "unit:u", "{}", `{"name": "플랫폼"}`)
	e.link("member_of", "team:a", "unit:u")
	e.link("member_of", "team:c", "unit:u")
	e.link("member_of", "team:d", "unit:u") // 후보가 아닌 팀
	e.suggests("조직", "units", "unit:u 2(team:a team:c)")

	e.link("path_owned_by", "repo:a", "team:x")
	e.exec(`UPDATE link_path_owned_by SET props = '{"pattern": ["/docs/", "/web/"]}'`)
	e.suggests("경로의 소유 팀", "path_teams", "team:x 1(repo:a[/docs/ /web/])")

	for query, want := range map[string]string{"owner-suggest?source_hash=abd": "team:x 1(repo:x)", "owner-suggest?source_hash=nothing": ""} {
		if got := e.suggested("U1", query, "teams"); got != want {
			e.Errorf("%s: %q, 기대값 %q", query, got, want)
		}
	}
}

func testSuggestPeople(e storedEnv) {
	e.services("a", "b")
	e.doc("doc:1", "abc")
	e.mention("doc:1", "repo:a", "L1")
	for _, id := range []string{"many", "two", "one", "zero", "left", "old", "open", "elsewhere"} {
		e.person("person:" + id)
	}
	e.exec("UPDATE obj_person SET active = false WHERE id = 'person:left'")
	for i := range 7 {
		e.merged("a", 10+i, "person:many", 80-10*i) // 번호가 클수록 최근
		e.merged("a", 20+i, "person:left", 1)
		e.merged("a", 30+i, "person:old", 92)
		e.merged("a", 40+i, "person:open", -1)
		e.merged("b", 50+i, "person:elsewhere", 1)
	}
	e.merged("a", 1, "person:two", 5)
	e.merged("a", 2, "person:two", 4)
	e.merged("a", 3, "person:one", 3)
	e.merged("a", 4, "person:zero", 2)
	e.suggests("사람", "people", "person:many 7(pr:a#16 pr:a#15 pr:a#14 pr:a#13 pr:a#12), person:two 2(pr:a#2 pr:a#1), person:one 1(pr:a#3)")
}

// 부르는 사람에게 보이지 않는 저장소는 후보와 근거의 수에 들지 않음.
func testSuggestHidden(e storedEnv) {
	e.requester("person:2", "U2")
	e.services("a", "b")
	e.doc("doc:1", "abc")
	e.repo("repo:secret", "private", "person:2")
	e.mention("doc:1", "repo:a", "L1")
	e.mention("doc:1", "repo:secret", "L2")
	e.link("repo_owned_by", "repo:secret", "team:a")
	e.person("person:dev")
	e.merged("secret", 1, "person:dev", 1)
	e.exec("UPDATE obj_pull_request SET markings = '{repo:secret}'")
	const all = "repos teams people"
	e.suggests("볼 수 없는 사람", all, "repo:a 1(doc:1[L1]), team:a 1(repo:a)")
	if got, want := e.suggested("U2", suggest, all), "repo:a 1(doc:1[L1]), repo:secret 1(doc:1[L2]), team:a 2(repo:a repo:secret), person:dev 1(pr:secret#1)"; got != want {
		e.Errorf("볼 수 있는 사람: %q, 기대값 %q", got, want)
	}
	e.exec("UPDATE obj_doc SET markings = '{team:b}'")
	e.suggests("볼 수 없는 문서", all, "")
}

// 응답 한 줄의 모양. 부르는 봇이 기대는 계약임.
func testSuggestShape(e storedEnv) {
	e.services("a")
	e.doc("doc:1", "abc")
	e.link("doc_owned_by", "doc:1", "team:a")
	e.answers(suggest, nil, 200, `{"objects":[{"branch":"teams","type":"Team","id":"team:a","observed_at":"2026-12-20T00:00:00Z","stale":true,"properties":{"name":null,"slug":"a","channel_id":null},`+
		`"evidence":{"total":1,"links":[{"link":"doc_owned_by","id":"doc:1","properties":{}}]}}],"next":""}`)
}

var suggestTests = map[string]func(storedEnv){
	"담당_추천":            testSuggest,
	"담당_추천의_사람":        testSuggestPeople,
	"담당_추천의_볼_수_없는_객체": testSuggestHidden,
	"담당_추천의_모양":        testSuggestShape,
}
