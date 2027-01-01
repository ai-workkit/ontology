package github

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"ontology/collect/core"
)

func TestCatalog(t *testing.T) {
	const (
		repo = "repo:" + ontologyRepo
		head = `{"data":{"node":{"nameWithOwner":"ai-workkit/ontology","visibility":"PUBLIC","catalog":`
	)
	for name, c := range map[string]struct {
		ref, reply    string
		want          Catalog
		gone, invalid bool
	}{
		"있음":        {repo, head + `{"text":"a: 1\n","isTruncated":false}}}}`, Catalog{Found: true, Text: "a: 1\n", Markings: []string{}}, false, false},
		"빈 파일":      {repo, head + `{"text":"","isTruncated":false}}}}`, Catalog{Found: true, Markings: []string{}}, false, false},
		"없음":        {repo, head + `null}}}`, Catalog{Markings: []string{}}, false, false},
		"비공개":       {repo, strings.Replace(head, "PUBLIC", "PRIVATE", 1) + `null}}}`, Catalog{Markings: []string{repo}}, false, false},
		"폴더":        {repo, head + `{}}}}`, Catalog{}, false, true},
		"글이 아님":     {repo, head + `{"text":null,"isTruncated":false}}}}`, Catalog{}, false, true},
		"잘림":        {repo, head + `{"text":"a","isTruncated":true}}}}`, Catalog{}, false, true},
		"다른 유형의 ID": {repo, `{"data":{"node":{}}}`, Catalog{}, false, true},
		"모양이 다른 ID": {"service:a", "", Catalog{}, false, true},
		"없는 저장소":    {repo, `{"data":{"node":null},"errors":[{"type":"NOT_FOUND","path":["node"]}]}`, Catalog{}, true, false},
		"권한 없음":     {repo, `{"data":{"node":null},"errors":[{"type":"FORBIDDEN","path":["node","catalog"]}]}`, Catalog{}, false, false},
	} {
		got, err := newSource(t, &fakeGitHub{answer: answers(reply(200, "", c.reply))}).Catalog(t.Context(), c.ref)
		failed := c.gone || c.invalid || name == "권한 없음"
		if !reflect.DeepEqual(got, c.want) || (err != nil) != failed || errors.Is(err, core.ErrGone) != c.gone || errors.Is(err, core.ErrInvalid) != c.invalid {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}
