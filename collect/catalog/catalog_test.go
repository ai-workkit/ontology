package catalog

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"ontology/collect/core"
	"ontology/collect/github"
)

func ptr[T any](v T) *T { return &v }

func example(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/service.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDecode(t *testing.T) {
	got, err := Decode(example(t))
	want := []Service{
		{Name: "checkout", Tier: ptr(1), Runtime: ptr("go"), DeployTarget: ptr("seoul-1"), SLORef: ptr("docs/slo/checkout.md")},
		{Name: "checkout-worker"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := Decode("api_version: catalog.v1\nservices: []\n"); err != nil || len(got) != 0 {
		t.Errorf("서비스가 없다고 적은 파일: %v, %v", got, err)
	}
}

// 거부한 파일의 저장소는 저장된 서비스가 그대로 남음. 오류에는 파일의 값이 없음.
func TestDecode_Rejects(t *testing.T) {
	const head = "api_version: catalog.v1\nservices:\n"
	for name, c := range map[string]struct{ text, want string }{
		"빈 파일":         {"", ""},
		"YAML이 아님":     {"services: [secret", "line"},
		"다른 도구의 파일":    {"apiVersion: v1\nkind: Service\n", "line 1, line 2"},
		"판이 다름":        {"api_version: catalog.v2\nservices: []\n", "api_version"},
		"판이 없음":        {"services: []\n", "api_version"},
		"services가 없음": {"api_version: catalog.v1\n", "services가 없음"},
		"빈 services":   {"api_version: catalog.v1\nservices:\n", "services가 없음"},
		"모르는 키":        {head + "  - {name: a, secret: 1}\n", "line 3"},
		"문서가 둘":        {head + "  - {name: a}\n---\n" + head, "둘 이상"},
		"이름이 없음":       {head + "  - {tier: 1}\n", "1번째 서비스의 name"},
		"빈칸으로 끝나는 이름":  {head + "  - {name: 'secret '}\n", "1번째 서비스의 name"},
		"줄바꿈이 든 이름":    {head + `  - {name: "a\nb"}` + "\n", "1번째 서비스의 name"},
		"긴 이름":         {head + "  - {name: " + strings.Repeat("a", 256) + "}\n", "1번째 서비스의 name"},
		"겹친 이름":        {head + "  - {name: secret}\n  - {name: secret}\n", "2번째 서비스의 name이 앞에"},
		"tier 0":       {head + "  - {name: a, tier: 0}\n", "1번째 서비스의 tier"},
		"tier 4":       {head + "  - {name: a, tier: 4}\n", "1번째 서비스의 tier"},
		"글로 적은 tier":   {head + "  - {name: a, tier: secret}\n", "line 3"},
	} {
		got, err := Decode(c.text)
		if !errors.Is(err, ErrFormat) || got != nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v, %v. 기대값 %q", name, got, err, c.want)
		}
	}
}

// fakeRepos는 저장소마다의 카탈로그. 없는 저장소는 지워진 것임.
type fakeRepos struct {
	refs  []core.Ref
	files map[string]func() (github.Catalog, error)
}

func (f *fakeRepos) Refs(core.Event) ([]core.Ref, error) { return f.refs, nil }

func (f *fakeRepos) List(_ context.Context, typ string, _ time.Time, visit func(core.Ref) error) error {
	for _, id := range slices.Sorted(func(yield func(string) bool) {
		for id := range f.files {
			if !yield(id) {
				return
			}
		}
	}) {
		if err := visit(core.Ref{Type: typ, ID: id}); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeRepos) Catalog(_ context.Context, repo string) (github.Catalog, error) {
	if read := f.files[repo]; read != nil {
		return read()
	}
	return github.Catalog{}, core.ErrGone
}

// 저장소를 가리키는 이벤트만 그 저장소의 카탈로그를 가리킴.
func TestRefs(t *testing.T) {
	s := New(&fakeRepos{refs: []core.Ref{{Type: "Repo", ID: "repo:1"}, {Type: "Commit", ID: "commit:1@a"}}})
	want := []core.Ref{{Type: "Service", ID: "repo:1"}}
	if got, err := s.Refs(core.Event{}); err != nil || !slices.Equal(got, want) {
		t.Errorf("%v, %v", got, err)
	}
	s = New(&fakeRepos{files: map[string]func() (github.Catalog, error){"repo:1": nil}})
	var got []core.Ref
	err := s.List(t.Context(), "Service", time.Time{}, func(ref core.Ref) error { got = append(got, ref); return nil })
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("목록 %v, %v", got, err)
	}
}
