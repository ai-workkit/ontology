package api

import (
	"cmp"
	"context"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// slowAfter를 넘긴 응답은 가용성 목표에서 실패로 셈(architecture.md 「가용성 목표」).
const slowAfter = 10 * time.Second

// statusGone은 부른 쪽이 응답을 받기 전에 끊은 요청. 서버의 실패로 세지 않음.
const statusGone = 499

// Measure는 next의 /v1/ 요청마다 가용성 목표의 성공과 실패를 세고, 걸린 시간을 경로와 상태로 나눠 셈. 상태 확인과 없는 경로는 세지 않음.
// 가용성 목표가 질의와 제안을 따로 정하므로 api 속성으로 나눔. 경보가 보는 값은 docs/design/alerts.md에 있음.
func Measure(next http.Handler, meters metric.MeterProvider) (http.Handler, error) {
	took, err := meters.Meter("ontology/api").Float64Histogram("ontology_api_request_duration_seconds", metric.WithUnit("s"),
		metric.WithDescription("요청을 받아 응답을 끝낼 때까지"),
		metric.WithExplicitBucketBoundaries(0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30))
	if err != nil {
		return nil, err
	}
	requests, err := meters.Meter("ontology/api").Int64Counter("ontology_api_requests_total",
		metric.WithDescription("가용성 목표로 센 요청. failed는 5xx와 10초 초과"))
	if err != nil {
		return nil, err
	}
	// 걸린 시간의 시계열은 그 상태가 처음 나올 때 생겨 첫 실패들이 증가로 잡히지 않음. 이쪽은 0에서 시작함
	for _, kind := range []string{"query", "proposals"} {
		requests.Add(context.Background(), 0, counted(kind, "ok"))
		requests.Add(context.Background(), 0, counted(kind, "failed"))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, began := &status{ResponseWriter: w, code: http.StatusInternalServerError}, time.Now() // panic이면 500으로 셈
		defer func() {
			_, path, _ := strings.Cut(r.Pattern, " ") // ServeMux가 고른 경로
			if !strings.HasPrefix(path, "/v1/") {
				return
			}
			kind := "query"
			if strings.HasPrefix(path, "/v1/proposals") {
				kind = "proposals"
			}
			if seen.code >= http.StatusInternalServerError && r.Context().Err() == context.Canceled {
				seen.code = statusGone
			}
			ctx, spent := context.WithoutCancel(r.Context()), time.Since(began)
			result := "ok"
			if seen.code >= http.StatusInternalServerError || spent > slowAfter {
				result = "failed"
			}
			requests.Add(ctx, 1, counted(kind, result))
			took.Record(ctx, spent.Seconds(), metric.WithAttributes(
				attribute.String("api", kind), attribute.Int("code", seen.code), attribute.String("route", r.Pattern)))
		}()
		next.ServeHTTP(seen, r)
		seen.code = cmp.Or(seen.sent, http.StatusOK)
	}), nil
}

func counted(kind, result string) metric.MeasurementOption {
	return metric.WithAttributes(attribute.String("api", kind), attribute.String("result", result))
}

// status는 처음 보낸 상태를 기억함.
type status struct {
	http.ResponseWriter
	sent, code int
}

func (s *status) WriteHeader(code int) {
	s.sent = cmp.Or(s.sent, code)
	s.ResponseWriter.WriteHeader(code)
}

func (s *status) Write(data []byte) (int, error) {
	s.sent = cmp.Or(s.sent, http.StatusOK)
	return s.ResponseWriter.Write(data)
}
