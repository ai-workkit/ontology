//go:build integration

package search_test

import (
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"ontology/search"
)

// 지연은 반영하지 않은 첫 변경부터 잼. 엔진이 거부해 미룬 행도 셈.
func testLag(e env) {
	reader := sdkmetric.NewManualReader()
	if err := search.Measure(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), e.derive); err != nil {
		e.Fatal(err)
	}
	lag := func(what string, from, to float64) {
		e.Helper()
		var data metricdata.ResourceMetrics
		if err := reader.Collect(e.Context(), &data); err != nil {
			e.Fatal(err)
		}
		m := data.ScopeMetrics[0].Metrics[0]
		if got := m.Data.(metricdata.Gauge[float64]).DataPoints[0].Value; m.Name != "ontology_index_lag_seconds" || got < from || got > to {
			e.Errorf("%s: %s %f, 기대값 %f~%f", what, m.Name, got, from, to)
		}
	}
	lag("빈 아웃박스", 0, 0)
	e.put("doc:1", "먼저")
	e.put("doc:2", "나중")
	e.exec("UPDATE search_outbox SET queued_at = clock_timestamp() - interval '20 minutes' WHERE object_id = 'doc:1'")
	lag("20분 밀림", 1200, 1230)
	e.put("doc:1", "다시 바뀜")
	lag("그 사이 또 바뀜", 1200, 1230)
	e.exec("UPDATE search_outbox SET attempts = 5, due_at = 'infinity' WHERE object_id = 'doc:1'")
	e.index(1)
	lag("거부되어 미룬 행", 1200, 1230)
	e.exec("UPDATE search_outbox SET due_at = clock_timestamp()")
	e.index(1)
	lag("모두 반영함", 0, 0)
	e.put("doc:3", "앞선 시계")
	e.exec("UPDATE search_outbox SET queued_at = clock_timestamp() + interval '1 minute'")
	lag("앞선 시계", 0, 0)
}
