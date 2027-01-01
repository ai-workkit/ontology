// Package searchtest는 메모리에만 있는 검색 엔진과, 검색 엔진이 지킬 것의 검사.
package searchtest

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"ontology/search"
)

// Memory는 메모리에만 있는 검색 엔진. 말이 제목이나 함께 찾는 말에 들어 있으면 찾음. 형태소는 모름.
type Memory struct {
	mu    sync.Mutex
	state map[string]entry

	// Before는 Apply가 반영하기 전에 부름. 오류를 돌려주면 아무것도 반영하지 않음.
	Before func(ctx context.Context, changes []search.Change) error
	// Reject는 문서 하나를 거부하는 오류. nil이면 받음.
	Reject func(search.Change) error
	// Down은 Search가 돌려주는 오류. nil이면 찾음.
	Down error
	// Unfiltered면 표지를 거르지 않음.
	Unfiltered bool
}

type entry struct {
	version  int64
	document *search.Document // 지웠으면 nil. 버전은 남음
}

func (m *Memory) Apply(ctx context.Context, changes []search.Change) (map[string]error, error) {
	if m.Before != nil {
		if err := m.Before(ctx, changes); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == nil {
		m.state = map[string]entry{}
	}
	rejected := map[string]error{}
	for _, c := range changes {
		if m.Reject != nil {
			if err := m.Reject(c); err != nil {
				rejected[c.ID] = err
				continue
			}
		}
		if c.Version >= m.state[c.ID].version {
			m.state[c.ID] = entry{c.Version, c.Document}
		}
	}
	return rejected, nil
}

func (m *Memory) Search(_ context.Context, q search.Query) ([]search.Hit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Down != nil {
		return nil, m.Down
	}
	text := strings.ToLower(q.Text)
	var hits []search.Hit
	for _, id := range slices.Sorted(maps.Keys(m.state)) {
		d := m.state[id].document
		if d == nil || len(q.Kinds) > 0 && !slices.Contains(q.Kinds, d.Kind) ||
			!m.Unfiltered && slices.ContainsFunc(d.Markings, func(marking string) bool { return !slices.Contains(q.Markings, marking) }) ||
			!slices.ContainsFunc(append([]string{d.Title}, d.Keywords...), func(s string) bool { return strings.Contains(strings.ToLower(s), text) }) {
			continue
		}
		hits = append(hits, search.Hit{Kind: d.Kind, ID: id})
	}
	start := min(q.Offset, len(hits))
	return hits[start:min(start+q.Limit, len(hits))], nil
}

// Titles는 가진 문서의 제목. ID 순서이고 표지를 보지 않음.
func (m *Memory) Titles() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var titles []string
	for _, id := range slices.Sorted(maps.Keys(m.state)) {
		if d := m.state[id].document; d != nil {
			titles = append(titles, d.Title)
		}
	}
	return titles
}

// Check는 빈 검색 엔진이 색인기와 찾기가 기대는 것을 지키는지 봄.
func Check(t *testing.T, engine search.Engine) {
	t.Helper()
	apply := func(changes ...search.Change) {
		t.Helper()
		if rejected, err := engine.Apply(t.Context(), changes); err != nil || len(rejected) > 0 {
			t.Fatalf("반영: %v, %v", rejected, err)
		}
	}
	want := func(what string, q search.Query, ids ...string) {
		t.Helper()
		if q.Limit == 0 {
			q.Limit = 10
		}
		hits, err := engine.Search(t.Context(), q)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		var got []string
		for _, h := range hits {
			got = append(got, h.ID)
		}
		slices.Sort(got)
		if !slices.Equal(got, ids) {
			t.Errorf("%s: %q, 기대값 %q", what, got, ids)
		}
	}
	document := func(kind, title string, markings ...string) *search.Document {
		return &search.Document{Kind: kind, Title: title, Keywords: []string{"PAY-7"}, Markings: markings}
	}

	apply(search.Change{ID: "issue:1", Version: 5, Document: document("Issue", "checkout slow")},
		search.Change{ID: "doc:1", Version: 6, Document: document("Doc", "checkout guide", "team:a", "security")})
	want("표지 없이", search.Query{Text: "checkout"}, "issue:1")
	want("표지 하나만", search.Query{Text: "checkout", Markings: []string{"team:a"}}, "issue:1")
	want("표지 모두", search.Query{Text: "checkout", Markings: []string{"team:a", "security", "pii"}}, "doc:1", "issue:1")
	want("유형", search.Query{Text: "checkout", Markings: []string{"team:a", "security"}, Kinds: []string{"Doc"}}, "doc:1")
	want("함께 찾는 말", search.Query{Text: "PAY-7"}, "issue:1")
	want("둘째 쪽", search.Query{Text: "checkout", Offset: 1})

	apply(search.Change{ID: "issue:1", Version: 4, Document: document("Issue", "old title")})
	want("늦게 온 옛 상태", search.Query{Text: "old"})
	apply(search.Change{ID: "issue:1", Version: 4})
	want("늦게 온 옛 삭제", search.Query{Text: "checkout"}, "issue:1")
	apply(search.Change{ID: "issue:1", Version: 7, Document: document("Issue", "payment slow", "team:a")})
	want("바뀐 제목", search.Query{Text: "checkout"})
	want("붙은 표지", search.Query{Text: "payment"})
	apply(search.Change{ID: "issue:1", Version: 8})
	apply(search.Change{ID: "issue:1", Version: 7, Document: document("Issue", "payment slow")})
	want("지운 뒤에 온 옛 상태", search.Query{Text: "payment"})
	apply(search.Change{ID: "none:1", Version: 9})
	apply(search.Change{ID: "issue:1", Version: 10, Document: document("Issue", "payment slow")})
	want("되살아난 문서", search.Query{Text: "payment"}, "issue:1")
}
