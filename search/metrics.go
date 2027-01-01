package search

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
)

// Measure는 반영하지 않은 가장 이른 변경의 나이를 지표로 냄. 색인기가 멈추거나 잠금을 기다려도 늘도록 보낼 때마다 DB에서 읽음.
func Measure(meters metric.MeterProvider, db *pgxpool.Pool) error {
	_, err := meters.Meter("ontology/search").Float64ObservableGauge("ontology_index_lag_seconds", metric.WithUnit("s"),
		metric.WithDescription("검색 색인에 반영하지 않은 가장 이른 변경부터 지금까지"),
		metric.WithFloat64Callback(func(ctx context.Context, o metric.Float64Observer) error {
			var lag float64 // 행이 없으면 greatest가 NULL을 버려 0
			if err := db.QueryRow(ctx, "SELECT greatest(extract(epoch FROM clock_timestamp() - min(queued_at)), 0)::float8 FROM search_outbox").Scan(&lag); err != nil {
				return fmt.Errorf("색인 지연: %w", err)
			}
			o.Observe(lag)
			return nil
		}))
	return err
}
