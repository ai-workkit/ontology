// Package catalog는 저장소의 service.yaml에서 Service와 service_in_repo를 만드는 수집기.
// 파일 형식과 규칙은 docs/design/collect-catalog.md에 있음.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"ontology/collect/core"
	"ontology/collect/github"
)

const source = "catalog"

// version은 모든 서비스의 버전. 서비스가 저장소를 옮기면 저장소의 시각끼리 견줄 수 없어 고정하고 나중에 읽은 쪽이 이기게 함.
// collect/mapped의 버전(유닉스 0초)보다 커서 그쪽이 카탈로그의 서비스를 덮지 못함.
var version = time.Unix(1, 0)

// Repos는 저장소를 읽는 쪽. *github.Source가 구현함.
type Repos interface {
	Refs(core.Event) ([]core.Ref, error)
	List(ctx context.Context, typ string, since time.Time, visit func(core.Ref) error) error
	Catalog(ctx context.Context, repo string) (github.Catalog, error)
}

// Source는 core.Source의 구현. 파일 하나에 서비스가 여럿이라 Ref의 유형은 Service이고 ID는 파일이 있는 저장소의 것임.
type Source struct{ repos Repos }

func New(repos Repos) *Source { return &Source{repos} }

func (s *Source) Name() string { return source }

// Refs는 Repo를 다시 읽는 이벤트와 같음. 기본 브랜치의 푸시와 저장소의 변경.
func (s *Source) Refs(e core.Event) ([]core.Ref, error) {
	refs, err := s.repos.Refs(e)
	if err != nil {
		return nil, err
	}
	var files []core.Ref
	for _, ref := range refs {
		if ref.Type == "Repo" {
			files = append(files, core.Ref{Type: "Service", ID: ref.ID})
		}
	}
	return files, nil
}

// List는 재대조가 다시 읽을 저장소를 모두 넘김.
func (s *Source) List(ctx context.Context, _ string, since time.Time, visit func(core.Ref) error) error {
	return s.repos.List(ctx, "Repo", since, func(ref core.Ref) error {
		return visit(core.Ref{Type: "Service", ID: ref.ID})
	})
}

// Fetch는 쓰지 않음. 객체 하나로 돌려줄 수 없어 core가 SyncAll을 부름.
func (s *Source) Fetch(context.Context, core.Ref) (core.Snapshot, error) {
	return core.Snapshot{}, fmt.Errorf("%w: 카탈로그는 객체 하나로 읽지 못함", core.ErrInvalid)
}

// SyncAll은 저장소 하나의 서비스를 파일과 같게 맞춤. 파일이나 저장소가 없으면 그 저장소의 서비스를 지움.
// 다른 저장소가 적은 서비스는 덮어쓰지 않음. 나머지를 쓴 뒤 ErrInvalid를 돌려줌.
func (s *Source) SyncAll(ctx context.Context, db core.DB, ref core.Ref) (core.Result, error) {
	observed, err := core.NewStore(db).Now(ctx)
	if err != nil {
		return "", err
	}
	file, err := s.repos.Catalog(ctx, ref.ID)
	if err != nil && !errors.Is(err, core.ErrGone) {
		return "", err
	}
	var services []Service
	if file.Found {
		if services, err = Decode(file.Text); err != nil {
			return "", fmt.Errorf("%w: 경보 catalog: %w", core.ErrInvalid, err)
		}
	}
	var result core.Result
	var taken error
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
		result, taken, err = apply(ctx, tx, ref.ID, services, file.Markings, observed)
		return err
	})
	if err != nil {
		return "", err
	}
	return result, taken
}

// saved는 저장된 서비스.
type saved struct {
	ID       string
	Observed time.Time
	Alive    bool
	Mine     bool   // repo가 적은 서비스
	Owner    string // 적은 저장소. 없으면 빈 글
}

// apply의 taken은 다른 쪽이 먼저 적어 쓰지 않은 서비스. 트랜잭션은 되돌리지 않음.
func apply(ctx context.Context, tx pgx.Tx, repo string, services []Service, markings []string, observed time.Time) (result core.Result, taken, err error) {
	// 잠그지 않으면 두 저장소가 같은 이름을 처음 적을 때 서로 없는 것으로 보고 뒤에 쓴 쪽이 이김
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('collect-catalog', 0))"); err != nil {
		return "", nil, err
	}
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE ontology_sync_"+source); err != nil {
		return "", nil, err
	}
	ids := make([]string, len(services))
	for i, s := range services {
		ids[i] = "service:" + s.Name
	}
	rows, err := tx.Query(ctx, `SELECT s.id, s.observed_at, s.deleted_at IS NULL,
			EXISTS (SELECT FROM link_service_in_repo l WHERE l.from_id = s.id AND l.to_id = $1),
			coalesce((SELECT min(l.to_id) FROM link_service_in_repo l WHERE l.from_id = s.id), '')
		FROM obj_service s WHERE s.id = ANY ($2) OR s.id IN (SELECT from_id FROM link_service_in_repo WHERE to_id = $1) ORDER BY s.id`, repo, ids)
	if err != nil {
		return "", nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[saved])
	if err != nil {
		return "", nil, err
	}
	known := map[string]saved{}
	for _, old := range list {
		if old.Mine && old.Observed.After(observed) { // 이 파일을 더 나중에 읽은 쪽이 먼저 씀
			return core.Skipped, nil, nil
		}
		known[old.ID] = old
	}

	store := core.NewStore(tx)
	result = core.Same
	for i, s := range services {
		id := ids[i]
		old, exists := known[id]
		delete(known, id)
		if exists && old.Alive && !old.Mine {
			owner := old.Owner
			if owner == "" {
				owner = "저장소가 없는 기록"
			}
			taken = errors.Join(taken, fmt.Errorf("%w: 경보 catalog: %d번째 서비스는 이미 %s에 있어 쓰지 않음", core.ErrInvalid, i+1, owner))
			continue
		}
		if exists && !old.Observed.Before(observed) {
			return "", nil, errors.New("파일을 읽은 뒤에 다른 저장소가 같은 서비스를 지움. 다시 읽어야 함")
		}
		wrote, err := store.Write(ctx, source, core.Ref{Type: "Service", ID: id}, observed, core.Snapshot{
			System: "github", Version: version, Markings: markings,
			// tier는 비워 둠. 승인 규칙이 모르는 tier를 1로 보므로, 쓰면 저장소에 병합할 수 있는 사람이 규칙을 느슨하게 할 수 있음
			Properties: map[string]any{
				"name": s.Name, "tier": nil, "runtime": s.Runtime, "deploy_target": s.DeployTarget, "slo_ref": s.SLORef,
			},
			Links: []core.LinkSet{{Link: "service_in_repo", Ends: []core.LinkEnd{{ID: repo}}}},
		})
		switch {
		case err != nil:
			return "", nil, fmt.Errorf("%d번째 서비스: %w", i+1, err)
		case wrote == core.Skipped:
			return "", nil, fmt.Errorf("%w: %d번째 서비스의 저장된 버전이 더 새것임", core.ErrInvalid, i+1)
		case wrote == core.Changed:
			result = core.Changed
		}
	}
	for id, old := range known { // repo가 적었는데 파일에 없는 것
		if !old.Alive {
			continue
		}
		if _, err := store.Delete(ctx, source, core.Ref{Type: "Service", ID: id}, observed); err != nil {
			return "", nil, err
		}
		result = core.Changed
	}
	return result, taken, nil
}
