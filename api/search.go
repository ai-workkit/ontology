package api

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/jackc/pgx/v5"

	"ontology/authz"
	"ontology/search"
)

// SearchName은 봇이 검색을 부르는 데 필요한 이름. 봇 정의의 queries에 적음. 저장된 질의에는 쓰지 못함.
const SearchName = "search"

const (
	maxSearch     = 8 << 10
	maxSearchText = 200 // 글자
	maxFound      = 100
	defaultFound  = 20
)

// Searcher는 주체의 트랜잭션에서 객체를 찾는 쪽. *search.Searcher가 구현함.
type Searcher interface {
	Find(ctx context.Context, tx pgx.Tx, s authz.Subject, r search.Request) (search.Page, error)
}

type searchAsk struct {
	Text  string   `json:"text"`
	Types []string `json:"types"`
	Limit int      `json:"limit"`
}

type found struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Title string `json:"title"`
}

type searchAnswer struct {
	Results []found `json:"results"`
	More    bool    `json:"more"`
	Index   string  `json:"index"` // ok나 unavailable
}

// Search는 사람이 부르는 POST /v1/search. 찾는 말이 접근 로그에 남지 않게 본문으로 받음. 규칙은 docs/design/search.md 「질의 API」.
func Search(subjects Subjects, searcher Searcher, keys map[string][]reqauth.Key, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := signedBody(w, r, keys, queryCaller, maxSearch)
		if !ok {
			return
		}
		var ask struct {
			Subject string `json:"subject"`
			searchAsk
		}
		if json.Unmarshal(body, &ask, json.RejectUnknownMembers(true)) != nil {
			refuse(w, http.StatusBadRequest, "bad_request")
			return
		}
		ask.answer(w, r, searcher, log, func(ctx context.Context, f func(pgx.Tx, authz.Subject) error) error {
			if !strings.HasPrefix(ask.Subject, "person:") {
				return authz.ErrUnknownSubject
			}
			return subjects.As(ctx, ask.Subject, f)
		})
	})
}

// BotSearch는 봇이 부르는 POST /v1/queries/search. 토큰의 queries에 SearchName이 있어야 함.
func BotSearch(bots Bots, searcher Searcher, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearer(r)
		if !ok {
			refuse(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		body, ok := readBody(w, r, maxSearch)
		if !ok {
			return
		}
		var ask searchAsk
		if json.Unmarshal(body, &ask, json.RejectUnknownMembers(true)) != nil {
			refuse(w, http.StatusBadRequest, "bad_request")
			return
		}
		ask.answer(w, r, searcher, log, func(ctx context.Context, f func(pgx.Tx, authz.Subject) error) error {
			return bots.As(ctx, token, authz.ScopeQuery, SearchName, func(tx pgx.Tx, s authz.Subject, _ authz.Claims) error { return f(tx, s) })
		})
	})
}

// answer는 as가 연 주체의 트랜잭션에서 찾은 응답을 씀.
func (a searchAsk) answer(w http.ResponseWriter, r *http.Request, searcher Searcher, log *slog.Logger, as func(context.Context, func(pgx.Tx, authz.Subject) error) error) {
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	request, err := a.request()
	var page search.Page
	if err == nil {
		err = as(ctx, func(tx pgx.Tx, s authz.Subject) error {
			if err := limitStatements(ctx, tx); err != nil {
				return err
			}
			var err error
			page, err = searcher.Find(ctx, tx, s, request)
			return err
		})
	}
	if err != nil {
		refuseQuery(ctx, w, err, log.With("query", SearchName))
		return
	}
	out := searchAnswer{Results: []found{}, More: page.More, Index: "ok"}
	if page.Exact {
		out.Index = "unavailable"
	}
	for _, r := range page.Results {
		out.Results = append(out.Results, found{r.Kind, r.ID, r.Title})
	}
	reply(w, http.StatusOK, out)
}

func (a searchAsk) request() (search.Request, error) {
	text := strings.TrimSpace(a.Text)
	if n := utf8.RuneCountInString(text); n < 1 || n > maxSearchText || strings.ContainsRune(text, 0) { // Postgres는 NUL을 받지 않음
		return search.Request{}, bad("text가 1~%d자의 글이 아님", maxSearchText)
	}
	if a.Limit < 0 || a.Limit > maxFound {
		return search.Request{}, bad("limit은 0에서 %d까지임", maxFound)
	}
	for _, name := range a.Types {
		if !search.Searchable(name) {
			return search.Request{}, bad("찾을 수 없는 유형이 있음")
		}
	}
	return search.Request{Text: text, Kinds: a.Types, Limit: cmp.Or(a.Limit, defaultFound)}, nil
}
