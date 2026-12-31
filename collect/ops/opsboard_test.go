package ops

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ai-workkit/ops-board/alert"

	"ontology/collect/core"
)

// board는 ops-board가 쓰는 코드로 만든 알림 저장소.
type board struct {
	*alert.Store
	t    *testing.T
	path string
}

func newBoard(t *testing.T) board {
	t.Helper()
	path := filepath.Join(t.TempDir(), "alerts.db")
	store, err := alert.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return board{store, t, path}
}

func (b board) observe(at time.Time, state alert.SignalState, severity alert.Severity) {
	b.t.Helper()
	signal := alert.Signal{RuleID: "slo-burn", RuleVersion: "1", Subject: "api-latency", Service: "api", State: state, Severity: severity, Code: "burn"}
	if err := b.Observe(b.t.Context(), []alert.Signal{signal}, at); err != nil {
		b.t.Fatal(err)
	}
}

func (b board) vote(number int, person, value string) {
	b.t.Helper()
	if _, err := b.Vote(b.t.Context(), alert.Vote{Fingerprint: fp, Number: number, Person: person, Value: value}, time.Now()); err != nil {
		b.t.Fatal(err)
	}
}

func (b board) tool(security string) *OpsBoard {
	b.t.Helper()
	tool, err := NewOpsBoard(b.path, security)
	if err != nil {
		b.t.Fatal(err)
	}
	return tool
}

var fp = alert.Fingerprint("slo-burn", "api-latency")

func TestOpsBoard(t *testing.T) {
	b := newBoard(t)
	first := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	second := first.Add(20 * 24 * time.Hour)
	b.observe(first, alert.Firing, alert.Page)
	b.observe(first.Add(time.Hour), alert.OK, "")
	b.observe(second, alert.Firing, alert.Ticket)
	b.observe(second.Add(time.Hour), alert.Firing, alert.Page)
	b.vote(2, "person:a", alert.VoteNotNeeded)
	b.vote(2, "person:b", alert.VoteNotNeeded)
	b.vote(2, "person:c", alert.VoteNeeded)
	b.vote(1, "person:a", alert.VoteNeeded)

	all, err := b.tool("severity=page").List(t.Context(), time.Time{})
	if keys := slices.Sorted(maps.Keys(all)); err != nil || !slices.Equal(keys, []string{fp, fp + "/1", fp + "/2"}) {
		t.Fatalf("알림 %v, %v", keys, err)
	}
	old, last := all[fp+"/1"], all[fp+"/2"]
	want := map[string]any{"rule": "slo-burn", "severity": "page", "fingerprint": fp, "fired_at": second, "resolved_at": nil,
		"reactions": map[string]int{"needed": 1, "not_needed": 2}, "noise_votes": 2}
	if !reflect.DeepEqual(last.Properties, want) {
		t.Errorf("속성 %v, 기대값 %v", last.Properties, want)
	}
	if !reflect.DeepEqual(all[fp], last) {
		t.Errorf("지문만 적은 객체 %v, 마지막 발생 %v", all[fp], last)
	}
	if !last.Version.Equal(second.Add(time.Hour)) || !old.Version.Equal(first.Add(time.Hour)) {
		t.Errorf("버전 %v, %v", old.Version, last.Version)
	}
	if at := old.Properties["resolved_at"]; at != first.Add(time.Hour) || old.Properties["noise_votes"] != 0 {
		t.Errorf("해소한 발생 %v", old.Properties)
	}
	if last.System != "ops-board" || last.Links[0].Ends[0].ID != "service:api" || !slices.Equal(last.Markings, []string{"security"}) {
		t.Errorf("출처, 링크, 표지 %+v", last)
	}

	since, err := b.tool("severity=ticket").List(t.Context(), second)
	if keys := slices.Sorted(maps.Keys(since)); err != nil || !slices.Equal(keys, []string{fp, fp + "/2"}) {
		t.Errorf("그 뒤에 바뀐 알림 %v, %v", keys, err)
	}
	if m := since[fp].Markings; m == nil || len(m) > 0 {
		t.Errorf("보안 알림이 아닌데 표지 %v", m)
	}
	if one, err := b.tool("severity=page").Get(t.Context(), fp+"/1"); err != nil || !reflect.DeepEqual(one, old) {
		t.Errorf("하나 읽기 %v, %v", one, err)
	}
}

// ops-board는 발생을 지우지 않음. 없으면 다른 파일을 읽은 것이라 지워진 것으로 적지 않음.
func TestOpsBoard_MissingIsNotGone(t *testing.T) {
	b := newBoard(t)
	if _, err := b.tool("severity=page").Get(t.Context(), fp); err == nil || errors.Is(err, core.ErrGone) {
		t.Errorf("빈 저장소: %v", err)
	}
	absent := filepath.Join(t.TempDir(), "none.db")
	other := filepath.Join(t.TempDir(), "other.db")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"없는 파일": absent, "빈 파일": other} {
		tool, err := NewOpsBoard(path, "severity=page")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := tool.List(t.Context(), time.Time{}); err == nil {
			t.Errorf("%s: 알림 %d개", name, len(got))
		}
	}
	if _, err := os.Stat(absent); !os.IsNotExist(err) {
		t.Errorf("없는 저장소를 만듦: %v", err)
	}
	for _, bad := range []string{"", "severity", "=page", "severity="} {
		if _, err := NewOpsBoard(b.path, bad); err == nil {
			t.Errorf("매처 %q를 받음", bad)
		}
	}
}
