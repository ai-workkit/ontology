// Package mapped는 사람이 확정한 매핑 파일로 바깥 시스템의 레코드를 객체로 옮겨 씀. 모델을 부르지 않음.
// 규칙은 docs/design/mapping.md에 있음.
package mapped

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/collect/core"
	"ontology/defs"
	"ontology/mapping"
)

// ErrEmpty는 레코드가 하나도 없는 파일. 잘린 내보내기로 봄.
var ErrEmpty = errors.New("레코드가 없음")

// version은 모든 객체의 버전. 레코드에 바뀐 시각이 있다는 보장이 없어 고정하고 나중에 읽은 쪽이 이기게 함.
var version = time.Unix(0, 0)

// Report는 적용한 결과.
type Report struct{ Changed, Same int }

// Decode는 레코드의 JSON 목록을 읽음.
func Decode(r io.Reader) ([]jsontext.Value, error) {
	var records []jsontext.Value
	if err := json.UnmarshalRead(r, &records); err != nil {
		return nil, errors.New("레코드 파일이 JSON 목록이 아님")
	}
	return records, nil
}

// Sync는 read가 돌려준 레코드를 매핑대로 씀. 확정하지 않은 매핑이면 레코드를 읽지 않고 거부함.
// 한 트랜잭션이라 오류가 나면 아무것도 바뀌지 않음. 레코드에 없는 객체는 지우지 않음.
func Sync(ctx context.Context, pool *pgxpool.Pool, set defs.Set, m mapping.Mapping, read func() ([]jsontext.Value, error)) (Report, error) {
	if err := m.Ready(); err != nil {
		return Report{}, err
	}
	source := strings.TrimPrefix(string(set.Objects[m.Object].Common.Writer), "source:")
	var report Report
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// 잠근 뒤에 읽음. 먼저 읽은 파일을 나중에 쓰면 옛 값으로 돌아감
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('collect-mapped-' || $1, 0))", m.Object); err != nil {
			return err
		}
		records, err := read()
		if err != nil {
			return err
		}
		if len(records) == 0 {
			return ErrEmpty
		}
		rows, err := m.Apply(set, records)
		if err != nil {
			return err
		}
		store := core.NewStore(tx)
		observed, err := store.Now(ctx)
		if err != nil {
			return err
		}
		for i, row := range rows {
			result, err := store.Write(ctx, source, core.Ref{Type: m.Object, ID: row.ID}, observed, core.Snapshot{
				System: m.System, Version: version, Markings: m.Markings, Properties: row.Properties,
			})
			switch {
			case err != nil:
				return fmt.Errorf("%d번째 레코드: %w", i+1, err)
			case result == core.Skipped:
				return fmt.Errorf("%d번째 레코드: 다른 수집기가 쓴 더 새 객체가 있음", i+1)
			case result == core.Changed:
				report.Changed++
			default:
				report.Same++
			}
		}
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	return report, nil
}
