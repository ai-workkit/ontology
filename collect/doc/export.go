// Package doc은 llm-wiki가 내보낸 문서의 목록을 Doc 객체와 담당 팀 링크로 반영함.
// 규칙은 docs/design/collector-doc.md에 있음.
package doc

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

var (
	repoShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	pathShape = regexp.MustCompile(`^[^\x00-\x1f\x7f]+$`)
	hashShape = regexp.MustCompile(`^[0-9a-f]{64}$`)
	teamShape = regexp.MustCompile(`^team:[a-z0-9][a-z0-9_-]*$`)
	markShape = regexp.MustCompile(`^(repo:[A-Za-z0-9_=-]+|team:[a-z0-9][a-z0-9_-]*|security|data:customer)$`)
	kinds     = []string{"wiki", "spec", "plan", "runbook"} // types/doc.yaml의 kind
)

// Export는 llm-wiki의 tools/export-docs.py가 내보낸 파일 하나.
type Export struct {
	Objects []Doc  `json:"objects"`
	Links   []Link `json:"links"`
}

// Doc의 Canonical은 빠졌거나 null인 값을 거짓으로 읽지 않게 포인터로 받음.
type Doc struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	SourceSystem string `json:"source_system"`
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	URL          string `json:"url"`
	SourceHash   string `json:"source_hash"`
	Canonical    *bool  `json:"canonical"`
}

// Link는 문서의 담당 팀.
type Link struct {
	Type string `json:"type"`
	From string `json:"from"`
	To   string `json:"to"`
}

// Decode는 모르는 필드가 있거나 잘린 파일을 거부함. 오류에 문서의 제목을 넣지 않음.
func Decode(r io.Reader) (Export, error) {
	var x Export
	err := json.UnmarshalRead(r, &x, json.RejectUnknownMembers(true))
	var syntax *jsontext.SyntacticError
	var semantic *json.SemanticError
	switch {
	case errors.As(err, &syntax):
		return Export{}, fmt.Errorf("문서 파일의 %d바이트 뒤가 JSON이 아니거나 이름이 겹침", syntax.ByteOffset)
	case errors.As(err, &semantic):
		return Export{}, fmt.Errorf("문서 파일의 %d바이트 뒤에 모르는 필드나 다른 형식의 값이 있음", semantic.ByteOffset)
	}
	return x, err
}

// Repo는 문서가 든 저장소와 그 문서에 붙일 표지.
type Repo struct {
	name     string
	markings []string
}

// NewRepo의 markings는 쉼표로 이은 표지. 모두에게 열린 저장소는 public이라고 적음. 비어 있으면 정하지 않은 것이라 거부함.
func NewRepo(name, markings string) (Repo, error) {
	if !repoShape.MatchString(name) {
		return Repo{}, fmt.Errorf("저장소 %q가 소유자/이름의 모양이 아님", name)
	}
	if markings == "public" {
		return Repo{name, []string{}}, nil
	}
	list := strings.Split(markings, ",")
	for _, m := range list {
		if !markShape.MatchString(m) {
			return Repo{}, fmt.Errorf("표지 %q를 쓸 수 없음. public이나 repo:, team:, security, data:customer를 쉼표로 이음", m)
		}
	}
	slices.Sort(list)
	return Repo{name, slices.Compact(list)}, nil
}

func (r Repo) prefix() string { return "doc:github/" + r.name + "/" }

// owners는 파일이 이 저장소의 문서로만 되어 있는지 보고 문서마다의 담당 팀을 돌려줌.
func (x Export) owners(r Repo) (map[string]string, error) {
	if x.Objects == nil || x.Links == nil {
		return nil, errors.New("objects나 links가 없음")
	}
	docs := map[string]bool{}
	for i, d := range x.Objects {
		path, ours := strings.CutPrefix(d.ID, r.prefix())
		switch {
		case !ours || !pathShape.MatchString(path):
			return nil, fmt.Errorf("objects[%d]: id가 %s의 문서가 아님", i, r.name)
		case docs[d.ID]:
			return nil, fmt.Errorf("objects[%d]: id가 겹침", i)
		case d.Type != "Doc" || !slices.Contains(kinds, d.Kind):
			return nil, fmt.Errorf("objects[%d]: 모르는 type이나 kind", i)
		case d.SourceSystem == "" || d.Title == "" || d.Canonical == nil:
			return nil, fmt.Errorf("objects[%d]: source_system, title, canonical 가운데 없는 것이 있음", i)
		case !strings.HasPrefix(d.URL, "https://"):
			return nil, fmt.Errorf("objects[%d]: url이 https가 아님", i)
		case !hashShape.MatchString(d.SourceHash):
			return nil, fmt.Errorf("objects[%d]: source_hash가 SHA-256이 아님", i)
		}
		docs[d.ID] = true
	}
	owners := map[string]string{}
	for i, l := range x.Links {
		switch {
		case l.Type != "doc_owned_by" || !docs[l.From] || !teamShape.MatchString(l.To):
			return nil, fmt.Errorf("links[%d]: 파일에 있는 문서에서 팀으로 가는 doc_owned_by가 아님", i)
		case owners[l.From] != "":
			return nil, fmt.Errorf("links[%d]: 문서 하나에 담당 팀이 둘임", i)
		}
		owners[l.From] = l.To
	}
	return owners, nil
}
