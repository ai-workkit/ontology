package endpoint

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/collect/core"
)

// ErrNoSpans는 받은 span이 하나도 없는 파일. 호출이 없는 것과 달라 아무것도 쓰지 않음.
var ErrNoSpans = errors.New("호출 파일의 모든 창에 받은 span이 없음")

// CallReport는 한 번의 실행에서 바뀐 것.
type CallReport struct {
	AsOf       time.Time
	Incomplete int // 빠진 호출이 있는 창
	Calls      int // 파일에 있는 짝
	Changed    int // 새로 쓰거나 값이 바뀐 짝
	Removed    int // 14일 동안 호출이 없어 지운 짝
	Waiting    int // 14일 동안 보지 못했지만 읽지 않은 시간이 있어 남긴 짝
}

// SyncCalls는 dir의 마지막 호출 파일을 링크 calls에 반영함. db는 ontology_sync로 접속한 풀.
// 링크의 source_version은 호출이 있던 마지막 창. 파일에 없는 짝은 그 창이 14일을 지나야 지움.
func SyncCalls(ctx context.Context, dir string, db *pgxpool.Pool) (CallReport, error) {
	export, err := readLast(dir, "endpoint-calls.v1.", decodeCalls)
	if err != nil {
		return CallReport{}, err
	}
	report := CallReport{AsOf: export.AsOf, Incomplete: export.Incomplete, Calls: len(export.Calls)}
	now, err := core.NewStore(db).Now(ctx)
	if err != nil {
		return report, err
	}
	if export.AsOf.After(now.Add(maxSkew)) {
		return report, fmt.Errorf("as_of %s가 DB의 시각보다 늦음", export.AsOf.Format(time.RFC3339))
	}
	if export.Until.IsZero() {
		return report, ErrNoSpans
	}
	err = asSource(ctx, db, func(tx pgx.Tx) error {
		for batch := range slices.Chunk(export.Calls, batchSize) {
			changed, err := writeCalls(ctx, tx, batch, export.AsOf)
			if err != nil {
				return err
			}
			report.Changed += changed
		}
		report.Removed, report.Waiting, err = expireCalls(ctx, tx, export.Until.Add(-period))
		return err
	})
	if err != nil {
		return CallReport{AsOf: export.AsOf}, err
	}
	if export.RawRoutes > 0 {
		return report, fmt.Errorf("%w: %d줄", ErrRawRoute, export.RawRoutes)
	}
	return report, nil
}

func writeCalls(ctx context.Context, tx pgx.Tx, calls []call, asOf time.Time) (changed int, err error) {
	var from, to, versions []string
	var counts []int64
	var p50 []float64
	for _, c := range calls {
		from, to = append(from, c.from()), append(to, c.to())
		versions = append(versions, core.Version(version(Window{Start: c.Start, Revision: c.Revision})))
		counts, p50 = append(counts, c.Count), append(p50, c.P50)
	}
	err = tx.QueryRow(ctx, `WITH written AS (
		INSERT INTO link_calls AS t (from_id, to_id, source_version, props, observed_at)
		SELECT f, c, v, jsonb_build_object('calls_per_h', n, 'p50_ms', p), $6
		FROM unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::float8[]) AS e (f, c, v, n, p)
		ON CONFLICT (from_id, to_id) DO UPDATE SET source_version = excluded.source_version, props = excluded.props, observed_at = excluded.observed_at
		WHERE t.source_version COLLATE "C" < excluded.source_version OR t.source_version = excluded.source_version AND t.observed_at < excluded.observed_at
		RETURNING old.props IS DISTINCT FROM new.props AS changed)
		SELECT count(*) FROM written WHERE changed`, from, to, versions, counts, p50, asOf).Scan(&changed)
	return changed, err
}

// expireCalls는 since 뒤로 호출이 없던 짝을 지움. 그 사이에 읽지 않은 시간이 있으면 못 본 것일 수 있어 남김.
func expireCalls(ctx context.Context, tx pgx.Tx, since time.Time) (removed, waiting int, err error) {
	// version은 창의 끝과 그 한 시간 뒤 사이임. 이 값보다 작으면 창이 since 전에 끝남
	limit := core.Version(since.Add(time.Hour))
	tag, err := tx.Exec(ctx, `DELETE FROM link_calls WHERE source_version COLLATE "C" < $1
		AND (SELECT count(*) FROM endpoint_hour WHERE window_start >= $2) >= $3`, limit, since, int(period/time.Hour))
	if err != nil {
		return 0, 0, err
	}
	err = tx.QueryRow(ctx, `SELECT count(*) FROM link_calls WHERE source_version COLLATE "C" < $1`, limit).Scan(&waiting)
	return int(tag.RowsAffected()), waiting, err
}
