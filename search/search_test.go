package search_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"ontology/defs"
	"ontology/search"
	"ontology/search/searchtest"
)

func TestMemory(t *testing.T) {
	var engine searchtest.Memory
	searchtest.Check(t, &engine)
	searchtest.CheckReindex(t, &engine)
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// 색인하는 속성은 정의에 있는 글이고 가림 표지가 없음. 문서의 표와도 같음.
func TestKinds_MatchDefinitions(t *testing.T) {
	validator, err := defs.NewValidator([]byte(read(t, "../schema/ontology.v1.json")))
	if err != nil {
		t.Fatal(err)
	}
	set, err := validator.LoadSet(os.DirFS(".."))
	if err != nil {
		t.Fatal(err)
	}
	doc := read(t, "../docs/design/search.md")
	for name, columns := range search.Indexed() {
		if slices.Contains([]string{"Person", "Proposal", "Approval", "Execution", "Outcome", "IpBlock", "Mute"}, name) {
			t.Errorf("%s를 색인함. 이름이나, 지우면 복사본도 지워야 하는 글이 있음", name)
		}
		for i, column := range append(slices.Clone(columns.Texts), columns.Lists...) {
			p, ok := set.Objects[name].Properties[column]
			if !ok || p.Type != "string" || p.List != (i >= len(columns.Texts)) || len(p.Markings) > 0 {
				t.Errorf("%s.%s: 정의 %+v", name, column, p)
			}
		}
		quoted := func(names []string) string { return "`" + strings.Join(names, "`, `") + "`" }
		row := "| `" + name + "` | " + quoted(columns.Texts[:1]) + " | "
		if rest := append(slices.Clone(columns.Texts[1:]), columns.Lists...); len(rest) > 0 {
			row += quoted(rest) + " "
		}
		if !strings.Contains(doc, "\n"+row+"|\n") {
			t.Errorf("search.md에 %q가 없음", row+"|")
		}
	}
}
