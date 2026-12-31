package proposals

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/authz"
)

// ErrAmbiguousReview는 같은 리뷰를 남긴 게시가 둘 이상이라 어느 PR의 리뷰인지 정할 수 없다는 뜻.
var ErrAmbiguousReview = errors.New("같은 리뷰를 남긴 실행이 둘 이상임")

// Review는 게시기의 실행이 남긴 리뷰 하나. 네 값 모두 기록에서 읽음.
type Review struct {
	ID         string `json:"review_id"`
	ActionType string `json:"action_type"`
	PR         string `json:"pr"`
	Result     string `json:"result"` // succeeded, failed
}

// ReadReview는 external_ref가 id인 게시의 기록. 게시가 없으면 ErrNotFound.
// 제안을 찾지 못한 실행은 게시인지 알 수 없어 건너뛰지 않음. 제안이나 대상이 없으면 NULL이라 읽는 데서 오류가 남.
func ReadReview(ctx context.Context, db *pgxpool.Pool, id string) (Review, error) {
	var found []Review
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := authz.SeeAll(ctx, tx); err != nil {
			return err
		}
		// 숨긴 실행도 external_ref에 같은 리뷰를 적어 다른 액션의 제안은 뺌
		rows, err := tx.Query(ctx, `SELECT e.external_ref, p.action_type, t.to_id, e.result
			FROM obj_execution e
			LEFT JOIN link_execution_of l ON l.from_id = e.id
			LEFT JOIN obj_proposal p ON p.id = l.to_id AND p.deleted_at IS NULL
			LEFT JOIN link_proposal_targets t ON t.from_id = p.id
			WHERE e.external_ref = $1 AND e.deleted_at IS NULL AND coalesce(p.action_type, 'post_review_comment') = 'post_review_comment'`, id)
		if err != nil {
			return err
		}
		found, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Review])
		return err
	})
	switch {
	case err != nil:
		return Review{}, err
	case len(found) == 0:
		return Review{}, ErrNotFound
	case len(found) > 1:
		return Review{}, ErrAmbiguousReview
	}
	return found[0], nil
}
