package search

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"ontology/authz"
)

const (
	enginePatience = 3 * time.Second  // 한 요청이 엔진을 기다리는 시간의 합
	engineRest     = 10 * time.Second // 엔진이 시간을 넘긴 뒤 부르지 않는 시간
)

// Searcher는 엔진으로 찾고, 엔진이 답하지 못하면 Postgres에서 정확 일치로 찾음.
type Searcher struct {
	engine         Engine
	log            *slog.Logger
	patience, rest time.Duration
	started        time.Time
	resume         atomic.Int64 // 엔진을 다시 부를 때. started부터의 나노초
}

func NewSearcher(engine Engine, log *slog.Logger) *Searcher {
	return &Searcher{engine: engine, log: log, patience: enginePatience, rest: engineRest, started: time.Now()}
}

// Find는 주체가 볼 수 있는 객체를 찾음. tx와 s는 authz의 As가 준 것이어야 함.
func (s *Searcher) Find(ctx context.Context, tx pgx.Tx, subject authz.Subject, r Request) (Page, error) {
	if int64(time.Since(s.started)) < s.resume.Load() {
		return findExact(ctx, tx, r)
	}
	engine := &patient{Engine: s.engine, left: s.patience}
	found, err := Find(ctx, engine, tx, subject, r)
	if !errors.Is(err, ErrUnavailable) || ctx.Err() != nil { // 요청의 기한이 끝난 것은 엔진의 잘못이 아님
		return found, err
	}
	if engine.left <= 0 { // 연결 거부는 바로 끝나므로 쉬지 않음
		s.resume.Store(int64(time.Since(s.started) + s.rest))
	}
	s.log.WarnContext(ctx, "검색 엔진을 쓰지 못해 정확 일치로 찾음", "error", err)
	return findExact(ctx, tx, r)
}

// patient는 요청 하나가 엔진을 기다리는 시간의 합을 left로 묶음. 기다리는 동안 DB 연결을 쥐고 있음.
type patient struct {
	Engine
	left time.Duration
}

func (p *patient) Search(ctx context.Context, q Query) ([]Hit, error) {
	start := time.Now()
	ctx, cancel := context.WithDeadline(ctx, start.Add(p.left))
	defer cancel()
	hits, err := p.Engine.Search(ctx, q)
	p.left -= time.Since(start)
	return hits, err
}

// findExact는 ID가 같거나, 제목과 kind.keys가 대소문자를 무시하고 같은 객체를 유형과 ID의 순서로 찾음. 볼 수 없는 것은 행 보안이 거름.
func findExact(ctx context.Context, tx pgx.Tx, r Request) (Page, error) {
	if err := r.check(); err != nil {
		return Page{}, err
	}
	names := r.Kinds
	if len(names) == 0 {
		names = slices.Collect(maps.Keys(kinds))
	}
	var found []Result
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		rows, err := tx.Query(ctx, kinds[name].equal(name), r.Text, r.Limit+1-len(found))
		if err != nil {
			return Page{}, err
		}
		same, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Result, error) {
			result := Result{Kind: name}
			return result, row.Scan(&result.ID, &result.Title)
		})
		if err != nil {
			return Page{}, err
		}
		if found = append(found, same...); len(found) > r.Limit {
			break
		}
	}
	p := page(found, r.Limit)
	p.Exact = true
	return p, nil
}
