package endpoint

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/ai-workkit/ops-board/sketch"
)

// call은 부르는 엔드포인트와 불리는 엔드포인트의 짝 하나의 한 시간.
type call struct {
	Caller, Callee  sketch.Key
	Start           time.Time
	Revision, Count int64
	P50             float64 // 부르는 쪽이 기다린 시간. ms
}

// callExport는 호출 파일 하나.
type callExport struct {
	AsOf       time.Time
	Until      time.Time // span을 받은 마지막 창의 끝. 받은 창이 없으면 0
	Incomplete int       // 빠진 호출이 있는 창의 수. span을 받지 못한 창도 셈
	Calls      []call    // 짝마다 마지막 창 하나. 짝의 순서
	RawRoutes  int       // 라우트가 템플릿이 아니라 뺀 줄 수
}

// 쓰지 않는 필드와 포인터를 쓰는 까닭은 headerLine과 같음.
type callHeaderLine struct {
	Type             string         `json:"type"`
	Schema           string         `json:"schema"`
	AsOf             time.Time      `json:"as_of"`
	From             time.Time      `json:"from"`
	To               time.Time      `json:"to"`
	RelativeAccuracy *float64       `json:"relative_accuracy"`
	CountBasis       string         `json:"count_basis"`
	DurationBasis    string         `json:"duration_basis"`
	Rows             *int           `json:"rows"`
	Windows          []callHourLine `json:"windows"`
}

type callHourLine struct {
	Start           time.Time `json:"window_start"`
	End             time.Time `json:"window_end"`
	Received        *int64    `json:"received_spans"`
	Matched         *int64    `json:"matched_calls"`
	NoParent        *int64    `json:"no_parent"`
	Pending         *int64    `json:"pending"`
	UnmatchedClient *int64    `json:"unmatched_client"`
	UnmatchedCaller *int64    `json:"unmatched_caller"`
	ParentNotClient *int64    `json:"parent_not_client"`
	CallerNotServer *int64    `json:"caller_not_server"`
	RejectedCallee  *int64    `json:"rejected_callee"`
	RejectedCaller  *int64    `json:"rejected_caller"`
	RejectedChain   *int64    `json:"rejected_chain"`
	DroppedLimit    *int64    `json:"dropped_limit"`
}

// valid는 SERVER span 하나가 한 칸에만 들었는지까지 봄.
func (w callHourLine) valid() bool {
	var sum int64
	for _, count := range []*int64{w.Matched, w.NoParent, w.Pending, w.UnmatchedClient, w.UnmatchedCaller, w.ParentNotClient,
		w.CallerNotServer, w.RejectedCallee, w.RejectedCaller, w.RejectedChain, w.DroppedLimit} {
		if count == nil || *count < 0 {
			return false
		}
		sum += *count
	}
	return w.Received != nil && *w.Received == sum
}

// incomplete는 ops-board가 빠진 호출이 있다고 적은 칸이 0이 아닌지 봄. no_parent와 parent_not_client는 있는지 모르는 칸이라 세지 않음.
func (w callHourLine) incomplete() bool {
	return *w.Received == 0 || *w.Pending+*w.UnmatchedClient+*w.UnmatchedCaller+*w.RejectedCallee+*w.RejectedCaller+*w.RejectedChain+*w.DroppedLimit > 0
}

type endLine struct {
	Service string `json:"service"`
	Method  string `json:"method"`
	Route   string `json:"route"`
}

type callLine struct {
	Type     string    `json:"type"`
	Caller   endLine   `json:"caller"`
	Callee   endLine   `json:"callee"`
	Start    time.Time `json:"window_start"`
	End      time.Time `json:"window_end"`
	Revision int64     `json:"revision"`
	Count    int64     `json:"call_count"`
	P50      *float64  `json:"p50_ms"`
}

func (c callLine) valid() bool {
	return c.Type == "call" && c.Caller.Service != "" && c.Caller.Method != "" && c.Callee.Service != "" && c.Callee.Method != "" &&
		c.Revision >= 1 && c.Revision <= maxRevision && c.Count >= 1 && c.P50 != nil && *c.P50 >= 0
}

// decodeCalls의 오류에는 줄 번호와 필드 이름만 있음.
func decodeCalls(r io.Reader) (callExport, error) {
	lines := jsontext.NewDecoder(r)
	var h callHeaderLine
	if err := decodeLine(lines, 1, &h); err != nil {
		return callExport{}, err
	}
	if h.Type != "header" || h.Schema != "ops-board.endpoint_calls.v1" || h.CountBasis != "matched_server_spans" || h.DurationBasis != "client_span" ||
		h.AsOf.Before(h.To) || h.RelativeAccuracy == nil || h.Rows == nil {
		return callExport{}, fmt.Errorf("%w: 1번째 줄: 머리글", ErrFormat)
	}
	e := callExport{AsOf: h.AsOf}
	unseen := map[int64]int64{} // 창마다 아직 줄로 나오지 않은 호출 수
	next := h.From
	for _, w := range h.Windows {
		if !w.Start.Equal(next) || !w.Start.Equal(w.Start.Truncate(time.Hour)) || !w.End.Equal(w.Start.Add(time.Hour)) {
			return callExport{}, fmt.Errorf("%w: 1번째 줄: windows가 한 시간씩 이어지지 않음", ErrFormat)
		}
		if !w.valid() {
			return callExport{}, fmt.Errorf("%w: 1번째 줄: %s 창의 건수가 빠졌거나 합이 맞지 않음", ErrFormat, w.Start.UTC().Format(time.RFC3339))
		}
		if w.incomplete() {
			e.Incomplete++
		}
		if *w.Received > 0 {
			e.Until = w.End
		}
		unseen[w.Start.Unix()] = *w.Matched
		next = w.End
	}
	if len(unseen) == 0 || !next.Equal(h.To) {
		return callExport{}, fmt.Errorf("%w: 1번째 줄: windows가 from에서 to까지가 아님", ErrFormat)
	}

	type pair struct{ caller, callee sketch.Key }
	type pairHour struct {
		pair
		start int64
	}
	seen := map[pairHour]bool{}
	last := map[pair]call{}
	rows := 0
	for ; lines.PeekKind() != jsontext.KindInvalid; rows++ {
		var c callLine
		if err := decodeLine(lines, rows+2, &c); err != nil {
			return callExport{}, err
		}
		if !c.valid() {
			return callExport{}, fmt.Errorf("%w: %d번째 줄: 빠졌거나 범위 밖인 값", ErrFormat, rows+2)
		}
		start := c.Start.Unix()
		if _, ok := unseen[start]; !ok || !c.End.Equal(c.Start.Add(time.Hour)) {
			return callExport{}, fmt.Errorf("%w: %d번째 줄: 머리글에 없는 창", ErrFormat, rows+2)
		}
		ends := pair{sketch.Key(c.Caller), sketch.Key(c.Callee)}
		if seen[pairHour{ends, start}] {
			return callExport{}, fmt.Errorf("%w: %d번째 줄: 앞에 나온 짝과 창", ErrFormat, rows+2)
		}
		seen[pairHour{ends, start}] = true
		unseen[start] -= c.Count
		if sketch.CheckRoute(c.Caller.Route) != nil || sketch.CheckRoute(c.Callee.Route) != nil {
			e.RawRoutes++
			continue
		}
		if old, ok := last[ends]; !ok || old.Start.Before(c.Start) {
			last[ends] = call{ends.caller, ends.callee, c.Start, c.Revision, c.Count, *c.P50}
		}
	}
	if _, err := lines.ReadToken(); !errors.Is(err, io.EOF) {
		return callExport{}, fmt.Errorf("%w: %d번째 줄: JSON이 아님", ErrFormat, rows+2)
	}
	if rows != *h.Rows {
		return callExport{}, fmt.Errorf("%w: 호출 %d줄, 머리글의 rows %d", ErrFormat, rows, *h.Rows)
	}
	for _, w := range h.Windows {
		if unseen[w.Start.Unix()] != 0 {
			return callExport{}, fmt.Errorf("%w: %s 창의 호출 수가 머리글의 matched_calls와 다름", ErrFormat, w.Start.UTC().Format(time.RFC3339))
		}
	}
	for _, c := range last {
		e.Calls = append(e.Calls, c)
	}
	slices.SortFunc(e.Calls, func(a, b call) int { return strings.Compare(a.from()+"\n"+a.to(), b.from()+"\n"+b.to()) })
	return e, nil
}

func (c call) from() string { return ref(Window{Key: c.Caller}).ID }
func (c call) to() string   { return ref(Window{Key: c.Callee}).ID }
