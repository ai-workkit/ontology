package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"ontology/collect/outcome"
)

func init() { commands["outcome"] = runOutcome }

// runOutcome은 새로 정해진 판정을 기록하고 끝남. export를 주면 기록한 판정을 표준 출력에 씀.
func runOutcome(ctx context.Context, args []string, stderr io.Writer) int {
	export := len(args) == 1 && args[0] == "export"
	if len(args) > 0 && !export {
		_, _ = fmt.Fprintf(stderr, "모르는 인자 %q\n", args)
		return 2
	}
	if err := outcomes(ctx, export, os.Stdout, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "outcome:", err)
		return 1
	}
	return 0
}

// outcomes의 접속은 기록할 때 ontology_api, 내보낼 때 ontology_analyst.
func outcomes(ctx context.Context, export bool, stdout, stderr io.Writer) error {
	name := "ONTOLOGY_OUTCOME_DATABASE_URL"
	if export {
		name = "ONTOLOGY_ANALYST_DATABASE_URL"
	}
	db, err := open(ctx, name)
	if err != nil {
		return err
	}
	defer db.Close()
	if export {
		return outcome.Export(ctx, db, stdout)
	}
	added, err := outcome.Record(ctx, db)
	if err != nil {
		return err
	}
	slog.New(slog.NewJSONHandler(stderr, nil)).Info("판정을 기록함", "added", added)
	return nil
}
