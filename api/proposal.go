package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/authz"
	"ontology/defs"
	"ontology/proposals"
)

const (
	maxProposal     = 1 << 20
	submitTimeout   = 20 * time.Second
	maxProposalBody = 4 << 10 // 본문은 없어도 서명이 본문을 덮어 읽음
	proposalTimeout = time.Second
	proposalReader  = "approval"
	statusReader    = "bot-runtime"
	signTimeout     = 1500 * time.Millisecond // 부르는 게이트의 기한 2초보다 짧음
)

var proposalID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// Submitter는 제안을 받는 쪽. *proposals.Submitter가 구현함.
type Submitter interface {
	Submit(ctx context.Context, token, traceparent string, r proposals.Request) (proposals.Receipt, error)
}

// SubmitProposal은 POST /v1/proposals. 서명 대신 봇 토큰으로 부르는 봇을 확인함.
func SubmitProposal(submitter Submitter, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearer(r)
		if !ok {
			refuse(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxProposal))
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			refuse(w, http.StatusRequestEntityTooLarge, "too_large")
			return
		}
		var ask proposals.Request
		if err != nil || json.Unmarshal(body, &ask, json.RejectUnknownMembers(true)) != nil {
			refuse(w, http.StatusBadRequest, "bad_request")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), submitTimeout)
		defer cancel()
		receipt, err := submitter.Submit(ctx, token, r.Header.Get("traceparent"), ask)
		if err != nil {
			refuseProposal(ctx, w, err, log)
			return
		}
		if receipt.Status == "refused" {
			reply(w, http.StatusUnprocessableEntity, struct {
				Code       string `json:"code"`
				ProposalID string `json:"proposal_id"`
				Refusal    string `json:"refusal"`
				Reason     string `json:"reason"`
			}{"proposal_refused", receipt.ProposalID, receipt.Refusal, receipt.Reason})
			return
		}
		reply(w, http.StatusOK, receipt)
	})
}

// refuseProposal은 기록하지 않은 제안의 응답. 표는 docs/design/authz.md 「부르는 쪽이 지킬 것」.
func refuseProposal(ctx context.Context, w http.ResponseWriter, err error, log *slog.Logger) {
	is := func(targets ...error) bool {
		for _, target := range targets {
			if errors.Is(err, target) {
				return true
			}
		}
		return false
	}
	invalid := (*proposals.InvalidError)(nil)
	switch {
	case errors.As(err, &invalid):
		reply(w, http.StatusBadRequest, struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}{"bad_request", invalid.Reason})
	case untrusted(err):
		refuse(w, http.StatusUnauthorized, "unauthorized")
	case is(authz.ErrBotScope, authz.ErrNoRequester, authz.ErrUnknownSubject, authz.ErrOtherBot, proposals.ErrNotProposer, proposals.ErrNotApproved):
		log.WarnContext(ctx, "제안할 수 없는 봇이나 요청자", "error", err)
		refuse(w, http.StatusForbidden, "not_proposer")
	case is(proposals.ErrClosed):
		refuse(w, http.StatusConflict, "proposal_closed")
	default:
		log.ErrorContext(ctx, "제안을 기록하거나 접수시키지 못함", "error", err)
		refuse(w, http.StatusServiceUnavailable, "proposal_unavailable")
	}
}

// Proposal은 GET /v1/proposals/{id}. 승인 게이트가 승인할 내용을 읽음.
// viewer를 주면 그 사람이 볼 수 있는 만큼 근거의 값과 지난 제안을 더함. 없으면 응답이 전과 같음.
func Proposal(db *pgxpool.Pool, subjects Subjects, set defs.Set, keys map[string][]reqauth.Key, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := signedBody(w, r, keys, proposalReader, maxProposalBody); !ok {
			return
		}
		id := r.PathValue("id")
		if !proposalID.MatchString(id) {
			refuse(w, http.StatusNotFound, "unknown_proposal")
			return
		}
		viewers, asked := r.URL.Query()["viewer"]
		if asked && (len(viewers) != 1 || !strings.HasPrefix(viewers[0], "person:")) {
			refuse(w, http.StatusBadRequest, "bad_request")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), proposalTimeout)
		defer cancel()
		var out struct {
			proposals.Proposal
			Evidence []evidence `json:"evidence,omitzero"`
			Past     []past     `json:"past,omitzero"`
		}
		var err error
		out.Proposal, err = proposals.Read(ctx, db, id)
		if err == nil && asked {
			out.Evidence, out.Past, err = viewedBy(ctx, subjects, set, viewers[0], out.Proposal)
		}
		switch {
		case errors.Is(err, proposals.ErrNotFound):
			refuse(w, http.StatusNotFound, "unknown_proposal")
		case err != nil:
			log.ErrorContext(ctx, "제안을 읽지 못함", "error", err)
			refuse(w, http.StatusServiceUnavailable, "proposal_unavailable")
		default:
			reply(w, http.StatusOK, out)
		}
	})
}

// ProposalStatus는 GET /v1/proposals/{id}/status. 런타임이 끝난 제안까지 상태만 읽음.
func ProposalStatus(db *pgxpool.Pool, keys map[string][]reqauth.Key, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := signedBody(w, r, keys, statusReader, maxProposalBody); !ok {
			return
		}
		id := r.PathValue("id")
		if !proposalID.MatchString(id) {
			refuse(w, http.StatusNotFound, "unknown_proposal")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), proposalTimeout)
		defer cancel()
		state, err := proposals.ReadState(ctx, db, id)
		switch {
		case errors.Is(err, proposals.ErrNotFound):
			refuse(w, http.StatusNotFound, "unknown_proposal")
		case err != nil:
			log.ErrorContext(ctx, "제안의 상태를 읽지 못함", "error", err)
			refuse(w, http.StatusServiceUnavailable, "proposal_unavailable")
		default:
			reply(w, http.StatusOK, state)
		}
	})
}

// SignChecker는 서명 직전에 제안을 다시 판정하는 쪽. *proposals.SignChecker가 구현함.
type SignChecker interface {
	Check(ctx context.Context, id string, stale func(defs.Object) string) (proposals.SignCheck, error)
}

// SignCheck는 GET /v1/proposals/{id}/sign-check. 승인 게이트가 서명하기 직전에 부르고, 부를 때마다 지금 상태로 판정함.
func SignCheck(checker SignChecker, keys map[string][]reqauth.Key, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := signedBody(w, r, keys, proposalReader, maxProposalBody); !ok {
			return
		}
		id := r.PathValue("id")
		if !proposalID.MatchString(id) {
			refuse(w, http.StatusNotFound, "unknown_proposal")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), signTimeout)
		defer cancel()
		check, err := checker.Check(ctx, id, stale)
		switch {
		case errors.Is(err, proposals.ErrNotFound):
			refuse(w, http.StatusNotFound, "unknown_proposal")
		case errors.Is(err, proposals.ErrActionChanged):
			refuse(w, http.StatusConflict, "action_changed")
		case err != nil:
			log.ErrorContext(ctx, "서명 직전에 제안을 확인하지 못함", "error", err)
			refuse(w, http.StatusServiceUnavailable, "sign_check_unavailable")
		default:
			reply(w, http.StatusOK, check)
		}
	})
}
