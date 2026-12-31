package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"ontology/collect/core"
	"ontology/collect/thread"
)

func init() {
	if os.Getenv("SLACK_TEAM") != "" { // 설정하지 않으면 스레드를 수집하지 않음
		sources["slack"] = func(context.Context) (core.Source, error) { return newSlack() }
	}
	commands["slack-access"] = runSlackAccess
}

func newSlack() (*thread.Source, error) {
	return thread.New(os.Getenv("SLACK_TEAM"), os.Getenv("SLACK_TOKEN_FILE"))
}

// runSlackAccess는 방의 구성원 목록을 한 번 맞춤. 첫 설치와 급한 회수에 씀.
// 종료 코드 1은 맞추지 못한 방이 있음, 3은 방의 목록이나 DB를 읽고 쓰지 못함.
func runSlackAccess(ctx context.Context, args []string, stderr io.Writer) int {
	if len(args) > 0 {
		_, _ = fmt.Fprintf(stderr, "모르는 인자 %q\n", args)
		return 2
	}
	report, err := syncSlackAccess(ctx, stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "방의 구성원 목록 동기화 실패:", err)
		return 3
	}
	if report.Failed > 0 {
		return 1
	}
	return 0
}

func syncSlackAccess(ctx context.Context, stderr io.Writer) (thread.Report, error) {
	source, err := newSlack()
	if err != nil {
		return thread.Report{}, err
	}
	pool, err := open(ctx, "ONTOLOGY_DATABASE_URL")
	if err != nil {
		return thread.Report{}, err
	}
	defer pool.Close()
	return source.SyncAccess(ctx, pool, slog.New(slog.NewJSONHandler(stderr, nil)))
}
