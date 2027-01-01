// indexer는 바뀐 객체를 검색 색인에 반영하고, 색인을 처음부터 다시 만듦.
// 접속 설정은 환경 변수에서 읽음. 이름은 docs/design/search.md 「명령」에 있음.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/search"
	"ontology/search/opensearch"
	"ontology/telemetry"
)

const usage = `indexer            바뀐 객체를 검색 색인에 반영함. 멈추라는 신호가 올 때까지 돎
indexer reindex    모든 객체로 색인을 새로 만들고 찾기가 그것을 보게 함
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

func run(ctx context.Context, args []string, stderr io.Writer) int {
	job := index
	switch {
	case len(args) == 1 && args[0] == "reindex":
		job = reindex
	case len(args) > 0:
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	if err := connect(ctx, slog.New(slog.NewJSONHandler(stderr, nil)), job); err != nil {
		_, _ = fmt.Fprintln(stderr, "색인기를 멈춤:", err)
		return 1
	}
	return 0
}

func connect(ctx context.Context, log *slog.Logger, job func(context.Context, *pgxpool.Pool, search.Store, *slog.Logger) error) error {
	store, err := opensearch.New()
	if err != nil {
		return err
	}
	address := os.Getenv("ONTOLOGY_DATABASE_URL")
	if address == "" { // 빈 접속 문자열은 PG* 환경 변수를 따라감
		return errors.New("ONTOLOGY_DATABASE_URL이 비어 있음")
	}
	db, err := pgxpool.New(ctx, address)
	if err != nil {
		return fmt.Errorf("ONTOLOGY_DATABASE_URL: %w", err)
	}
	defer db.Close()
	return job(ctx, db, store, log)
}

func index(ctx context.Context, db *pgxpool.Pool, store search.Store, log *slog.Logger) error {
	meters, flush, err := telemetry.Meters(ctx, "ontology-indexer", log)
	if err != nil {
		return err
	}
	defer flush()
	if err := search.Measure(meters, db); err != nil {
		return err
	}
	return search.NewIndexer(db, store, log).Run(ctx)
}

func reindex(ctx context.Context, db *pgxpool.Pool, store search.Store, log *slog.Logger) error {
	start := time.Now()
	copied, err := search.Reindex(ctx, db, store, log)
	if err != nil {
		return err
	}
	log.Info("재색인을 마침", "objects", copied, "took", time.Since(start).String())
	return nil
}
