package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"ontology/authz"
	"ontology/defs"
)

// Bots는 봇 토큰으로 주체를 정한 트랜잭션을 여는 쪽. *authz.Bots가 구현함.
type Bots interface {
	As(ctx context.Context, token, scope, name string, f func(pgx.Tx, authz.Subject, authz.Claims) error) error
}

// Stored는 이름으로 부르는 질의들.
type Stored struct {
	set     defs.Set
	queries map[string]defs.Query
}

// NewStored는 정의마다 문장을 만들어 봄. 없는 유형이나 속성, 형식이 다른 파라미터, 단계 초과가 요청이 아니라 시작할 때 드러남.
func NewStored(set defs.Set, queries map[string]defs.Query) (Stored, error) {
	if _, taken := queries[SearchName]; taken {
		return Stored{}, fmt.Errorf("queries/%s.yaml: 검색이 쓰는 이름", SearchName) // 이 이름을 허용한 봇에게 검색까지 열림
	}
	s := Stored{set, queries}
	for _, name := range slices.Sorted(maps.Keys(queries)) {
		p, err := s.plan(queries[name], queries[name].Sample())
		if err == nil {
			_, err = p.statement(authz.Subject{})
		}
		if err != nil {
			return Stored{}, fmt.Errorf("queries/%s.yaml: %w", name, err)
		}
	}
	return s, nil
}

// plan은 파라미터를 넣은 정의를 자유 질의와 같은 계획으로 바꿈.
func (s Stored) plan(q defs.Query, given map[string]string) (plan, error) {
	q, err := q.Bind(given)
	if err != nil {
		return plan{}, bad("%v", err)
	}
	a := ask{Type: q.Type, Where: q.Where, Order: q.Order, Limit: q.MaxObjects, Follow: steps(q.Follow), Without: paths(q.Without)}
	p, err := newPlan(s.set, a, time.Now())
	p.max, p.properties = q.MaxObjects, q.Properties
	if q.Branches != nil {
		p.steps, p.branches = maxBranchSteps, branches(q.Branches)
	}
	return p, err
}

func branches(from []defs.QueryBranch) []branch {
	var out []branch
	for _, b := range from {
		to := branch{name: b.Name, properties: b.Properties, rank: b.Rank}
		for _, v := range b.Via {
			f := steps([]defs.QueryStep{v.QueryStep})[0]
			f.before = v.BeforeStart
			to.via = append(to.via, via{f, v.From})
		}
		out = append(out, to)
	}
	return out
}

func steps(from []defs.QueryStep) []follow {
	var out []follow
	for _, f := range from {
		out = append(out, follow{Link: f.Link, Reverse: f.Reverse, To: f.To, Depth: f.Depth, Where: f.Where, Without: paths(f.Without)})
	}
	return out
}

func paths(from [][]defs.QueryStep) [][]follow {
	var out [][]follow
	for _, path := range from {
		out = append(out, steps(path))
	}
	return out
}

// StoredQuery는 GET /v1/queries/{name}. 부르는 쪽은 이름과 파라미터만 정함. 규칙은 docs/design/stored-queries.md에 있음.
func StoredQuery(bots Bots, stored Stored, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearer(r)
		if !ok {
			refuse(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		name, limit := r.PathValue("name"), queryTimeout
		q, known := stored.queries[name]
		if known {
			limit = time.Duration(q.TimeoutSeconds) * time.Second
		}
		ctx, cancel := context.WithTimeout(r.Context(), limit)
		defer cancel()
		var result any
		err := bots.As(ctx, token, authz.ScopeQuery, name, func(tx pgx.Tx, s authz.Subject, _ authz.Claims) error {
			if !known {
				return refusal{status: http.StatusNotFound, code: "unknown_query"}
			}
			given, err := single(r.URL.RawQuery)
			if err != nil {
				return err
			}
			p, err := stored.plan(q, given)
			if err != nil {
				return err
			}
			result, err = p.run(ctx, tx, s)
			return err
		})
		if err != nil {
			refuseQuery(ctx, w, err, log.With("query", name))
			return
		}
		reply(w, http.StatusOK, result)
	})
}

// single은 쿼리 문자열을 읽음. 이름이 겹치면 어느 값을 쓸지 모르므로 거부함.
func single(raw string) (map[string]string, error) {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return nil, bad("쿼리 문자열을 읽지 못함")
	}
	given := map[string]string{}
	for name, v := range values {
		if len(v) != 1 {
			return nil, bad("같은 파라미터를 두 번 적음")
		}
		given[name] = v[0]
	}
	return given, nil
}

func bearer(r *http.Request) (token string, ok bool) {
	token, ok = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token, ok && token != ""
}
