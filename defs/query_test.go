package defs

import (
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func loadQueries(t *testing.T, fsys fs.FS) (map[string]Query, error) {
	t.Helper()
	schema, err := os.ReadFile("../schema/query.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewValidator(schema)
	if err != nil {
		t.Fatal(err)
	}
	return v.LoadQueries(fsys)
}

const issuesQuery = `api_version: query.v1
name: issues
description: 테스트용 질의
params:
  - {name: team, type: string, description: 팀}
  - {name: days, type: int, min: 1, max: 9, default: 3, description: 날}
type: Team
where: ['slug={team}', name!=]
follow:
  - {link: repo_owned_by, reverse: true, where: ['id=repo:{team}', 'depth>={days}']}
properties: [name]
max_objects: 10
timeout_seconds: 5
`

func TestLoadQueriesRejects(t *testing.T) {
	if _, err := loadQueries(t, fstest.MapFS{"queries/issues.yaml": {Data: []byte(issuesQuery)}}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ from, to, want string }{
		"빼는 조건의 파라미터":         {"properties: [name]", "without: [[{link: a, where: ['b={team}']}]]\nproperties: [name]", "#/without/0/0/where/0: schema/pattern"},
		"빼는 조건의 depth":        {"properties: [name]", "without: [[{link: a, depth: 2}]]\nproperties: [name]", "#/without/0/0: schema/additionalProperties"},
		"SQL을 적을 자리가 없음":      {"type: Team", "type: Team\nsql: SELECT 1", "#: schema/additionalProperties"},
		"결과 상한이 없음":           {"max_objects: 10\n", "", "#: schema/required"},
		"결과 상한이 1만을 넘음":       {"max_objects: 10", "max_objects: 10001", "#/max_objects: schema/maximum"},
		"시간 상한이 없음":           {"timeout_seconds: 5\n", "", "#: schema/required"},
		"시간 상한이 10초를 넘음":      {"timeout_seconds: 5", "timeout_seconds: 11", "#/timeout_seconds: schema/maximum"},
		"응답의 속성이 없음":          {"properties: [name]\n", "", "#: schema/required"},
		"모르는 형":               {"type: string", "type: sql", "#/params/0/type: schema/enum"},
		"범위가 없는 int":          {"min: 1, ", "", "#/params/1: schema/required"},
		"min이 max보다 큼":        {"min: 1", "min: 10", "#/params/1: param_range"},
		"범위 밖의 default":       {"default: 3", "default: 10", "#/params/1: param_range"},
		"겹친 파라미터":             {"name: days", "name: team", "#/params/1/name: duplicate_param"},
		"선언하지 않은 파라미터":        {"slug={team}", "slug={other}", "#/where/0: unknown_param"},
		"쓰지 않는 파라미터":          {"depth>={days}", "depth>=1", "#/params/1: unused_param"},
		"속성 자리의 파라미터":         {"depth>={days}", "{days}>=1", "#/follow/0/where/1: placeholder"},
		"연산자 자리의 파라미터":        {"depth>={days}", "depth{days}", "#/follow/0/where/1: placeholder"},
		"값의 가운데에 적은 파라미터":     {"id=repo:{team}", "id={team}:x", "#/follow/0/where/0: placeholder"},
		"조건 하나에 파라미터 둘":       {"id=repo:{team}", "id={team}{team}", "#/follow/0/where/0: placeholder"},
		"파일 이름과 다른 name":      {"name: issues", "name: other", "#/name: name_mismatch"},
		"bot-guard가 못 부르는 이름": {"name: issues", "name: my_issues", "#/name: schema/pattern"},
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Count(issuesQuery, c.from) != 1 {
				t.Fatalf("바꿀 글 %q가 하나가 아님", c.from)
			}
			data := strings.Replace(issuesQuery, c.from, c.to, 1)
			queries, err := loadQueries(t, fstest.MapFS{"queries/issues.yaml": {Data: []byte(data)}})
			if err == nil || queries != nil || !strings.Contains(err.Error(), "queries/issues.yaml"+c.want+": ") {
				t.Errorf("오류 %v, 기대값 %s", err, c.want)
			}
		})
	}
	if _, err := loadQueries(t, fstest.MapFS{}); err == nil || !strings.Contains(err.Error(), "no_queries") {
		t.Errorf("빈 폴더: 오류 %v", err)
	}
}

func TestQueryBind(t *testing.T) {
	queries, err := loadQueries(t, fstest.MapFS{"queries/issues.yaml": {Data: []byte(issuesQuery)}})
	if err != nil {
		t.Fatal(err)
	}
	q := queries["issues"]
	for _, c := range []struct {
		given map[string]string
		want  string
	}{
		{map[string]string{"team": "a.b_c-1"}, "slug=a.b_c-1 name!= id=repo:a.b_c-1 depth>=3"},
		{map[string]string{"team": strings.Repeat("a", 128), "days": "9"}, "slug=" + strings.Repeat("a", 128) + " name!= id=repo:" + strings.Repeat("a", 128) + " depth>=9"},
	} {
		got, err := q.Bind(c.given)
		if err != nil {
			t.Fatal(err)
		}
		if s := strings.Join(slices.Concat(got.Where, got.Follow[0].Where), " "); s != c.want {
			t.Errorf("조건 %q, 기대값 %q", s, c.want)
		}
	}
	// 정의는 여러 요청이 함께 쓰므로 그대로여야 함
	if s := strings.Join(slices.Concat(q.Where, q.Follow[0].Where), " "); s != "slug={team} name!= id=repo:{team} depth>={days}" {
		t.Errorf("정의가 바뀜: %q", s)
	}
	for name, change := range map[string]map[string]string{
		"빈 값":       {"team": ""},
		"긴 값":       {"team": strings.Repeat("a", 129)},
		"연산자":       {"team": "=a"},
		"따옴표":       {"team": "a' OR true --"},
		"뒤의 줄바꿈":    {"team": "a\n"},
		"정수가 아님":    {"days": "7d"},
		"빈 정수":      {"days": ""},
		"min보다 작음":  {"days": "0"},
		"max보다 큼":   {"days": "10"},
		"int64를 넘음": {"days": "99999999999999999999"},
		"모르는 이름":    {"where": "a"},
	} {
		given := map[string]string{"team": "a"}
		maps.Copy(given, change)
		if got, err := q.Bind(given); err == nil {
			t.Errorf("%s: 받은 조건 %q", name, got.Where)
		}
	}
	if _, err := q.Bind(nil); err == nil || err.Error() != "파라미터 team가 없음" {
		t.Errorf("빠진 파라미터: 오류 %v", err)
	}
}
