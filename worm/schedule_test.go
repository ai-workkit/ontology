//go:build integration

package worm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	temporalclient "go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"ontology/actionlog"
)

// testSchedule은 실제 Temporal의 예약으로 내보냄.
func testSchedule(t *testing.T) {
	server, err := testsuite.StartDevServer(t.Context(), testsuite.DevServerOptions{
		CachedDownload: testsuite.CachedDownload{Version: "v1.11.0"}, LogLevel: "error",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Stop(); err != nil {
			t.Error(err)
		}
	})
	a, owner := newArchive(t), fresh(t)
	must(t, connect(t, api), proposal("1"))
	missing := true // 첫 시도는 없는 버킷으로 보냄
	var printed bytes.Buffer
	d := newDaily(t, server.Client(), "export", func(ctx context.Context, out io.Writer) (int, error) {
		to := a
		if missing {
			to.Bucket, missing = "no-such-bucket", false
		}
		conn := connect(t, exporter)
		report, err := to.Export(ctx, conn, time.Now())
		for _, b := range report.Breaks {
			_, _ = fmt.Fprintln(out, b.Code)
		}
		return len(report.Breaks), err
	}, &printed)
	d.expect(map[string]int64{"ok": 0, "broken": 0, "failed": 0})

	// 처음 만든 예약은 바로 한 번 내보냄. 실패한 시도도 지표에 남고 같은 실행이 다시 시도함
	d.ensure()
	d.finished(1, "")
	d.expect(map[string]int64{"ok": 1, "broken": 0, "failed": 1})
	expectDates(t, a, 0)

	// 같은 날 다시 돌려도 덤프는 하나임
	d.ensure()
	d.trigger()
	d.finished(2, "")
	d.expect(map[string]int64{"ok": 2, "broken": 0, "failed": 1})
	expectDates(t, a, 0)
	if _, extra, err := a.list(t.Context()); err != nil || len(extra) > 0 {
		t.Errorf("덤프가 아닌 것 %v, %v", extra, err)
	}
	verify(t, a, day(0))

	// 어긋남은 다시 시도하지 않고 실행을 실패로 끝냄. 목록은 워커의 출력에만 있음
	must(t, owner, "TRUNCATE action_log, action_log_head", "INSERT INTO action_log_head (seq, hash) VALUES (0, decode(repeat('00', 32), 'hex'))")
	b := newDaily(t, server.Client(), "verify-export", func(ctx context.Context, out io.Writer) (int, error) {
		report, err := a.Verify(ctx, day(3), func([]actionlog.Row) error { return nil })
		for _, b := range report.Breaks {
			_, _ = fmt.Fprintln(out, b.Code)
		}
		return len(report.Breaks), err
	}, &printed)
	b.ensure()
	b.trigger()
	b.finished(1, "어긋남 1개")
	b.expect(map[string]int64{"ok": 0, "broken": 1, "failed": 0})
	if printed.String() != "dump_stale\n" {
		t.Errorf("워커의 출력 %q", &printed)
	}

	for d, hour := range map[*daily]int{d: 19, b: 21} {
		about, err := d.handle().Describe(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if next := about.Info.NextActionTimes; len(next) < 2 || next[0].UTC().Hour() != hour || next[1].Sub(next[0]) != 24*time.Hour {
			t.Errorf("%s의 다음 실행 %v, 원함 매일 %d시 UTC", d.job.Name, next, hour)
		}
	}
}

// daily는 일 하나의 워커와 예약.
type daily struct {
	*testing.T
	c      temporalclient.Client
	job    Job
	reader *sdkmetric.ManualReader
}

func newDaily(t *testing.T, c temporalclient.Client, name string, run func(context.Context, io.Writer) (int, error), out io.Writer) *daily {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	job := Job{Name: name, Run: run}
	w, err := NewWorker(t.Context(), c, job, out, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Stop)
	return &daily{t, c, job, reader}
}

func (d *daily) ensure() {
	d.Helper()
	if err := EnsureSchedule(d.Context(), d.c, temporalclient.DefaultNamespace, d.job); err != nil {
		d.Fatal(err)
	}
}

func (d *daily) handle() temporalclient.ScheduleHandle {
	return d.c.ScheduleClient().GetHandle(d.Context(), scheduleID(d.job))
}

func (d *daily) trigger() {
	d.Helper()
	if err := d.handle().Trigger(d.Context(), temporalclient.ScheduleTriggerOptions{}); err != nil {
		d.Fatal(err)
	}
}

// finished는 n번째 실행이 끝나기를 기다림. failure가 비면 성공해야 함.
func (d *daily) finished(n int, failure string) {
	d.Helper()
	ctx, cancel := context.WithTimeout(d.Context(), 30*time.Second)
	defer cancel()
	for ; ; time.Sleep(100 * time.Millisecond) {
		about, err := d.handle().Describe(ctx)
		if err != nil {
			d.Fatal(err)
		}
		actions := about.Info.RecentActions
		if len(actions) < n {
			continue
		}
		slices.SortFunc(actions, func(a, b temporalclient.ScheduleActionResult) int { return a.ActualTime.Compare(b.ActualTime) })
		err = d.c.GetWorkflow(ctx, actions[n-1].StartWorkflowResult.WorkflowID, "").Get(ctx, nil)
		var app *temporal.ApplicationError
		switch {
		case failure == "" && err != nil:
			d.Fatalf("%d번째 실행 %v", n, err)
		case failure != "" && (!errors.As(err, &app) || !strings.Contains(app.Error(), failure)):
			d.Fatalf("%d번째 실행의 오류 %v, 원함 %q", n, err, failure)
		}
		return
	}
}

func (d *daily) expect(want map[string]int64) {
	d.Helper()
	var data metricdata.ResourceMetrics
	if err := d.reader.Collect(d.Context(), &data); err != nil {
		d.Fatal(err)
	}
	got := map[string]int64{}
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				task, _ := p.Attributes.Value("task")
				result, _ := p.Attributes.Value(attribute.Key("result"))
				if m.Name != "ontology_action_log_runs_total" || task.AsString() != d.job.Name {
					d.Errorf("모르는 지표 %s %v", m.Name, p.Attributes)
				}
				got[result.AsString()] = p.Value
			}
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		d.Errorf("%s의 지표 %v, 원함 %v", d.job.Name, got, want)
	}
}
