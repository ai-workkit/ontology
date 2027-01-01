package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"ontology/collect/endpoint"
)

func init() {
	commands["endpoint"] = runEndpoint
	commands["calls"] = runCalls
}

// runEndpoint는 ops-board가 내보낸 마지막 파일을 한 번 반영하고 끝남.
// 종료 코드 1의 문구마다 할 일은 docs/design/collector-endpoint.md에 있음.
func runEndpoint(ctx context.Context, args []string, stderr io.Writer) int {
	if len(args) > 0 {
		_, _ = fmt.Fprintf(stderr, "모르는 인자 %q\n", args)
		return 2
	}
	if err := syncEndpoints(ctx, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "endpoint:", err)
		return 1
	}
	return 0
}

// syncEndpoints는 접속을 둘 씀. 파생 속성은 ontology_derive만 쓸 수 있음.
func syncEndpoints(ctx context.Context, stderr io.Writer) error {
	dir := os.Getenv("ENDPOINT_EXPORT_DIR")
	if dir == "" {
		return errors.New("ENDPOINT_EXPORT_DIR가 비어 있음")
	}
	objects, err := open(ctx, "ONTOLOGY_DATABASE_URL")
	if err != nil {
		return err
	}
	defer objects.Close()
	derive, err := open(ctx, "ONTOLOGY_DERIVE_DATABASE_URL")
	if err != nil {
		return err
	}
	defer derive.Close()
	report, err := endpoint.Sync(ctx, dir, objects, derive)
	slog.New(slog.NewJSONHandler(stderr, nil)).Info("엔드포인트 반영", "as_of", report.AsOf,
		"endpoints", report.Endpoints, "changed", report.Changed, "derived", report.Derived, "finished", err == nil)
	return err
}

// runCalls는 ops-board가 내보낸 마지막 호출 파일을 한 번 반영하고 끝남.
func runCalls(ctx context.Context, args []string, stderr io.Writer) int {
	if len(args) > 0 {
		_, _ = fmt.Fprintf(stderr, "모르는 인자 %q\n", args)
		return 2
	}
	if err := syncCalls(ctx, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "calls:", err)
		return 1
	}
	return 0
}

func syncCalls(ctx context.Context, stderr io.Writer) error {
	dir := os.Getenv("ENDPOINT_EXPORT_DIR")
	if dir == "" {
		return errors.New("ENDPOINT_EXPORT_DIR가 비어 있음")
	}
	db, err := open(ctx, "ONTOLOGY_DATABASE_URL")
	if err != nil {
		return err
	}
	defer db.Close()
	report, err := endpoint.SyncCalls(ctx, dir, db)
	slog.New(slog.NewJSONHandler(stderr, nil)).Info("호출 반영", "as_of", report.AsOf, "incomplete_hours", report.Incomplete,
		"calls", report.Calls, "changed", report.Changed, "removed", report.Removed, "waiting", report.Waiting, "finished", err == nil)
	return err
}
