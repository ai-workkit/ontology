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

const (
	batch         = 500
	engineTimeout = time.Minute
	maxBackoff    = time.Minute
)

// Indexer는 아웃박스에 적힌 객체를 검색 엔진에 반영함. 여러 대를 띄워도 하나만 일함.
type Indexer struct {
	db     *pgxpool.Pool
	engine Engine
	log    *slog.Logger
	poll   time.Duration // 할 일이 없거나 잠금을 얻지 못했을 때 다시 볼 간격
}

// NewIndexer의 db는 ontology_derive로 접속한 풀.
func NewIndexer(db *pgxpool.Pool, engine Engine, log *slog.Logger) *Indexer {
	return &Indexer{db, engine, log, time.Second}
}

// errEngine은 엔진의 오류. DB의 오류와 달리 기다렸다가 다시 함.
var errEngine = errors.New("검색 엔진에 반영하지 못함")

// Run은 ctx가 끝날 때까지 반영함. DB의 오류면 멈춤.
func (x *Indexer) Run(ctx context.Context) error {
	pooled, err := x.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("색인기의 접속: %w", err)
	}
	conn := pooled.Hijack() // 잠금이 남은 접속을 풀에 돌려주지 않음
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if err := x.lead(ctx, conn); err != nil {
		return stopped(ctx, err)
	}
	var backoff time.Duration
	for {
		n, err := x.step(ctx, conn)
		wait := x.poll
		switch {
		case err == nil:
			backoff = 0
			if n == batch {
				wait = 0
			}
		case ctx.Err() == nil && errors.Is(err, errEngine):
			backoff = min(max(2*backoff, x.poll), maxBackoff)
			wait = backoff
			x.log.Error("색인을 멈춤", "error", err, "retry_in", wait)
		default:
			return stopped(ctx, err)
		}
		if sleep(ctx, wait) != nil {
			return nil
		}
	}
}

// lead는 색인기 하나만 가지는 잠금을 얻을 때까지 기다림. 접속이 끊기면 풀림.
func (x *Indexer) lead(ctx context.Context, conn *pgx.Conn) error {
	for {
		var held bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('search-indexer', 0))").Scan(&held); err != nil {
			return fmt.Errorf("색인기의 잠금: %w", err)
		}
		if held {
			return nil
		}
		if err := sleep(ctx, x.poll); err != nil {
			return err
		}
	}
}

// step은 시도할 때가 된 행을 한 묶음 반영하고 읽은 행의 수를 돌려줌.
func (x *Indexer) step(ctx context.Context, conn *pgx.Conn) (int, error) {
	rows, err := conn.Query(ctx, "SELECT object_id, kind::text, seq FROM search_outbox WHERE due_at <= clock_timestamp() ORDER BY seq LIMIT $1", batch)
	if err != nil {
		return 0, fmt.Errorf("아웃박스 읽기: %w", err)
	}
	var changes []Change
	ids := map[string][]string{}
	var id, from string
	var seq int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &from, &seq}, func() error {
		changes = append(changes, Change{ID: id, Version: seq})
		ids[from] = append(ids[from], id)
		return nil
	}); err != nil {
		return 0, fmt.Errorf("아웃박스 읽기: %w", err)
	}
	if len(changes) == 0 {
		return 0, nil
	}
	// 아웃박스보다 나중에 읽으므로 번호보다 새 상태일 수 있음. 그때는 더 큰 번호의 행이 남아 다시 반영됨
	current := map[string]*Document{}
	for from, list := range ids {
		name, ok := byTable[from]
		if !ok {
			return 0, fmt.Errorf("색인하지 않는 표 %s가 아웃박스에 있음", from)
		}
		found, err := documents(ctx, conn, name, kinds[name], byIDs, list)
		if err != nil {
			return 0, err
		}
		maps.Copy(current, found)
	}
	for i := range changes {
		changes[i].Document = current[changes[i].ID]
	}
	calling, cancel := context.WithTimeout(ctx, engineTimeout)
	defer cancel()
	rejected, err := x.engine.Apply(calling, changes)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errEngine, err)
	}
	return len(changes), x.settle(ctx, conn, changes, rejected)
}

// settle은 반영한 행을 지우고 거부된 행을 미룸. 읽은 뒤에 바뀐 행과 지금 쓰이고 있는 행은 그대로 둠.
func (x *Indexer) settle(ctx context.Context, conn *pgx.Conn, changes []Change, rejected map[string]error) error {
	for _, id := range slices.Sorted(maps.Keys(rejected)) {
		x.log.Error("검색 엔진이 문서를 거부함", "id", id, "error", rejected[id])
	}
	var done, refused []Change
	for _, c := range changes {
		if rejected[c.ID] == nil {
			done = append(done, c)
		} else {
			refused = append(refused, c)
		}
	}
	if err := mine(ctx, conn, done, "DELETE FROM search_outbox o USING mine WHERE o.object_id = mine.object_id"); err != nil {
		return err
	}
	return mine(ctx, conn, refused, `UPDATE search_outbox o SET attempts = attempts + 1,
		due_at = clock_timestamp() + least(power(2, least(attempts, 10)), 600) * interval '1 second' FROM mine WHERE o.object_id = mine.object_id`)
}

// mine은 번호가 읽은 그대로이고 잠기지 않은 행에만 문장을 실행함. 객체를 쓰는 트랜잭션을 기다리면 서로 물릴 수 있음.
func mine(ctx context.Context, conn *pgx.Conn, changes []Change, sql string) error {
	ids, seqs := make([]string, len(changes)), make([]int64, len(changes))
	for i, c := range changes {
		ids[i], seqs[i] = c.ID, c.Version
	}
	if _, err := conn.Exec(ctx, `WITH mine AS (SELECT o.object_id FROM search_outbox o JOIN unnest($1::text[], $2::bigint[]) AS read (id, seq)
		ON o.object_id = read.id AND o.seq = read.seq FOR UPDATE OF o SKIP LOCKED) `+sql, ids, seqs); err != nil {
		return fmt.Errorf("아웃박스 정리: %w", err)
	}
	return nil
}

// stopped는 ctx가 끝나서 난 오류를 정상 종료로 봄.
func stopped(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
