package worm

import (
	"context"
	"fmt"
	"io"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.temporal.io/sdk/activity"
	temporalclient "go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"ontology/collect/schedule"
)

// Job은 날마다 한 번 하는 일. 필요한 DB 역할과 버킷의 권한이 일마다 달라 예약과 task queue도 따로임.
type Job struct {
	Name string // export, backup, verify-export
	// Run은 결과를 out에 적고 어긋난 수를 돌려줌. 오류는 하지 못했다는 뜻임. 같은 날 다시 불러도 됨
	Run func(ctx context.Context, out io.Writer) (breaks int, err error)
}

// hours는 일마다 시작하는 시각(UTC). 검사가 그날의 덤프를 봄.
var hours = map[string]int32{"export": 19, "backup": 20, "verify-export": 21}

func scheduleID(job Job) string { return "ontology-action-log-" + job.Name }

// NewWorker는 job을 받는 워커를 만듦. 시도마다 결과를 지표로 셈.
func NewWorker(ctx context.Context, c temporalclient.Client, job Job, out io.Writer, meters metric.MeterProvider) (worker.Worker, error) {
	runs, err := meters.Meter("ontology/worm").Int64Counter("ontology_action_log_runs_total",
		metric.WithDescription("끝난 액션 기록 작업의 시도. ok는 어긋남 없음, broken은 어긋남 있음, failed는 하지 못함"))
	if err != nil {
		return nil, err
	}
	count := func(ctx context.Context, n int64, result string) {
		runs.Add(ctx, n, metric.WithAttributes(attribute.String("task", job.Name), attribute.String("result", result)))
	}
	// 첫 실패도 증가로 잡히게 0에서 시작함
	for _, result := range []string{"ok", "broken", "failed"} {
		count(ctx, 0, result)
	}
	w := worker.New(c, scheduleID(job), worker.Options{})
	w.RegisterWorkflowWithOptions(once, workflow.RegisterOptions{Name: "daily"})
	w.RegisterActivityWithOptions(func(ctx context.Context) error {
		breaks, err := job.Run(ctx, out)
		done := context.WithoutCancel(ctx)
		switch {
		case err != nil:
			count(done, 1, "failed")
			return err
		case breaks > 0:
			count(done, 1, "broken")
			return temporal.NewNonRetryableApplicationError(fmt.Sprintf("어긋남 %d개. 목록은 워커의 출력에 있음", breaks), "broken", nil)
		}
		count(done, 1, "ok")
		return nil
	}, activity.RegisterOptions{Name: "run"})
	return w, nil
}

// once는 일을 한 번 함. 하지 못하면 다음 예약 전까지 다시 시도하고, 어긋남은 다시 해도 같아 바로 실패함.
func once(ctx workflow.Context) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout:    time.Hour,
		ScheduleToCloseTimeout: 20 * time.Hour,
		RetryPolicy:            &temporal.RetryPolicy{MaximumInterval: 15 * time.Minute},
	})
	return workflow.ExecuteActivity(ctx, "run").Get(ctx, nil)
}

// EnsureSchedule은 매일의 예약을 만듦. 이미 있으면 시각과 실행할 것이 지금 코드와 다를 때만 맞춤. namespace는 c가 접속한 네임스페이스.
func EnsureSchedule(ctx context.Context, c temporalclient.Client, namespace string, job Job) error {
	return schedule.Ensure(ctx, c, namespace, schedule.Definition{
		ID: scheduleID(job), Spec: schedule.Daily(hours[job.Name]), Workflow: "daily", TaskQueue: scheduleID(job),
		CatchupWindow:      24 * time.Hour,
		TriggerImmediately: job.Name == "export", // 첫 검사가 덤프가 없다고 하지 않게 함
	})
}
