package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"

	"ontology/proposals"
)

const (
	maxRecord     = 16 << 10
	recordTimeout = 5 * time.Second
	decisionMaker = "approval"
)

// executors는 액션 정의의 executor에 적는 이름. 실행한 쪽이 이 이름으로 서명함.
var executors = []string{"guard", "publisher"}

// Recorder는 승인과 실행을 기록하는 쪽. *proposals.Recorder가 구현함.
type Recorder interface {
	Decide(ctx context.Context, id string, d proposals.Decision) (string, error)
	Execute(ctx context.Context, id, executor string, e proposals.Execution) (string, error)
}

// Decide는 POST /v1/proposals/{id}/decisions.
func Decide(recorder Recorder, keys map[string][]reqauth.Key, log *slog.Logger) http.Handler {
	return record(keys, []string{decisionMaker}, log, func(ctx context.Context, id, _ string, d proposals.Decision) (string, error) {
		return recorder.Decide(ctx, id, d)
	})
}

// Execute는 POST /v1/proposals/{id}/executions.
func Execute(recorder Recorder, keys map[string][]reqauth.Key, log *slog.Logger) http.Handler {
	return record(keys, executors, log, recorder.Execute)
}

func record[T any](keys map[string][]reqauth.Key, callers []string, log *slog.Logger, save func(ctx context.Context, id, caller string, value T) (string, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, caller, ok := signedByOne(w, r, keys, callers, maxRecord)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !proposalID.MatchString(id) {
			refuse(w, http.StatusNotFound, "unknown_proposal")
			return
		}
		var value T
		if err := json.Unmarshal(body, &value, json.RejectUnknownMembers(true)); err != nil {
			refuse(w, http.StatusBadRequest, "bad_request")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), recordTimeout)
		defer cancel()
		status, err := save(ctx, id, caller, value)
		invalid := (*proposals.InvalidError)(nil)
		switch {
		case err == nil:
			reply(w, http.StatusOK, struct {
				Status string `json:"status"`
			}{status})
		case errors.As(err, &invalid):
			reply(w, http.StatusBadRequest, struct {
				Code   string `json:"code"`
				Reason string `json:"reason"`
			}{"bad_request", invalid.Reason})
		case errors.Is(err, proposals.ErrNotFound):
			refuse(w, http.StatusNotFound, "unknown_proposal")
		case errors.Is(err, proposals.ErrWrongExecutor):
			refuse(w, http.StatusForbidden, "wrong_caller")
		case errors.Is(err, proposals.ErrClosed):
			refuse(w, http.StatusConflict, "proposal_closed")
		case errors.Is(err, proposals.ErrConflict):
			refuse(w, http.StatusConflict, "execution_conflict")
		case errors.Is(err, proposals.ErrActionChanged):
			log.ErrorContext(ctx, "정의가 바뀐 액션의 실행 결과를 기록하지 못함", "proposal", id)
			refuse(w, http.StatusConflict, "action_changed")
		default:
			log.ErrorContext(ctx, "승인이나 실행을 기록하지 못함", "error", err)
			refuse(w, http.StatusServiceUnavailable, "record_unavailable")
		}
	})
}
