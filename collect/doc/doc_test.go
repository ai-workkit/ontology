package doc

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"ontology/defs"
)

func example(t *testing.T) Export {
	t.Helper()
	f, err := os.Open("testdata/docs.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	x, err := Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func repo(t *testing.T, name, markings string) Repo {
	t.Helper()
	r, err := NewRepo(name, markings)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDecode_RejectsBrokenFile(t *testing.T) {
	data, err := os.ReadFile("testdata/docs.json")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"잘린 파일":   string(data[:len(data)/2]),
		"빈 파일":    "",
		"모르는 필드":  strings.Replace(string(data), `"canonical"`, `"secret-canonical"`, 1),
		"다른 형식":   strings.Replace(string(data), `"배포",`, `1,`, 1),
		"겹친 이름":   strings.Replace(string(data), `"title"`, `"kind"`, 1),
		"뒤에 붙은 글": string(data) + "{}",
	} {
		if x, err := Decode(strings.NewReader(text)); err == nil || x.Objects != nil || strings.Contains(err.Error(), "배포") || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOwners(t *testing.T) {
	r := repo(t, "acme/wiki", "public")
	x := example(t)
	owners, err := x.owners(r)
	if err != nil || len(owners) != 1 || owners["doc:github/acme/wiki/norms/배포.md"] != "team:platform" {
		t.Errorf("%v, %v", owners, err)
	}
	// 문서와 그 담당 링크를 함께 바꿔 링크의 검사에 대신 걸리지 않게 함
	rename := func(x *Export, id string) { x.Objects[0].ID, x.Links[0].From = id, id }
	for name, change := range map[string]func(*Export){
		"objects가 없음":   func(x *Export) { x.Objects = nil },
		"links가 없음":     func(x *Export) { x.Links = nil },
		"다른 저장소의 문서":    func(x *Export) { rename(x, "doc:github/acme/wiki2/a.md") },
		"경로가 없음":        func(x *Export) { rename(x, "doc:github/acme/wiki/") },
		"줄바꿈이 든 경로":     func(x *Export) { rename(x, x.Objects[0].ID+"\n") },
		"겹친 ID":         func(x *Export) { x.Objects[1].ID = x.Objects[0].ID },
		"다른 유형":         func(x *Export) { x.Objects[0].Type = "Repo" },
		"모르는 종류":        func(x *Export) { x.Objects[0].Kind = "memo" },
		"출처가 없음":        func(x *Export) { x.Objects[0].SourceSystem = "" },
		"제목이 없음":        func(x *Export) { x.Objects[0].Title = "" },
		"정본 표시가 없음":     func(x *Export) { x.Objects[0].Canonical = nil },
		"스크립트 주소":       func(x *Export) { x.Objects[0].URL = "javascript:alert(1)" },
		"해시가 아님":        func(x *Export) { x.Objects[0].SourceHash = "abc" },
		"다른 링크":         func(x *Export) { x.Links[0].Type = "doc_mentions" },
		"파일에 없는 문서의 링크": func(x *Export) { x.Links[0].From += "x" },
		"사람에게 가는 링크":    func(x *Export) { x.Links[0].To = "person:1" },
		"담당 팀이 둘":       func(x *Export) { x.Links = append(x.Links, Link{"doc_owned_by", x.Links[0].From, "team:b"}) },
	} {
		x := example(t)
		change(&x)
		if owners, err := x.owners(r); err == nil || owners != nil || strings.Contains(err.Error(), "배포") {
			t.Errorf("%s: %v, %v", name, owners, err)
		}
	}
}

func TestNewRepo(t *testing.T) {
	for given, want := range map[string]string{
		"public": "[]", "team:docs": "[team:docs]", "repo:R_kgDO1-_=": "[repo:R_kgDO1-_=]", "team:docs,security,team:docs": "[security team:docs]", "data:customer": "[data:customer]",
	} {
		if r, err := NewRepo("acme/wiki", given); err != nil || r.markings == nil || fmt.Sprint(r.markings) != want {
			t.Errorf("%q: %v, %v", given, r.markings, err)
		}
	}
	for _, given := range []string{"", "none", "public,team:docs", "team:", "team:docs,", "team:docs, security", "repo:", "channel:C1", "pii", "PUBLIC"} {
		if r, err := NewRepo("acme/wiki", given); err == nil {
			t.Errorf("표지 %q를 받음: %v", given, r.markings)
		}
	}
	for _, name := range []string{"", "wiki", "acme/", "/wiki", "acme/wiki/docs", "acme/wi ki"} {
		if _, err := NewRepo(name, "public"); err == nil {
			t.Errorf("저장소 %q를 받음", name)
		}
	}
}

// kinds는 정의의 값과 같아야 함.
func TestKinds_MatchDefinition(t *testing.T) {
	schema, err := os.ReadFile("../../schema/ontology.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := defs.NewValidator(schema)
	if err != nil {
		t.Fatal(err)
	}
	set, err := v.LoadSet(os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	if want := set.Objects["Doc"].Properties["kind"].Values; !slices.Equal(kinds, want) {
		t.Errorf("종류 %v, 정의 %v", kinds, want)
	}
}
