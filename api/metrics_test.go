package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestMeasure(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mux := http.NewServeMux()
	answer := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	mux.Handle("POST /v1/query", answer(http.StatusServiceUnavailable))
	mux.HandleFunc("GET /v1/queries/{name}", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) })
	mux.Handle("GET /v1/proposals/{id}", answer(http.StatusNotFound))
	mux.HandleFunc("POST /v1/proposals", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	mux.Handle("GET /healthz", answer(http.StatusOK))
	handler, err := Measure(mux, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	send := func(ctx context.Context, method, path string) (code int) {
		defer func() { _ = recover() }()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, path, nil))
		return w.Code
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if code := send(t.Context(), "POST", "/v1/query"); code != http.StatusServiceUnavailable {
		t.Errorf("감싼 뒤의 응답 %d", code)
	}
	send(gone, "POST", "/v1/query") // 부른 쪽이 먼저 끊음
	send(t.Context(), "GET", "/v1/queries/impact")
	send(t.Context(), "GET", "/v1/queries/owner-suggest")
	send(t.Context(), "GET", "/v1/proposals/p-1")
	send(t.Context(), "POST", "/v1/proposals")
	send(t.Context(), "GET", "/healthz")
	send(t.Context(), "GET", "/v1/nothing")

	var data metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &data); err != nil {
		t.Fatal(err)
	}
	metrics := map[string]metricdata.Aggregation{}
	for _, m := range data.ScopeMetrics[0].Metrics {
		metrics[m.Name] = m.Data
	}
	counts := map[string]int64{}
	for _, p := range metrics["ontology_api_requests_total"].(metricdata.Sum[int64]).DataPoints {
		kind, _ := p.Attributes.Value("api")
		result, _ := p.Attributes.Value("result")
		counts[kind.AsString()+" "+result.AsString()] = p.Value
	}
	if want := map[string]int64{"query ok": 3, "query failed": 1, "proposals ok": 1, "proposals failed": 1}; !maps.Equal(counts, want) {
		t.Errorf("가용성 %v, 기대값 %v", counts, want)
	}
	var got []string
	for _, p := range metrics["ontology_api_request_duration_seconds"].(metricdata.Histogram[float64]).DataPoints {
		var of []string
		for _, a := range p.Attributes.ToSlice() {
			of = append(of, a.Value.String())
		}
		got = append(got, fmt.Sprint(strings.Join(of, " "), " ", p.Count))
	}
	slices.Sort(got)
	want := []string{"proposals 404 GET /v1/proposals/{id} 1", "proposals 500 POST /v1/proposals 1", "query 200 GET /v1/queries/{name} 2", "query 499 POST /v1/query 1", "query 503 POST /v1/query 1"}
	if !slices.Equal(got, want) {
		t.Errorf("걸린 시간 %q\n기대값 %q", got, want)
	}
}

// 첫 실패도 증가로 잡히도록 요청을 받기 전부터 0이 있고, 10초를 넘긴 200은 실패로 셈.
func TestMeasureSlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		mux := http.NewServeMux()
		mux.HandleFunc("GET /v1/queries/{name}", func(_ http.ResponseWriter, r *http.Request) {
			spent, err := time.ParseDuration(r.PathValue("name"))
			if err != nil {
				t.Error(err)
			}
			time.Sleep(spent)
		})
		handler, err := Measure(mux, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"", "10s ok", "10001ms failed"} {
			spent, _, _ := strings.Cut(want, " ")
			if spent != "" {
				handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/queries/"+spent, nil))
			}
			var data metricdata.ResourceMetrics
			if err := reader.Collect(t.Context(), &data); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range data.ScopeMetrics[0].Metrics {
				if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
					if len(sum.DataPoints) != 4 {
						t.Errorf("시계열 %d개, 기대값 4개", len(sum.DataPoints))
					}
					for _, p := range sum.DataPoints {
						if result, _ := p.Attributes.Value("result"); p.Value > 0 {
							got = append(got, result.AsString())
						}
					}
				}
			}
			slices.Sort(got)
			if s := map[string]string{"": "", "10s ok": "ok", "10001ms failed": "failed ok"}[want]; strings.Join(got, " ") != s {
				t.Errorf("%q 뒤의 결과 %v, 기대값 %q", want, got, s)
			}
		}
	})
}
