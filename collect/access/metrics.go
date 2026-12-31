package access

import (
	"context"

	"go.opentelemetry.io/otel/metric"

	"ontology/collect/core"
)

// Measure는 1시간 넘게 맞추지 못한 저장소의 수를 지표로 냄. 예약이 멈춰도 늘도록 보낼 때마다 DB에서 셈.
func Measure(meters metric.MeterProvider, db core.DB) error {
	_, err := meters.Meter("ontology/collect/access").Int64ObservableGauge("ontology_access_stale_repos",
		metric.WithDescription("접근 목록을 1시간 넘게 맞추지 못한 저장소"),
		metric.WithInt64Callback(func(ctx context.Context, o metric.Int64Observer) error {
			stale, err := postgres{db}.stale(ctx)
			if err == nil {
				o.Observe(stale)
			}
			return err
		}))
	return err
}
