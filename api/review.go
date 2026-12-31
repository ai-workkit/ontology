package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/proposals"
)

const (
	maxReviewBody = 4 << 10         // 본문은 없어도 서명이 본문을 덮어 읽음
	reviewTimeout = 3 * time.Second // 부르는 bot-guard의 기한 6초보다 짧음
	reviewReader  = "guard"
)

var reviewID = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

// Review는 GET /v1/reviews/{id}. bot-guard가 리뷰를 숨기기 직전에 승인과 견줄 게시기의 기록.
func Review(db *pgxpool.Pool, keys map[string][]reqauth.Key, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := signedBody(w, r, keys, reviewReader, maxReviewBody); !ok {
			return
		}
		id := r.PathValue("id")
		if !reviewID.MatchString(id) {
			refuse(w, http.StatusNotFound, "unknown_review")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), reviewTimeout)
		defer cancel()
		review, err := proposals.ReadReview(ctx, db, id)
		switch {
		case errors.Is(err, proposals.ErrNotFound):
			refuse(w, http.StatusNotFound, "unknown_review")
		case errors.Is(err, proposals.ErrAmbiguousReview):
			log.WarnContext(ctx, "같은 리뷰를 남긴 게시가 둘 이상임", "review", id)
			refuse(w, http.StatusConflict, "ambiguous_review")
		case err != nil:
			log.ErrorContext(ctx, "리뷰의 기록을 읽지 못함", "review", id, "error", err)
			refuse(w, http.StatusServiceUnavailable, "review_unavailable")
		default:
			reply(w, http.StatusOK, review)
		}
	})
}
