// Package searchtest는 메모리에만 있는 검색 엔진과, 검색 엔진이 지킬 것의 검사.
package searchtest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"ontology/search"
)

// Memory는 메모리에만 있는 검색 엔진. 말이 제목이나 함께 찾는 말에 들어 있으면 찾음. 형태소는 모름.
type Memory struct {
	mu      sync.Mutex
	indexes map[string]map[string]entry
	current string // 찾기가 보는 색인. 처음의 이름은 빈 글
	made    int

	// Before는 Apply가 반영하기 전에 부름. 오류를 돌려주면 아무것도 반영하지 않음.
	Before func(ctx context.Context, changes []search.Change) error
	// Reject는 문서 하나를 거부하는 오류. nil이면 받음.
	Reject func(search.Change) error
	// Down은 Search가 돌려주는 오류. nil이면 찾음.
	Down error
	// Unfiltered면 표지를 거르지 않음.
	Unfiltered bool
	// BeforeCopy는 Copy가 쓰기 전에 부름. 오류를 돌려주면 아무것도 쓰지 않음.
	BeforeCopy func(context.Context, []search.Change) error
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
	m.start()
	return m.write(slices.Collect(maps.Keys(m.indexes)), changes), nil
}

func (m *Memory) start() {
	if m.indexes == nil {
		m.indexes = map[string]map[string]entry{"": {}}
	}
}

func (m *Memory) write(indexes []string, changes []search.Change) map[string]error {
	rejected := map[string]error{}
	for _, c := range changes {
		if m.Reject != nil {
			if err := m.Reject(c); err != nil {
				rejected[c.ID] = err
				continue
			}
		}
		for _, index := range indexes {
			if c.Version >= m.indexes[index][c.ID].version {
				m.indexes[index][c.ID] = entry{c.Version, c.Document}
			}
		}
	}
	return rejected
}

func (m *Memory) Create(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.start()
	maps.DeleteFunc(m.indexes, func(index string, _ map[string]entry) bool { return index != m.current })
	m.made++
	index := fmt.Sprint("index-", m.made)
	m.indexes[index] = map[string]entry{}
	return index, nil
}

func (m *Memory) Copy(ctx context.Context, index string, changes []search.Change) (map[string]error, error) {
	if m.BeforeCopy != nil {
		if err := m.BeforeCopy(ctx, changes); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.indexes[index] == nil {
		return nil, fmt.Errorf("색인 %s가 없음", index)
	}
	return m.write([]string{index}, changes), nil
}

func (m *Memory) Promote(_ context.Context, index string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.indexes[index] == nil {
		return fmt.Errorf("색인 %s가 없음", index)
	}
	m.indexes, m.current = map[string]map[string]entry{index: m.indexes[index]}, index
	return nil
}

func (m *Memory) Discard(_ context.Context, index string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.indexes, index)
	return nil
}

// Indexes는 가진 색인의 수.
func (m *Memory) Indexes() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.indexes)
}

func (m *Memory) Search(_ context.Context, q search.Query) ([]search.Hit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Down != nil {
		return nil, m.Down
	}
	text := strings.ToLower(q.Text)
	var hits []search.Hit
	state := m.indexes[m.current]
	for _, id := range slices.Sorted(maps.Keys(state)) {
		d := state[id].document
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

// Titles는 찾기가 보는 문서의 제목. ID 순서이고 표지를 보지 않음.
func (m *Memory) Titles() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var titles []string
	state := m.indexes[m.current]
	for _, id := range slices.Sorted(maps.Keys(state)) {
		if d := state[id].document; d != nil {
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
	apply(search.Change{ID: "issue:1", Version: 7, Document: document("Issue", "payment slow", "team:a")})
	want("같은 변경을 두 번", search.Query{Text: "payment", Markings: []string{"team:a"}}, "issue:1")
	apply(search.Change{ID: "issue:1", Version: 8})
	apply(search.Change{ID: "issue:1", Version: 7, Document: document("Issue", "payment slow")})
	want("지운 뒤에 온 옛 상태", search.Query{Text: "payment"})
	apply(search.Change{ID: "none:1", Version: 9})
	apply(search.Change{ID: "issue:1", Version: 10, Document: document("Issue", "payment slow")})
	want("되살아난 문서", search.Query{Text: "payment"}, "issue:1")
}

// CheckReindex는 문서가 든 검색 엔진이 재색인에서 기대는 것을 지키는지 봄. 끝나면 before가 없고 "copied" 하나만 남음.
func CheckReindex(t *testing.T, store search.Store) {
	t.Helper()
	document := func(title string) *search.Document {
		return &search.Document{Kind: "Doc", Title: title, Keywords: []string{}, Markings: []string{}}
	}
	ok := func(rejected map[string]error, err error) {
		t.Helper()
		if err != nil || len(rejected) > 0 {
			t.Fatalf("쓰기: %v, %v", rejected, err)
		}
	}
	want := func(what, text string, ids ...string) {
		t.Helper()
		hits, err := store.Search(t.Context(), search.Query{Text: text, Limit: 10})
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
	create := func() string {
		t.Helper()
		index, err := store.Create(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return index
	}

	ok(store.Apply(t.Context(), []search.Change{{ID: "doc:before", Version: 100, Document: document("before")}}))
	left := create()
	ok(store.Copy(t.Context(), left, []search.Change{{ID: "doc:left", Document: document("before left")}}))
	want("Promote하기 전", "before", "doc:before")
	index := create()
	if _, err := store.Copy(t.Context(), left, []search.Change{{ID: "doc:left", Document: document("before left")}}); err == nil {
		t.Error("끝내지 못한 앞 재색인의 색인이 남아 있음")
	}

	// 옮기는 동안의 변경은 두 색인에 들어가고, 늦게 온 복사본이 덮지 않음
	ok(store.Apply(t.Context(), []search.Change{{ID: "doc:changed", Version: 101, Document: document("changed")}, {ID: "doc:gone", Version: 102}}))
	want("옮기는 동안의 변경", "changed", "doc:changed")
	ok(store.Copy(t.Context(), index, []search.Change{{ID: "doc:changed", Document: document("stale")}, {ID: "doc:gone", Document: document("stale")},
		{ID: "doc:copied", Document: document("copied")}}))
	if err := store.Promote(t.Context(), index); err != nil {
		t.Fatal(err)
	}
	want("옮긴 문서", "copied", "doc:copied")
	want("늦게 온 복사본", "stale")
	want("옮기는 동안 바뀐 문서", "changed", "doc:changed")
	want("전의 색인에만 있던 문서", "before")

	dropped := create()
	if err := store.Discard(t.Context(), dropped); err != nil {
		t.Fatal(err)
	}
	ok(store.Apply(t.Context(), []search.Change{{ID: "doc:changed", Version: 103}}))
	want("버린 색인", "copied", "doc:copied")
	want("지운 문서", "changed")
}
