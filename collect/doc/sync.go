package doc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/collect/core"
)

// source는 정의의 source: 뒤에 적은 수집기 이름.
const source = "doc"

// ErrRefused는 내보낸 목록을 믿을 수 없어 아무것도 쓰지 않았다는 오류. 사람이 내보내기를 확인해야 함.
var ErrRefused = errors.New("적용하지 않음")

// version은 모든 문서의 버전. 파일에 바뀐 시각이 없어 고정하고 나중에 읽은 쪽이 이기게 함.
var version = time.Unix(0, 0)

// Report는 적용한 결과.
// Mentions는 언급 링크의 수. 본문을 받지 않은 실행이면 0.
type Report struct{ Changed, Same, Deleted, Mentions int }

// Sync는 저장소 하나의 문서를 read가 돌려준 목록에 맞춤. 한 트랜잭션이라 오류가 나면 아무것도 바뀌지 않음.
// allowDrop은 사람이 내보내기를 확인한 뒤 급격한 감소를 받아들일 때 씀. 빈 목록은 그때도 거부함.
// body는 저장소 안의 경로로 문서의 본문을 읽음. nil이면 언급을 맞추지 않음.
func Sync(ctx context.Context, pool *pgxpool.Pool, repo Repo, read func() (Export, error), body func(path string) ([]byte, error), allowDrop bool) (Report, error) {
	var report Report
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// 잠근 뒤에 읽음. 먼저 읽은 목록을 나중에 쓰면 그 사이 지운 문서가 되살아남
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('collect-doc', 0))"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE ontology_sync_"+source); err != nil {
			return err
		}
		export, err := read()
		if err != nil {
			return err
		}
		owners, err := export.owners(repo)
		if err != nil {
			return err
		}
		if len(export.Objects) == 0 {
			return fmt.Errorf("%w: 문서가 없음", ErrRefused)
		}
		rows, err := tx.Query(ctx, "SELECT id FROM obj_doc WHERE deleted_at IS NULL AND starts_with(id, $1) ORDER BY id", repo.prefix())
		if err != nil {
			return err
		}
		stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		listed := map[string]bool{}
		for _, d := range export.Objects {
			listed[d.ID] = true
		}
		var gone []string
		for _, id := range stored {
			if !listed[id] {
				gone = append(gone, id)
			}
		}
		// 기준은 docs/design/collector-doc.md 「급격한 감소」에 있음
		if len(gone) > 2 && len(gone)*5 > len(stored) && !allowDrop {
			return fmt.Errorf("%w: 문서 %d개 중 %d개가 없어짐", ErrRefused, len(stored), len(gone))
		}
		store := core.NewStore(tx)
		observed, err := store.Now(ctx)
		if err != nil {
			return err
		}
		if report, err = apply(ctx, store, repo, export, owners, gone, observed); err != nil || body == nil {
			return err
		}
		report.Mentions, err = writeMentions(ctx, tx, store, repo, export.Objects, gone, body, observed)
		return err
	})
	if err != nil {
		return Report{}, err
	}
	return report, nil
}

func apply(ctx context.Context, store *core.Store, repo Repo, export Export, owners map[string]string, gone []string, observed time.Time) (Report, error) {
	var report Report
	for _, d := range export.Objects {
		team := core.LinkSet{Link: "doc_owned_by"} // 담당이 없어졌으면 저장된 링크를 지움
		if owner := owners[d.ID]; owner != "" {
			team.Ends = []core.LinkEnd{{ID: owner}}
		}
		result, err := store.Write(ctx, source, core.Ref{Type: "Doc", ID: d.ID}, observed, core.Snapshot{
			System: d.SourceSystem, Version: version, Markings: repo.markings,
			Properties: map[string]any{"kind": d.Kind, "title": d.Title, "url": d.URL, "source_hash": d.SourceHash, "canonical": *d.Canonical},
			Links:      []core.LinkSet{team},
		})
		if err != nil {
			return report, err
		}
		if result == core.Changed {
			report.Changed++
		} else {
			report.Same++
		}
	}
	for _, id := range gone {
		if _, err := store.Delete(ctx, source, core.Ref{Type: "Doc", ID: id}, observed); err != nil {
			return report, err
		}
		report.Deleted++
	}
	return report, nil
}
