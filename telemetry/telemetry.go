// Package telemetry는 프로세스의 지표를 OTLP로 보냄. 지표의 이름과 경보는 docs/design/alerts.md에 있음.
package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
)

// Meters는 OTEL_EXPORTER_OTLP_*가 가리키는 곳으로 1분마다 지표를 보냄. service는 OTEL_SERVICE_NAME이 없을 때의 이름이고, flush는 남은 지표를 보내고 끝냄.
func Meters(ctx context.Context, service string, log *slog.Logger) (meters metric.MeterProvider, flush func(), err error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT") == "" {
		log.Warn("OTEL_EXPORTER_OTLP_ENDPOINT가 비어 있어 지표를 보내지 않음")
		return noop.NewMeterProvider(), func() {}, nil
	}
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { log.Error("지표를 보내지 못함", "error", err) }))
	exporter, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("지표 설정: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, nil, err
	}
	// 뒤의 것이 이김. OTEL_SERVICE_NAME과 OTEL_RESOURCE_ATTRIBUTES로 바꿀 수 있음
	about, err := resource.New(ctx, resource.WithTelemetrySDK(),
		resource.WithAttributes(attribute.String("service.name", service), attribute.String("service.instance.id", host)), resource.WithFromEnv())
	if err != nil {
		return nil, nil, fmt.Errorf("지표의 resource: %w", err)
	}
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithResource(about), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exporter)))
	return provider, func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := provider.Shutdown(closing); err != nil {
			log.Error("남은 지표를 보내지 못함", "error", err)
		}
	}, nil
}
