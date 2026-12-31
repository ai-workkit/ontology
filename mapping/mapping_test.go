package mapping

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"ontology/defs"
)

func definitions(t *testing.T) defs.Set {
	t.Helper()
	set, err := Definitions("..")
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func file(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func records(t *testing.T, body string) []jsontext.Value {
	t.Helper()
	var list []json.RawMessage
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	out := make([]jsontext.Value, len(list))
	for i, r := range list {
		out[i] = jsontext.Value(r)
	}
	return out
}

func TestDecode_Rejects(t *testing.T) {
	set, valid := definitions(t), file(t, "service.yaml")
	for name, c := range map[string]struct{ from, to, want string }{
		"다른 판":            {"mapping.v1", "mapping.v2", "api_version"},
		"모르는 키":           {"system:", "sistem:", "sistem"},
		"문서 둘":            {"confirmed:", "---\nconfirmed:", "문서 하나"},
		"없는 유형":           {"object: Service", "object: Servise", "쓸 수 있는 유형이 아님"},
		"액션이 쓰는 유형":       {"object: Service", "object: Proposal", "수집기가 쓰는 유형이 아님"},
		"system 없음":       {"system: example-catalog\n", "", "system이 없음"},
		"표지를 정하지 않음":      {"markings: []\n", "", "markings가 없음"},
		"빠진 속성":           {"  slo_ref: {none: true}\n", "", "fields.slo_ref가 없음"},
		"유형에 없는 속성":       {"  slo_ref:", "  owner: {none: true}\n  slo_ref:", "fields.owner"},
		"공통 속성":           {"  slo_ref:", "  deleted_at: {none: true}\n  slo_ref:", "fields.deleted_at"},
		"방법이 둘":           {"{none: true}", "{none: true, undecided: true}", "하나만"},
		"방법이 없음":          {"{none: true}", "{}", "하나만"},
		"JSON Pointer 아님": {"/spec/language", "spec.language", "JSON Pointer"},
		"from 없는 values":  {"{none: true}", "{none: true, values: {a: b}}", "values는 from과"},
		"형식이 다른 values":   {"high: 1", "high: 일", "int 형식이 아님"},
		"id가 없음":          {"id: {from: /metadata/name}", "id: {none: true}", "fields.id"},
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Count(valid, c.from) < 1 {
				t.Fatalf("예시에 %q가 없음", c.from)
			}
			_, err := Decode([]byte(strings.Replace(valid, c.from, c.to, 1)), set)
			if !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("오류 %v, 기대값 %q", err, c.want)
			}
		})
	}
}

func TestReady(t *testing.T) {
	set, valid := definitions(t), file(t, "service.yaml")
	body, _, _ := strings.Cut(valid, "\nconfirmed:")
	for name, c := range map[string]struct{ text, want string }{
		"확정함":         {valid, ""},
		"주석과 줄만 바꿈":   {"# 설명\n" + strings.Replace(valid, "  name:", "\n  name:", 1), ""},
		"확정하지 않음":     {body, "confirmed가 없음"},
		"확정한 사람이 없음":  {strings.Replace(valid, "by: example", "by: ''", 1), "confirmed가 없음"},
		"뒤에 자리를 바꿈":   {strings.Replace(valid, "/spec/language", "/spec/runtime", 1), "내용이 바뀜"},
		"뒤에 값의 표를 바꿈": {strings.Replace(valid, "high: 1", "high: 2", 1), "내용이 바뀜"},
		"뒤에 표지를 바꿈":   {strings.Replace(valid, "markings: []", "markings: [pii]", 1), "내용이 바뀜"},
		"뒤에 출처를 바꿈":   {strings.Replace(valid, "example-catalog", "other", 1), "내용이 바뀜"},
	} {
		t.Run(name, func(t *testing.T) {
			m, err := Decode([]byte(c.text), set)
			if err != nil {
				t.Fatal(err)
			}
			err = m.Ready()
			if c.want == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if !errors.Is(err, ErrUnconfirmed) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("오류 %v, 기대값 %q", err, c.want)
			}
			if _, err := m.Apply(set, records(t, file(t, "records.json"))); !errors.Is(err, ErrUnconfirmed) {
				t.Errorf("확정하지 않은 매핑을 적용함: %v", err)
			}
		})
	}
}

// 해시까지 맞춰 적어도 미정이 남은 매핑은 쓰지 않음.
func TestUndecidedIsNeverReady(t *testing.T) {
	m, err := Decode([]byte(file(t, "draft.yaml")), definitions(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Confirm("example"); !errors.Is(err, ErrUnconfirmed) || !strings.Contains(err.Error(), "tier") {
		t.Errorf("미정이 남은 매핑의 확정: %v", err)
	}
	m.Confirmed = &Confirmation{By: "example", SHA256: m.digest()}
	if err := m.Ready(); !errors.Is(err, ErrUnconfirmed) || !strings.Contains(err.Error(), "tier") {
		t.Errorf("미정이 남은 매핑: %v", err)
	}
}

func TestConfirm(t *testing.T) {
	set := definitions(t)
	body, _, _ := strings.Cut(file(t, "service.yaml"), "\nconfirmed:")
	m, err := Decode([]byte(body), set)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Confirm(" "); err == nil {
		t.Error("이름 없이 확정함")
	}
	entry, err := m.Confirm("example")
	if err != nil {
		t.Fatal(err)
	}
	if m, err = Decode([]byte(body+"\n"+entry), set); err != nil || m.Ready() != nil {
		t.Errorf("확정한 파일: %v, %v", err, m.Ready())
	}
	if _, err := m.Confirm("example"); !errors.Is(err, ErrConfirmed) {
		t.Errorf("다시 확정: %v", err)
	}
}

func TestApply(t *testing.T) {
	set := definitions(t)
	m, err := Read("testdata/service.yaml", set)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Apply(set, records(t, file(t, "records.json")))
	want := []Row{
		{"service:checkout", map[string]any{"name": "결제", "tier": int64(1), "runtime": "go", "deploy_target": "seoul-1", "slo_ref": nil}},
		{"service:search", map[string]any{"name": "검색", "tier": int64(3), "runtime": nil, "deploy_target": nil, "slo_ref": nil}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v, %v\n기대값 %v", got, err, want)
	}

	const whole = `{"metadata":{"name":"a","title":"가","annotations":{"example.com/cluster":"c"}},"spec":{"criticality":"high","language":"go"}}`
	for name, c := range map[string]struct{ body, want string }{
		"표에 없는 값":       {"[" + whole + "," + strings.Replace(whole, "high", "secret-value", 1) + "]", "2번째 레코드의 tier: values에 없는 값"},
		"형식이 다름":        {"[" + strings.Replace(whole, `"go"`, "7", 1) + "]", "1번째 레코드의 runtime: string 형식이 아님"},
		"id가 없음":        {`[{"metadata":{}}]`, "1번째 레코드의 id"},
		"빈 id":          {"[" + strings.Replace(whole, `"name":"a"`, `"name":""`, 1) + "]", "1번째 레코드의 id"},
		"같은 id":         {"[" + whole + "," + whole + "]", "1번째와 2번째"},
		"어느 레코드에도 없는 곳": {"[" + strings.Replace(whole, "language", "lang", 1) + "]", "runtime의 from이 어느 레코드에도 없음"},
		"레코드가 객체가 아님":   {"[" + whole + `,"secret-value"]`, "2번째 레코드의 id"},
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := m.Apply(set, records(t, c.body))
			if rows != nil || !errors.Is(err, ErrRecords) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v, 오류 %v, 기대값 %q", rows, err, c.want)
			}
			if err != nil && strings.Contains(err.Error(), "secret-value") {
				t.Errorf("레코드의 값이 오류에 있음: %v", err)
			}
		})
	}
}

func TestParse(t *testing.T) {
	day := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		p    defs.Property
		in   string
		want any // nil이면 거부
	}{
		{defs.Property{Type: "string"}, `"가"`, "가"},
		{defs.Property{Type: "string"}, `1`, nil},
		{defs.Property{Type: "int"}, `9007199254740993`, int64(9007199254740993)},
		{defs.Property{Type: "int"}, `1.5`, nil},
		{defs.Property{Type: "int"}, `"1"`, nil},
		{defs.Property{Type: "float"}, `1.5`, 1.5},
		{defs.Property{Type: "bool"}, `false`, false},
		{defs.Property{Type: "bool"}, `0`, nil},
		{defs.Property{Type: "timestamp"}, `"2026-12-31T00:00:00Z"`, day},
		{defs.Property{Type: "timestamp"}, `"2026-12-31"`, nil},
		{defs.Property{Type: "date"}, `"2026-12-31"`, day},
		{defs.Property{Type: "date"}, `"31/12/2026"`, nil},
		{defs.Property{Type: "enum", Values: []string{"wiki"}}, `"wiki"`, "wiki"},
		{defs.Property{Type: "enum", Values: []string{"wiki"}}, `"blog"`, nil},
		{defs.Property{Type: "json"}, `{"a": 1}`, json.RawMessage(`{"a": 1}`)},
		{defs.Property{Type: "string", List: true}, `["a", "b"]`, []string{"a", "b"}},
		{defs.Property{Type: "int", List: true}, `[1]`, []int64{1}},
		{defs.Property{Type: "string", List: true}, `["a", null]`, nil},
		{defs.Property{Type: "string", List: true}, `"a"`, nil},
	} {
		t.Run(fmt.Sprintf("%s_%t_%s", c.p.Type, c.p.List, c.in), func(t *testing.T) {
			got, err := parse(c.p, jsontext.Value(c.in))
			if c.want == nil && err == nil || c.want != nil && (err != nil || !reflect.DeepEqual(got, c.want)) {
				t.Errorf("%#v, %v. 기대값 %#v", got, err, c.want)
			}
		})
	}
}

func TestCompare(t *testing.T) {
	set := definitions(t)
	answer, err := Read("testdata/service.yaml", set)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := Read("testdata/draft.yaml", set)
	if err != nil {
		t.Fatal(err)
	}
	score, err := Compare(draft, answer)
	want := "맞음 deploy_target|맞음 id|틀림 name|맞음 runtime|맞음 slo_ref|미정 tier|정확도 4/6 (66.7%)|정한 속성의 정확도 4/5 (80.0%)|미정 1개"
	if got := strings.Join(score.Lines(), "|"); err != nil || got != want {
		t.Errorf("%s, %v\n기대값 %s", got, err, want)
	}
	if _, err := Compare(answer, draft); err == nil {
		t.Error("미정이 있는 정답과 대조함")
	}
	other := draft
	other.Object = "Bot"
	if _, err := Compare(other, answer); err == nil {
		t.Error("다른 유형과 대조함")
	}
	// 자리가 같아도 값의 표가 다르면 틀림
	values := strings.Replace(file(t, "service.yaml"), "high: 1", "high: 3", 1)
	if draft, err = Decode([]byte(values), set); err != nil {
		t.Fatal(err)
	}
	if score, err = Compare(draft, answer); err != nil || score["tier"] != Wrong {
		t.Errorf("값의 표가 다른 속성: %v, %v", score["tier"], err)
	}
}
