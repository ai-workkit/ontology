//go:build integration

package endpoint

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ontology/internal/pgtest"

	"github.com/ai-workkit/ops-board/sketch"
)

const callsOf = `SELECT concat_ws(' ', replace(from_id, 'endpoint:', ''), '>', replace(to_id, 'endpoint:', ''), source_version, props->>'calls_per_h', props->>'p50_ms') FROM link_calls ORDER BY from_id, to_id`

func (db database) calls(t *testing.T, text string) (CallReport, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "endpoint-calls.v1.20261221T040000Z.jsonl"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return SyncCalls(t.Context(), dir, db.objects)
}

// synced의 want는 바뀐 짝, 지운 짝, 남긴 짝의 수.
func (db database) synced(t *testing.T, text string, want ...int) {
	t.Helper()
	got, err := db.calls(t, text)
	if err != nil || got.Changed != want[0] || got.Removed != want[1] || got.Waiting != want[2] {
		t.Errorf("결과 %+v, %v. 기대값 %v", got, err, want)
	}
}

// callsFile은 [to-hours시간, to)를 담고 to에서 10분 뒤에 만든 파일. idle은 마지막부터 받은 span이 없는 창의 수.
func callsFile(t *testing.T, to time.Time, hours, idle int, calls ...call) string {
	t.Helper()
	accuracy, rows, zero, one := 0.01, len(calls), int64(0), int64(1)
	h := callHeaderLine{Type: "header", Schema: "ops-board.endpoint_calls.v1", AsOf: to.Add(10 * time.Minute), From: to.Add(-time.Duration(hours) * time.Hour), To: to,
		RelativeAccuracy: &accuracy, CountBasis: "matched_server_spans", DurationBasis: "client_span", Rows: &rows}
	for start := h.From; start.Before(to); start = start.Add(time.Hour) {
		matched, outside := int64(0), &one
		if !start.Before(to.Add(-time.Duration(idle) * time.Hour)) {
			outside = &zero
		}
		for _, c := range calls {
			if c.Start.Equal(start) {
				matched += c.Count
			}
		}
		received := matched + *outside
		h.Windows = append(h.Windows, callHourLine{start, start.Add(time.Hour), &received, &matched, outside, &zero, &zero, &zero, &zero, &zero, &zero, &zero, &zero, &zero})
	}
	var out bytes.Buffer
	write := func(line any) {
		if err := json.MarshalWrite(&out, line); err != nil {
			t.Fatal(err)
		}
		out.WriteByte('\n')
	}
	write(h)
	for _, c := range calls {
		write(callLine{"call", endLine(c.Caller), endLine(c.Callee), c.Start, c.Start.Add(time.Hour), c.Revision, c.Count, &c.P50})
	}
	return out.String()
}

func called(from, to string, start time.Time, revision, count int64) call {
	key := func(service string) sketch.Key { return sketch.Key{Service: service, Method: "GET", Route: "/"} }
	return call{key(from), key(to), start, revision, count, 5}
}

// read는 endpoint 명령이 to까지 hours시간을 읽은 것으로 만듦.
func (db database) read(t *testing.T, to time.Time, hours int) {
	t.Helper()
	if _, err := db.run(t, file(t, to, hours)); err != nil && !errors.Is(err, ErrGap) {
		t.Fatal(err)
	}
}

func testCallsGolden(t *testing.T, db database) {
	for _, changed := range []int{3, 0} {
		got, err := db.calls(t, goldenCalls(t))
		if want := (CallReport{AsOf: hour(4).Add(10 * time.Minute), Incomplete: 3, Calls: 3, Changed: changed}); err != nil || got != want {
			t.Errorf("결과 %+v, %v. 기대값 %+v", got, err, want)
		}
	}
	wantRows(t, callsOf,
		"catalog/GET /items/{id} > catalog/GET /items/{id} 2026-12-21T04:00:00.000000000Z 1 347.285",
		"gateway/GET /checkout > orders/POST /orders 2026-12-21T02:00:00.000000001Z 2 120.315",
		"orders/POST /orders > catalog/GET /items/{id} 2026-12-21T02:00:00.000000000Z 1 30.267")
	wantRows(t, "SELECT count(*) FROM link_calls_history", "0")
}

func testCallsRevision(t *testing.T, db database) {
	db.synced(t, callsFile(t, hour(4), 3, 0, called("a", "b", hour(1), 1, 9), called("a", "b", hour(3), 1, 2)), 1, 0, 0) // 마지막 창의 값
	want := func(version, count string) {
		t.Helper()
		wantRows(t, callsOf, "a/GET / > b/GET / "+version+" "+count+" 5")
	}
	want("2026-12-21T04:00:00.000000000Z", "2")
	db.synced(t, callsFile(t, hour(4), 3, 0, called("a", "b", hour(3), 2, 3)), 1, 0, 0)
	want("2026-12-21T04:00:00.000000001Z", "3")
	db.synced(t, callsFile(t, hour(4), 3, 0, called("a", "b", hour(3), 1, 2)), 0, 0, 0) // 작은 revision
	db.synced(t, callsFile(t, hour(3), 2, 0, called("a", "b", hour(1), 7, 9)), 0, 0, 0) // 옛 파일
	want("2026-12-21T04:00:00.000000001Z", "3")
	db.synced(t, callsFile(t, hour(5), 1, 0), 0, 0, 0) // 한 시간 줄이 없어도 남김
	want("2026-12-21T04:00:00.000000001Z", "3")
}

func testCallsExpired(t *testing.T, db database) {
	first := hour(0).AddDate(0, 0, -20) // 2026-12-01
	later := first.Add(fortnight * time.Hour)
	db.synced(t, callsFile(t, first.Add(time.Hour), 1, 0, called("old", "b", first, 3, 1), called("a", "b", first, 1, 1)), 2, 0, 0)
	both := []string{"a/GET / > b/GET / 2026-12-01T01:00:00.000000000Z 1 5", "old/GET / > b/GET / 2026-12-01T01:00:00.000000002Z 1 5"}

	db.read(t, later, fortnight)
	db.synced(t, callsFile(t, later, 48, 0), 0, 0, 0) // 마지막 호출이 아직 14일 안에 있음
	wantRows(t, callsOf, both...)

	end := later.Add(time.Hour)
	again := callsFile(t, end, 48, 0, called("a", "b", later, 1, 4))
	db.synced(t, callsFile(t, end, 48, 1), 0, 0, 0) // 마지막 창에 받은 span이 없으면 시간이 지난 것으로 보지 않음
	pgtest.Run(t, pgtest.As("", "-c", "DELETE FROM endpoint_hour WHERE window_start = '2026-12-05T00:00:00Z'"))
	db.synced(t, again, 1, 0, 1) // 읽지 않은 시간이 있음
	db.read(t, end, fortnight)
	db.synced(t, callsFile(t, first.Add(2*time.Hour), 2, 0), 0, 0, 0) // 옛 파일은 지우지 않음
	db.synced(t, again, 0, 1, 0)
	wantRows(t, callsOf, "a/GET / > b/GET / 2026-12-15T01:00:00.000000000Z 4 5")
}

func testCallsRefused(t *testing.T, db database) {
	now := time.Now().UTC().Truncate(time.Hour)
	for name, c := range map[string]struct{ text, want string }{
		"받은 span이 없음": {callsFile(t, hour(4), 48, 48), ErrNoSpans.Error()},
		"앞선 시계":       {callsFile(t, now.Add(2*time.Hour), 1, 0, called("a", "b", now.Add(time.Hour), 1, 1)), "DB의 시각보다 늦음"},
		"깨진 파일":       {"{}", ErrFormat.Error()},
	} {
		if _, err := db.calls(t, c.text); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, 기대값 %q", name, err, c.want)
		}
	}
	wantRows(t, callsOf, "")
	raw := called("a", "b", hour(3), 1, 1)
	raw.Callee.Route = "/orders/12345"
	if got, err := db.calls(t, callsFile(t, hour(4), 1, 0, raw, called("a", "c", hour(3), 1, 1))); !errors.Is(err, ErrRawRoute) || got.Changed != 1 {
		t.Errorf("원시 경로: %+v, %v", got, err)
	}
	wantRows(t, callsOf, "a/GET / > c/GET / 2026-12-21T04:00:00.000000000Z 1 5")
	if _, err := SyncCalls(t.Context(), t.TempDir(), db.objects); err == nil || !strings.Contains(err.Error(), "endpoint-calls.v1.*.jsonl이 없음") {
		t.Errorf("파일이 없을 때의 오류 %v", err)
	}
}
