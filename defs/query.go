// query.v1 저장된 질의의 정의를 읽고 검사함. 계약은 docs/design/stored-queries.md에 있음.

package defs

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Query는 저장된 질의 하나. Where, Follow, Branches의 {이름}은 Bind가 파라미터의 값으로 바꿈.
type Query struct {
	Name           string        `yaml:"name"`
	Description    string        `yaml:"description"`
	Params         []QueryParam  `yaml:"params"`
	Type           string        `yaml:"type"`
	Where          []string      `yaml:"where"`
	Follow         []QueryStep   `yaml:"follow"`
	Without        [][]QueryStep `yaml:"without"`  // 스키마가 파라미터를 받지 않음
	Branches       []QueryBranch `yaml:"branches"` // 있으면 Follow, Order, Properties가 없음
	Order          string        `yaml:"order"`
	Properties     []string      `yaml:"properties"` // 응답에 넣을 속성
	MaxObjects     int           `yaml:"max_objects"`
	TimeoutSeconds int           `yaml:"timeout_seconds"`
}

// QueryParam의 Min, Max, Default는 int에만 있음. Default가 없으면 필수.
type QueryParam struct {
	Name        string `yaml:"name"`
	Type        string `yaml:"type"` // string, int
	Description string `yaml:"description"`
	Min         int64  `yaml:"min"`
	Max         int64  `yaml:"max"`
	Default     *int64 `yaml:"default"`
}

type QueryStep struct {
	Link    string        `yaml:"link"`
	Reverse bool          `yaml:"reverse"`
	To      string        `yaml:"to"`
	Depth   int           `yaml:"depth"`
	Where   []string      `yaml:"where"`
	Without [][]QueryStep `yaml:"without"` // Query.Without의 단계에만 있음
}

// QueryBranch는 시작 객체에서 퍼진 갈래 하나. Via로 닿은 객체의 합집합임.
type QueryBranch struct {
	Name       string     `yaml:"name"`
	Via        []QueryVia `yaml:"via"`
	Properties []string   `yaml:"properties"` // 비면 지나가기만 하고 응답에 넣지 않음
	Rank       *QueryRank `yaml:"rank"`
}

// QueryRank는 갈래의 객체를 닿은 링크가 많은 순서로 늘어놓고 그 링크를 근거로 붙임.
type QueryRank struct {
	Top      int    `yaml:"top"`      // 앞의 몇 개만 남김. 0이면 모두
	Evidence int    `yaml:"evidence"` // 객체마다 응답에 넣을 링크의 수
	Latest   string `yaml:"latest"`   // 떠난 객체의 이 시각이 늦은 링크부터 넣음. 비면 via의 순서
}

type QueryVia struct {
	QueryStep   `yaml:",inline"`
	From        string       `yaml:"from"`        // 앞에 적은 갈래. 비면 시작 객체
	DepthParam  string       `yaml:"depth_param"` // Bind가 이 파라미터의 값을 Depth에 넣음
	BeforeStart *QueryWindow `yaml:"before_start"`
}

// QueryWindow는 닿은 객체의 Property가 시작 객체의 Start와 그 Hours 전 사이인지 봄.
type QueryWindow struct {
	Property string `yaml:"property"`
	Start    string `yaml:"start"`
	Hours    int    `yaml:"hours"`
}

const queriesDir = "queries"

var (
	// placeholder는 조건의 값 끝에 하나나, 값에 들 수 없는 /나 #로 이은 둘을 둠. 연산자 앞에 두면 속성을 요청이 고르게 됨.
	placeholder     = regexp.MustCompile(`^[^!=<>{}]+(?:>=|<=|!=|=|>|<)[^{}]*\{([a-z][a-z0-9_]{0,31})\}(?:[/#]\{([a-z][a-z0-9_]{0,31})\})?$`)
	placeholderName = regexp.MustCompile(`\{[^{}]*\}`)
	// 글자 값은 bot-guard 프록시가 보내는 글자와 같음. 연산자의 글자가 없어 조건의 뜻을 바꾸지 못함.
	stringValue = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// LoadQueries는 queries/의 정의를 이름별로 읽음. 유형, 링크, 속성이 있는지는 api.NewStored가 봄.
func (v *Validator) LoadQueries(fsys fs.FS) (map[string]Query, error) {
	l := &loader{v: v, fsys: fsys}
	queries := map[string]Query{}
	if err := l.dir(queriesDir, "", func(file string, data []byte) error {
		var q Query
		if err := yaml.Unmarshal(data, &q); err != nil {
			return err
		}
		if l.nameMatches(file, q.Name) {
			l.queryParams(file, q)
			queries[q.Name] = q
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(queries) == 0 && len(l.problems) == 0 {
		l.add(queriesDir, "", "no_queries", "저장된 질의의 정의가 없음")
	}
	if len(l.problems) > 0 {
		return nil, sorted(l.problems)
	}
	return queries, nil
}

func (l *loader) queryParams(file string, q Query) {
	unused := map[string]int{}
	for i, p := range q.Params {
		at := fmt.Sprintf("/params/%d", i)
		if _, twice := unused[p.Name]; twice {
			l.add(file, at+"/name", "duplicate_param", "앞에 나온 파라미터임: "+p.Name)
		}
		unused[p.Name] = i
		if p.Min > p.Max || p.Default != nil && (*p.Default < p.Min || *p.Default > p.Max) {
			l.add(file, at, "param_range", "min <= default <= max가 아님")
		}
	}
	declared := func(name string) bool {
		return slices.ContainsFunc(q.Params, func(p QueryParam) bool { return p.Name == name })
	}
	check := func(at string, conditions []string) {
		for i, c := range conditions {
			if !strings.ContainsAny(c, "{}") {
				continue
			}
			m := placeholder.FindStringSubmatch(c)
			if m == nil {
				l.add(file, fmt.Sprintf("%s/%d", at, i), "placeholder", "{이름}은 조건의 값 끝에 하나나, /나 #로 이은 둘을 둠")
				continue
			}
			for _, name := range m[1:] {
				if name != "" && !declared(name) {
					l.add(file, fmt.Sprintf("%s/%d", at, i), "unknown_param", "params에 없는 이름임: "+name)
				}
				delete(unused, name)
			}
		}
	}
	check("/where", q.Where)
	for i, step := range q.Follow {
		check(fmt.Sprintf("/follow/%d/where", i), step.Where)
	}
	for i, branch := range q.Branches {
		for j, via := range branch.Via {
			at := fmt.Sprintf("/branches/%d/via/%d", i, j)
			check(at+"/where", via.Where)
			if via.DepthParam == "" {
				continue
			}
			if !slices.ContainsFunc(q.Params, func(p QueryParam) bool { return p.Name == via.DepthParam && p.Type == "int" && p.Min >= 1 }) {
				l.add(file, at+"/depth_param", "depth_param", "params에 min이 1 이상인 int로 있어야 함: "+via.DepthParam)
			}
			delete(unused, via.DepthParam)
		}
	}
	for _, name := range sortedKeys(unused) {
		l.add(file, fmt.Sprintf("/params/%d", unused[name]), "unused_param", "어느 조건도 쓰지 않는 파라미터임: "+name)
	}
}

// Bind는 given을 검사하고 조건의 {이름}을 그 값으로 바꾼 정의를 돌려줌. 값은 뒤에 SQL의 매개변수로 넘어감.
// 오류의 글에는 정의에 있는 이름만 넣음.
func (q Query) Bind(given map[string]string) (Query, error) {
	values := map[string]string{}
	for _, p := range q.Params {
		value, ok := given[p.Name]
		if !ok && p.Default == nil {
			return Query{}, fmt.Errorf("파라미터 %s가 없음", p.Name)
		}
		if !ok {
			value = strconv.FormatInt(*p.Default, 10)
		}
		if err := p.check(value); err != nil {
			return Query{}, err
		}
		values[p.Name] = value
	}
	for name := range given {
		if _, known := values[name]; !known {
			return Query{}, fmt.Errorf("%s에 없는 파라미터가 있음", q.Name)
		}
	}
	fill := func(conditions []string) []string {
		out := slices.Clone(conditions)
		for i, c := range out {
			out[i] = placeholderName.ReplaceAllStringFunc(c, func(name string) string { return values[name[1:len(name)-1]] })
		}
		return out
	}
	q.Where = fill(q.Where)
	q.Follow = slices.Clone(q.Follow)
	for i := range q.Follow {
		q.Follow[i].Where = fill(q.Follow[i].Where)
	}
	q.Branches = slices.Clone(q.Branches)
	for i := range q.Branches {
		via := slices.Clone(q.Branches[i].Via)
		for j := range via {
			via[j].Where = fill(via[j].Where)
			if name := via[j].DepthParam; name != "" {
				depth, err := strconv.Atoi(values[name])
				if err != nil {
					return Query{}, err
				}
				via[j].Depth = depth
			}
		}
		q.Branches[i].Via = via
	}
	return q, nil
}

func (p QueryParam) check(value string) error {
	if p.Type == "int" {
		if n, err := strconv.ParseInt(value, 10, 64); err != nil || n < p.Min || n > p.Max {
			return fmt.Errorf("파라미터 %s가 %d 이상 %d 이하의 정수가 아님", p.Name, p.Min, p.Max)
		}
		return nil
	}
	if !stringValue.MatchString(value) {
		return fmt.Errorf("파라미터 %s가 1~128바이트의 영문자, 숫자, ., _, -가 아님", p.Name)
	}
	return nil
}

// Sample은 검사를 통과하는 값의 예. 정의가 문장이 되는지 볼 때 씀. 정수는 가장 큰 값이라 단계 상한을 넘는 정의가 드러남.
func (q Query) Sample() map[string]string {
	values := map[string]string{}
	for _, p := range q.Params {
		values[p.Name] = "a"
		if p.Type == "int" {
			values[p.Name] = strconv.FormatInt(p.Max, 10)
		}
	}
	return values
}
