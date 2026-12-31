package core

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// 실패한 시도도 셈. 계속 실패하는 객체의 지연이 드러남.
func TestLag(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	m, err := newMeasures(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	alert := Ref{"Alert", "alert:1"}
	m.reflected(t.Context(), "alert", alert, now.Add(-90*time.Second), now, nil)
	m.reflected(t.Context(), "alert", alert, now.Add(-20*time.Minute), now, errors.New("503"))
	m.reflected(t.Context(), "alert", alert, now.Add(time.Second), now, &RetryAfterError{time.Second, errors.New("많음")}) // 시계가 어긋남
	m.reflected(t.Context(), "alert", alert, now.Add(-time.Hour), now, fmt.Errorf("값: %w", ErrInvalid))                  // 다시 해도 쓰지 못해 건너뜀
	m.reflected(t.Context(), "alert", alert, time.Time{}, now, nil)                                                      // 이전 버전이 남긴 자리

	var data metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &data); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range data.ScopeMetrics[0].Metrics[0].Data.(metricdata.Histogram[float64]).DataPoints {
		result, _ := p.Attributes.Value("result")
		got = append(got, fmt.Sprint(result.AsString(), " ", p.Count, " ", p.Sum))
		for _, at := range []float64{60, 120, 180, 360, 900} { // 목표와 경보 규칙이 보는 경계
			if !strings.Contains(fmt.Sprint(p.Bounds)+" ", fmt.Sprintf(" %v ", at)) {
				t.Errorf("경계 %v에 %v초가 없음", p.Bounds, at)
			}
		}
	}
	if s := strings.Join(got, ", "); s != "ok 1 90, retry 2 1200" && s != "retry 2 1200, ok 1 90" {
		t.Errorf("반영 지연 %s", s)
	}
}
