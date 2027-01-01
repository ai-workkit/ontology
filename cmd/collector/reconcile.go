package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"

	"ontology/collect/core"
	"ontology/collect/ops"
	"ontology/collect/reconcile"
	"ontology/telemetry"
)

func init() { commands["reconcile"] = runReconcile }

// runReconcile은 설정한 출처를 모두 주기마다 재대조함. 이벤트 수집기에 주지 않는 ontology_api의 접속을 쓰므로 프로세스를 나눔.
func runReconcile(ctx context.Context, args []string, stderr io.Writer) int {
	if len(args) > 0 {
		_, _ = fmt.Fprintf(stderr, "모르는 인자 %q\n", args)
		return 2
	}
	if err := reconcileOnSchedule(ctx, slog.New(slog.NewJSONHandler(stderr, nil))); err != nil {
		_, _ = fmt.Fprintln(stderr, "재대조를 멈춤:", err)
		return 1
	}
	return 0
}

func reconcileOnSchedule(ctx context.Context, log *slog.Logger) error {
	jobs, err := reconcileJobs(ctx, log)
	if err != nil {
		return err
	}
	meters, flush, err := telemetry.Meters(ctx, "ontology-reconcile", log)
	if err != nil {
		return err
	}
	defer flush()
	c, namespace, err := dialTemporal(ctx, log)
	if err != nil {
		return err
	}
	defer c.Close()
	return reconcile.Run(ctx, c, namespace, meters, jobs, log)
}

// reconcileJobs의 DB 풀은 프로세스가 끝날 때까지 씀.
func reconcileJobs(ctx context.Context, log *slog.Logger) ([]reconcile.Job, error) {
	lists, err := gateways()
	if err != nil {
		return nil, err
	}
	db, err := open(ctx, "ONTOLOGY_DATABASE_URL")
	if err != nil {
		return nil, err
	}
	built, err := newGitHub(ctx)
	if err != nil {
		return nil, fmt.Errorf("수집기 github: %w", err)
	}
	source, ok := built.(reconcile.GitHubSource)
	if !ok {
		return nil, errors.New("GitHub 수집기에 목록이 없음")
	}
	jobs := reconcile.GitHub(source, db, log)
	services, err := newCatalog()
	if err != nil {
		return nil, fmt.Errorf("수집기 catalog: %w", err)
	}
	jobs = append(jobs, reconcile.Catalog(services, db, log)...)

	issues, err := newIssue(ctx)
	if err != nil {
		return nil, fmt.Errorf("수집기 issue: %w", err)
	}
	jobs = append(jobs, reconcile.Job{Source: issues.Name(), Type: "Issue", Run: func(ctx context.Context) (reconcile.Report, error) {
		report, err := issues.Reconcile(ctx, log)
		return reconcile.Report{Listed: report.Listed, Drift: report.Drift, Invalid: report.Invalid}, err
	}})

	types := map[string]string{"alert": "Alert", "deploy": "Deploy", "incident": "Incident", "opsboard": "Alert"}
	configured := reconciledSources()
	for _, name := range slices.Sorted(maps.Keys(configured)) {
		tool, err := configured[name](ctx)
		if err != nil {
			return nil, fmt.Errorf("수집기 %s: %w", name, err)
		}
		jobs = append(jobs, reconcile.Job{Source: name, Type: types[name], Run: func(ctx context.Context) (reconcile.Report, error) {
			drift, err := ops.Reconcile(ctx, core.NewStore(db), db, tool)
			return reconcile.Report{Drift: drift}, err
		}})
	}

	if len(lists) == 0 {
		return jobs, nil
	}
	api, err := open(ctx, "ONTOLOGY_API_DATABASE_URL")
	if err != nil {
		return nil, err
	}
	for _, gateway := range lists {
		jobs = append(jobs, reconcile.Job{Source: gatewaySource(gateway), Type: "IpBlock", Run: func(ctx context.Context) (reconcile.Report, error) {
			drift, err := markGateway(ctx, log, api, gateway)
			return reconcile.Report{Drift: drift}, err
		}})
	}
	return jobs, nil
}
