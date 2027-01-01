package endpoint

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/ai-workkit/ops-board/sketch"
)

func goldenCalls(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/endpoint-calls.v1.golden.jsonl") // ops-board의 export/testdata에 있는 것
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// 01시와 03시 창은 빠진 호출이 있고 02시 창은 받은 span이 없음.
func TestDecodeCalls_Golden(t *testing.T) {
	gateway, orders, items := sketch.Key{Service: "gateway", Method: "GET", Route: "/checkout"}, sketch.Key{Service: "orders", Method: "POST", Route: "/orders"}, sketch.Key{Service: "catalog", Method: "GET", Route: "/items/{id}"}
	want := callExport{AsOf: hour(4).Add(10 * 60e9), Until: hour(4), Incomplete: 3, Calls: []call{
		{items, items, hour(3), 1, 1, 347.285}, {gateway, orders, hour(1), 2, 2, 120.315}, {orders, items, hour(1), 1, 1, 30.267},
	}}
	if got, err := decodeCalls(strings.NewReader(goldenCalls(t))); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v\n기대값 %+v", got, err, want)
	}
}

func TestDecodeCalls_RawRoute(t *testing.T) {
	for _, route := range []string{`"route":"/checkout"`, `"route":"/items/{id}"`} {
		got, err := decodeCalls(strings.NewReader(strings.Replace(goldenCalls(t), route, `"route":"/items/12345"`, 1)))
		if err != nil || got.RawRoutes != 1 || len(got.Calls) != 2 {
			t.Errorf("%s: %+v, %v", route, got, err)
		}
	}
}

// 창마다 어느 칸이 완전하지 않음을 뜻하는지는 ops-board의 표와 같음.
func TestCallHour_Incomplete(t *testing.T) {
	zero, one := int64(0), int64(1)
	full := callHourLine{Received: &one, Matched: &zero, NoParent: &zero, Pending: &zero, UnmatchedClient: &zero, UnmatchedCaller: &zero, ParentNotClient: &zero,
		CallerNotServer: &zero, RejectedCallee: &zero, RejectedCaller: &zero, RejectedChain: &zero, DroppedLimit: &zero}
	for field, want := range map[string]bool{"Matched": false, "NoParent": false, "ParentNotClient": false, "CallerNotServer": false, "Pending": true, "UnmatchedClient": true,
		"UnmatchedCaller": true, "RejectedCallee": true, "RejectedCaller": true, "RejectedChain": true, "DroppedLimit": true} {
		w := full
		reflect.ValueOf(&w).Elem().FieldByName(field).Set(reflect.ValueOf(&one))
		if !w.valid() || w.incomplete() != want {
			t.Errorf("%s: 맞음 %v, 빠짐 %v, 기대값 %v", field, w.valid(), w.incomplete(), want)
		}
	}
	full.Received = &zero
	if !full.valid() || !full.incomplete() {
		t.Error("받은 span이 없는 창을 완전하다고 봄")
	}
}

func TestDecodeCalls_Rejects(t *testing.T) {
	text := goldenCalls(t)
	lines := strings.SplitAfter(text, "\n")
	for name, c := range map[string]struct{ old, new, want string }{
		"모르는 스키마":         {"endpoint_calls.v1", "endpoint_calls.v2", "1번째 줄: 머리글"},
		"다르게 센 호출 수":      {"matched_server_spans", "sampled", "1번째 줄: 머리글"},
		"다르게 잰 시간":        {"client_span", "server_span", "1번째 줄: 머리글"},
		"끝나기 전에 내보낸 창":    {`"as_of":"2026-12-21T04`, `"as_of":"2026-12-21T03`, "1번째 줄: 머리글"},
		"빠진 rows":         {`"rows":3,`, "", "1번째 줄: 머리글"},
		"빠진 정확도":          {`"relative_accuracy":0.01,`, "", "1번째 줄: 머리글"},
		"머리글의 모르는 필드":     {`"rows":3`, `"rows":3,"extra":1`, "1번째 줄: /extra"},
		"빠진 건수":           {`"pending":0,`, "", "창의 건수가"},
		"null인 건수":        {`"no_parent":4`, `"no_parent":null`, "창의 건수가"},
		"음수 건수":           {`"no_parent":4,"pending":0`, `"no_parent":5,"pending":-1`, "창의 건수가"},
		"합이 다른 머리글":       {`"received_spans":13`, `"received_spans":14`, "창의 건수가"},
		"빠진 받은 수":         {`"received_spans":13,`, "", "창의 건수가"},
		"이어지지 않는 창":       {`"from":"2026-12-21T01`, `"from":"2026-12-21T00`, "이어지지 않음"},
		"to보다 이른 마지막 창":   {`"to":"2026-12-21T04:00`, `"to":"2026-12-21T04:10`, "from에서 to까지"},
		"잘린 파일":           {lines[3], "", "호출 2줄, 머리글의 rows 3"},
		"중간에 잘린 줄":        {`"p50_ms":347.285}` + "\n", "", "4번째 줄"},
		"JSON이 아닌 끝":      {lines[3], lines[3] + "x", "5번째 줄: JSON이 아님"},
		"호출 줄의 모르는 필드":    {`"revision":2`, `"revision":2,"p99_ms":1`, "2번째 줄: /p99_ms"},
		"끝의 모르는 필드":       {`"route":"/checkout"`, `"route":"/checkout","host":"a"`, "2번째 줄: /caller/host"},
		"머리글에 없는 창":       {lines[1], strings.NewReplacer("T01:", "T04:", "T02:", "T05:").Replace(lines[1]), "2번째 줄: 머리글에 없는 창"},
		"한 시간이 아닌 창 줄":    {lines[1], strings.Replace(lines[1], "T02:", "T03:", 1), "2번째 줄: 머리글에 없는 창"},
		"두 번 나온 짝과 창":     {lines[2], lines[1], "3번째 줄: 앞에 나온"},
		"호출 줄이 아닌 줄":      {`"type":"call"`, `"type":"window"`, "2번째 줄: 빠졌거나"},
		"빠진 부르는 쪽":        {`"caller":{"service":"gateway","method":"GET","route":"/checkout"},`, "", "2번째 줄: 빠졌거나"},
		"빈 불리는 쪽의 메서드":    {`"callee":{"service":"orders","method":"POST"`, `"callee":{"service":"orders","method":""`, "2번째 줄: 빠졌거나"},
		"0인 revision":     {`"revision":2`, `"revision":0`, "2번째 줄: 빠졌거나"},
		"너무 큰 revision":   {`"revision":2`, `"revision":3600000000001`, "2번째 줄: 빠졌거나"},
		"호출이 0인 줄":        {`"call_count":2`, `"call_count":0`, "2번째 줄: 빠졌거나"},
		"null인 p50":       {`"p50_ms":120.315`, `"p50_ms":null`, "2번째 줄: 빠졌거나"},
		"음수 p50":          {`"p50_ms":120.315`, `"p50_ms":-1`, "2번째 줄: 빠졌거나"},
		"머리글과 합이 다른 호출 수": {`"call_count":2`, `"call_count":3`, "2026-12-21T01:00:00Z 창의 호출 수"},
	} {
		if !strings.Contains(text, c.old) {
			t.Fatalf("%s: 골든 파일에 %q가 없음", name, c.old)
		}
		got, err := decodeCalls(strings.NewReader(strings.Replace(text, c.old, c.new, 1)))
		if !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), c.want) || !reflect.DeepEqual(got, callExport{}) {
			t.Errorf("%s: 오류 %v, 기대값 %q. 읽은 것 %+v", name, err, c.want, got)
		}
		if err != nil && strings.Contains(err.Error(), "orders") {
			t.Errorf("%s: 오류에 파일의 값이 있음: %v", name, err)
		}
	}
}
