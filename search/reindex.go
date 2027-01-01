package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// copyAttempts는 엔진이 답하지 않을 때 한 묶음을 보내 보는 횟수. 기다리는 시간은 copyWait에서 두 배씩 늘어 모두 1분쯤임.
const copyAttempts = 7

var copyWait = time.Second

// Reindex는 색인하는 객체를 모두 새 색인에 옮기고 찾기가 그것을 보게 함. 옮긴 수를 돌려줌. 실패하면 전의 색인이 그대로 남음.
// 색인기를 멈추지 않아도 됨. 옮기는 동안 바뀐 객체는 색인기가 두 색인에 함께 씀. db는 ontology_derive로 접속한 풀.
func Reindex(ctx context.Context, db *pgxpool.Pool, store Store, log *slog.Logger) (copied int, err error) {
	pooled, err := db.Acquire(ctx)
	if err != nil {
		return 0, fmt.Errorf("재색인의 접속: %w", err)
	}
	conn := pooled.Hijack() // 잠금이 남은 접속을 풀에 돌려주지 않음
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var held bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('search-reindex', 0))").Scan(&held); err != nil {
		return 0, fmt.Errorf("재색인의 잠금: %w", err)
	}
	if !held {
		return 0, errors.New("다른 재색인이 돌고 있음")
	}
	index, err := store.Create(ctx)
	if err != nil {
		return 0, fmt.Errorf("새 색인 만들기: %w", err)
	}
	defer func() {
		if err == nil {
			return
		}
		cleaning, cancel := context.WithTimeout(context.WithoutCancel(ctx), engineTimeout)
		defer cancel()
		if failed := store.Discard(cleaning, index); failed != nil {
			err = errors.Join(err, fmt.Errorf("만들던 색인 %s를 지우지 못함. 다음 재색인이 지움: %w", index, failed))
		}
	}()
	for _, name := range slices.Sorted(maps.Keys(kinds)) {
		n, err := copyKind(ctx, conn, store, index, name)
		if err != nil {
			return 0, err
		}
		log.Info("새 색인에 옮김", "kind", name, "objects", n)
		copied += n
	}
	if err := store.Promote(ctx, index); err != nil {
		return 0, fmt.Errorf("새 색인으로 바꾸기: %w", err)
	}
	return copied, nil
}

// copyKind는 유형 하나를 ID 순서로 옮김. 버전이 0이라 색인기가 쓴 문서와 지운 표시를 덮지 않음.
func copyKind(ctx context.Context, conn *pgx.Conn, store Store, index, name string) (copied int, err error) {
	last := ""
	for {
		page, err := documents(ctx, conn, name, kinds[name], after, last, batch)
		if err != nil {
			return copied, err
		}
		if len(page) == 0 {
			return copied, nil
		}
		changes := make([]Change, 0, len(page))
		for id, d := range page {
			changes = append(changes, Change{ID: id, Document: d})
		}
		if err := copyPage(ctx, store, index, changes); err != nil {
			return copied, fmt.Errorf("%s 옮기기: %w", name, err)
		}
		copied += len(page)
		if err := conn.QueryRow(ctx, "SELECT max(id) FROM unnest($1::text[]) AS id", slices.Collect(maps.Keys(page))).Scan(&last); err != nil {
			return copied, fmt.Errorf("%s 옮기기: %w", name, err)
		}
	}
}

func copyPage(ctx context.Context, store Store, index string, changes []Change) error {
	wait := copyWait
	for attempt := 1; ; attempt++ {
		calling, cancel := context.WithTimeout(ctx, engineTimeout)
		rejected, err := store.Copy(calling, index, changes)
		cancel()
		if err == nil {
			for id, reason := range rejected { // 빠진 문서가 있는 색인으로 바꾸지 않음
				return fmt.Errorf("검색 엔진이 문서 %d개를 거부함. 그중 %s: %w", len(rejected), id, reason)
			}
			return nil
		}
		if attempt == copyAttempts {
			return err
		}
		if stopped := sleep(ctx, wait); stopped != nil {
			return stopped
		}
		wait *= 2
	}
}
