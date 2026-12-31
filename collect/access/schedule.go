package access

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"ontology/collect/core"
	"ontology/collect/schedule"
)

// ID는 저장소의 접근 목록을 맞추는 예약의 이름.
const ID = "sync-access"

// 앞 실행이 읽은 직후에 거둔 권한도 every + finishIn 안에 반영됨. 1시간을 넘기면 안 됨.
const (
	every     = 30 * time.Minute
	attemptIn = 25 * time.Minute // 한 번의 시도. readFor에 표지 보충의 시간을 더함
	finishIn  = 28 * time.Minute // 재시도까지 모두
	silentFor = time.Minute      // 이만큼 heartbeat가 없으면 워커가 죽은 것으로 봄
	beatEvery = 15 * time.Second
)

// syncList는 접근 목록을 한 번 맞춤.
func syncList(ctx workflow.Context) (any, error) {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout:    attemptIn,
		ScheduleToCloseTimeout: finishIn,
		HeartbeatTimeout:       silentFor,
		RetryPolicy:            &temporal.RetryPolicy{MaximumInterval: time.Minute},
	})
	var report any
	err := workflow.ExecuteActivity(ctx, "Sync").Get(ctx, &report)
	return report, err
}

type activities struct {
	sync func(context.Context) (any, error)
}

func (a *activities) Sync(ctx context.Context) (any, error) {
	done := make(chan struct{})
	var beating sync.WaitGroup
	defer beating.Wait()
	defer close(done)
	beating.Go(func() {
		for {
			activity.RecordHeartbeat(ctx)
			select {
			case <-done:
				return
			case <-time.After(beatEvery):
			}
		}
	})
	return a.sync(ctx)
}

// Run은 저장소의 접근 목록을 맞추는 예약을 만들고 워커를 띄움. 규칙은 RunList와 같음.
func Run(ctx context.Context, c client.Client, namespace string, db core.DB, source Source, log *slog.Logger) error {
	return RunList(ctx, c, namespace, ID, func(ctx context.Context) (any, error) { return Sync(ctx, db, source, log) })
}

// RunList는 접근 목록 하나를 30분마다 맞추는 예약을 만들고 워커를 띄움. id는 예약, 워크플로, task queue의 이름.
// namespace는 c가 접속한 네임스페이스. sync의 결과는 Temporal 기록에 남으므로 수만 둠. ctx가 끝나면 nil, 워커가 멈추면 오류.
func RunList(ctx context.Context, c client.Client, namespace, id string, sync func(context.Context) (any, error)) error {
	stopped := make(chan error, 1)
	w := worker.New(c, id, worker.Options{OnFatalError: func(err error) { stopped <- err }})
	w.RegisterWorkflowWithOptions(syncList, workflow.RegisterOptions{Name: id})
	w.RegisterActivity(&activities{sync})
	if err := w.Start(); err != nil {
		return err
	}
	defer w.Stop()
	if err := ensureSchedule(ctx, c, namespace, id); err != nil && ctx.Err() == nil {
		return err
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-stopped:
		return err
	}
}

// ensureSchedule은 예약을 만들고 바로 한 번 실행함. 이미 있으면 간격과 실행할 것이 지금 코드와 다를 때만 맞춤.
func ensureSchedule(ctx context.Context, c client.Client, namespace, id string) error {
	return schedule.Ensure(ctx, c, namespace, schedule.Definition{
		ID: id, Spec: schedule.Every(every), Workflow: id, TaskQueue: id,
		CatchupWindow:      every,
		TriggerImmediately: true,
	})
}
