// Package search는 객체를 검색 엔진에 색인하고, 찾은 것을 Postgres의 행 보안으로 다시 거름.
// 규칙은 docs/design/search.md에 있음.
package search

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"ontology/authz"
)

// ErrUnavailable은 검색 엔진이 답하지 못함.
var ErrUnavailable = errors.New("검색 엔진을 쓸 수 없음")

// Engine은 검색 엔진. 지킬 것은 searchtest.Check가 확인함.
type Engine interface {
	// Apply는 변경을 반영하고 거부한 문서의 오류를 ID마다 돌려줌. 이미 가진 것보다 Version이 작은 변경은 버리고 오류로 보지 않음.
	// 어디까지 반영했는지 모르면 err를 돌려줌. 부르는 쪽이 같은 변경을 다시 보냄.
	Apply(ctx context.Context, changes []Change) (rejected map[string]error, err error)
	// Search는 관련도 순서의 후보. 볼 수 없는 문서가 있을 수 있어 수를 돌려주지 않음.
	Search(ctx context.Context, q Query) ([]Hit, error)
}

// Store는 색인을 새로 만들 수 있는 검색 엔진. 지킬 것은 searchtest.CheckReindex가 확인함.
type Store interface {
	Engine
	// Create는 끝내지 못한 재색인의 색인을 지우고 빈 색인을 만듦. 이때부터 Apply는 이 색인에도 씀. Search는 아직 보지 않음.
	Create(ctx context.Context) (index string, err error)
	// Copy는 index에만 씀. 거부와 오류는 Apply와 같음.
	Copy(ctx context.Context, index string, changes []Change) (rejected map[string]error, err error)
	// Promote는 Search가 index를 보게 하고 전에 보던 색인을 지움. 둘은 한 번에 바뀜.
	Promote(ctx context.Context, index string) error
	// Discard는 Promote하지 않은 index를 지움.
	Discard(ctx context.Context, index string) error
}

// Change는 문서 하나의 새 상태. Document가 nil이면 지움.
type Change struct {
	ID       string
	Version  int64
	Document *Document
}

type Document struct {
	Kind     string
	Title    string
	Keywords []string
	Markings []string
}

// Query는 Offset부터 Limit개의 후보를 찾음. 문서의 표지가 모두 Markings에 들어야 함. Kinds가 비면 모든 유형.
type Query struct {
	Text          string
	Kinds         []string
	Markings      []string
	Offset, Limit int
}

type Hit struct{ Kind, ID string }

// Request는 사람이 찾는 말. Kinds가 비면 색인하는 모든 유형.
type Request struct {
	Text  string
	Kinds []string
	Limit int
}

func (r Request) check() error {
	if r.Text == "" || r.Limit < 1 {
		return errors.New("찾을 말과 1 이상의 수가 필요함")
	}
	for _, name := range r.Kinds {
		if !Searchable(name) {
			return fmt.Errorf("찾을 수 없는 유형 %q", name)
		}
	}
	return nil
}

type Result struct{ Kind, ID, Title string }

// Page는 주체가 볼 수 있는 결과. More는 볼 수 있는 결과가 더 있다는 뜻이고, 볼 수 없는 것은 어디에도 드러나지 않음.
type Page struct {
	Results []Result
	More    bool
	Exact   bool // 검색 엔진을 쓰지 못해 정확 일치로 찾음
}

const (
	candidates    = 100  // 엔진에 한 번에 묻는 수
	maxCandidates = 1000 // 한 요청이 보는 후보
)

// Find는 주체가 볼 수 있는 객체를 찾음. tx와 s는 authz의 As가 준 것이어야 함. 제목은 색인이 아니라 DB의 값임.
func Find(ctx context.Context, engine Engine, tx pgx.Tx, s authz.Subject, r Request) (Page, error) {
	if err := r.check(); err != nil {
		return Page{}, err
	}
	var found []Result
	seen := map[string]bool{} // 쪽 사이에 색인이 바뀌면 같은 후보가 또 옴
	for offset := 0; len(found) <= r.Limit && offset < maxCandidates; offset += candidates {
		hits, err := engine.Search(ctx, Query{Text: r.Text, Kinds: r.Kinds, Markings: s.Markings(), Offset: offset, Limit: candidates})
		if err != nil {
			return Page{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		fresh := slices.DeleteFunc(slices.Clone(hits), func(h Hit) bool { return seen[h.ID] })
		visible, err := titles(ctx, tx, fresh)
		if err != nil {
			return Page{}, err
		}
		for _, h := range fresh {
			if title, ok := visible[h.ID]; ok && !seen[h.ID] {
				found = append(found, Result{h.Kind, h.ID, title})
			}
			seen[h.ID] = true
		}
		if len(hits) < candidates {
			break
		}
	}
	return page(found, r.Limit), nil
}

func page(found []Result, limit int) Page {
	return Page{Results: found[:min(len(found), limit)], More: len(found) > limit}
}

// titles는 행 보안을 통과하고 지워지지 않은 객체의 제목.
func titles(ctx context.Context, tx pgx.Tx, hits []Hit) (map[string]string, error) {
	ids := map[string][]string{}
	for _, h := range hits {
		ids[h.Kind] = append(ids[h.Kind], h.ID)
	}
	visible := map[string]string{}
	for name, list := range ids {
		k, ok := kinds[name]
		if !ok {
			return nil, fmt.Errorf("검색 엔진이 모르는 유형 %q를 줌", name)
		}
		documents, err := documents(ctx, tx, name, k, byIDs, list)
		if err != nil {
			return nil, err
		}
		for id, d := range documents {
			visible[id] = d.Title
		}
	}
	return visible, nil
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// documents는 접속한 역할에게 보이는, 지워지지 않은 객체의 지금 상태. where와 args는 read의 것.
func documents(ctx context.Context, db querier, name string, k kind, where string, args ...any) (map[string]*Document, error) {
	rows, err := db.Query(ctx, k.read(name, where), args...)
	if err != nil {
		return nil, fmt.Errorf("%s 읽기: %w", name, err)
	}
	found := map[string]*Document{}
	var id string
	var d Document
	if _, err := pgx.ForEachRow(rows, []any{&id, &d.Title, &d.Keywords, &d.Markings}, func() error {
		found[id] = &Document{name, d.Title, slices.Clone(d.Keywords), slices.Clone(d.Markings)}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s 읽기: %w", name, err)
	}
	return found, nil
}
