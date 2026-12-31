package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	metricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"

	"ontology/search/searchtest"
)

func TestRun_Config(t *testing.T) {
	for _, c := range []struct {
		args          []string
		search, wants string
		code          int
	}{
		{[]string{"rebuild"}, "http://127.0.0.1:1", "indexer reindex", 2},
		{[]string{"reindex", "now"}, "http://127.0.0.1:1", "indexer reindex", 2},
		{nil, "", "OPENSEARCH_URL", 1},
		{nil, "http://127.0.0.1:1", "ONTOLOGY_DATABASE_URL", 1},
		{[]string{"reindex"}, "http://127.0.0.1:1", "ONTOLOGY_DATABASE_URL", 1},
	} {
		t.Setenv("OPENSEARCH_URL", c.search)
		t.Setenv("ONTOLOGY_DATABASE_URL", "")
		var stderr bytes.Buffer
		if code := run(t.Context(), c.args, &stderr); code != c.code || !strings.Contains(stderr.String(), c.wants) {
			t.Errorf("%q: 종료 코드 %d, %s", c.args, code, stderr.String())
		}
	}
}

// DB에 닿지 못하면 지연을 0으로 내지 않고 비움.
func TestIndex_NoLagWithoutDB(t *testing.T) {
	points := 0
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		var request metricspb.ExportMetricsServiceRequest
		if err != nil || proto.Unmarshal(data, &request) != nil {
			t.Error("지표를 읽지 못함")
			return
		}
		for _, resource := range request.ResourceMetrics {
			for _, scope := range resource.ScopeMetrics {
				for _, m := range scope.Metrics {
					points += len(m.GetGauge().GetDataPoints())
				}
			}
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "")
	db, err := pgxpool.New(t.Context(), "postgres://127.0.0.1:1/ontology?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var logged strings.Builder
	if err := index(t.Context(), db, &searchtest.Memory{}, slog.New(slog.NewTextHandler(&logged, nil))); err == nil {
		t.Error("DB에 닿지 못했는데 끝남")
	}
	if points != 0 || !strings.Contains(logged.String(), "색인 지연") {
		t.Errorf("지연의 값 %d개, 로그 %s", points, logged.String())
	}
}
