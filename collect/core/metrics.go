package core

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// measures는 수집의 지표. 경보가 보는 값은 docs/design/alerts.md에 있음.
type measures struct {
	lag   metric.Float64Histogram
	reads metric.Int64Counter
}

func newMeasures(meters metric.MeterProvider) (*measures, error) {
	meter := meters.Meter("ontology/collect/core")
	lag, err := meter.Float64Histogram("ontology_sync_lag_seconds", metric.WithUnit("s"),
		metric.WithDescription("관문이 이벤트를 받은 때부터 객체를 쓰거나 쓰지 못한 때까지"),
		metric.WithExplicitBucketBoundaries(5, 15, 30, 60, 120, 180, 360, 900, 1800, 3600, 10800))
	if err != nil {
		return nil, err
	}
	reads, err := meter.Int64Counter("ontology_inbox_reads_total", metric.WithDescription("수집기가 inbox를 읽은 횟수"))
	if err != nil {
		return nil, err
	}
	return &measures{lag, reads}, nil
}

// measureBacklog는 지표를 보낼 때마다 밀린 수를 DB에서 셈.
func measureBacklog(meters metric.MeterProvider, inbox *Inbox) error {
	_, err := meters.Meter("ontology/collect/core").Int64ObservableGauge("ontology_inbox_backlog", metric.WithDescription("소비자 커서 뒤에 남은 이벤트 수"),
		metric.WithInt64Callback(func(ctx context.Context, o metric.Int64Observer) error {
			left, err := inbox.Backlog(ctx)
			if err == nil {
				o.Observe(left)
			}
			return err
		}))
	return err
}

func ofSource(source string) metric.MeasurementOption {
	return metric.WithAttributes(attribute.String("source", source))
}

// start는 시계열을 0에서 시작함. 첫 읽기가 증가로 잡힘.
func (m *measures) start(ctx context.Context, source string) { m.reads.Add(ctx, 0, ofSource(source)) }

func (m *measures) read(ctx context.Context, source string) { m.reads.Add(ctx, 1, ofSource(source)) }

// reflected는 이벤트의 반영 지연을 셈. 실패한 시도도 세어 계속 실패하는 객체가 드러남. 건너뛴 객체는 세지 않음.
func (m *measures) reflected(ctx context.Context, source string, ref Ref, received, now time.Time, err error) {
	if received.IsZero() || errors.Is(err, ErrInvalid) {
		return
	}
	result := "ok"
	if err != nil {
		result = "retry"
	}
	m.lag.Record(ctx, max(0, now.Sub(received).Seconds()), ofSource(source),
		metric.WithAttributes(attribute.String("type", ref.Type), attribute.String("result", result)))
}
