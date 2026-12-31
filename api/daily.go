package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxDailyBody = 4 << 10 // 본문은 없어도 서명이 본문을 덮어 읽음
	dailyTimeout = 10 * time.Second
	dailyCaller  = "bot-record"
)

// dailyCounts의 모양은 bot-record의 reconcile-daily가 -ontology-file로 읽는 것과 같음.
type dailyCounts struct {
	Day       string           `json:"day"`
	BotRuns   map[string]int64 `json:"bot_runs"`
	Proposals map[string]int64 `json:"proposals"`
}

// DailyCounts는 GET /v1/daily-counts. db는 ontology_api로 접속한 풀.
// 표지와 상관없이 세므로 봇 이름과 수 말고는 돌려주지 않음. 규칙은 docs/design/daily-counts.md에 있음.
func DailyCounts(db *pgxpool.Pool, keys map[string][]reqauth.Key, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := signedBody(w, r, keys, dailyCaller, maxDailyBody); !ok {
			return
		}
		given, err := single(r.URL.RawQuery)
		day, wrong := time.Parse(time.DateOnly, given["day"])
		if err != nil || wrong != nil || len(given) != 1 {
			refuse(w, http.StatusBadRequest, "bad_request")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), dailyTimeout)
		defer cancel()
		counts, err := countDay(ctx, db, day)
		if e, ok := errors.AsType[*pgconn.PgError](err); ok && e.Code == "55000" { // daily_counts()가 모두 셀 수 없는 날에 냄
			refuse(w, http.StatusConflict, "day_not_countable")
			return
		}
		if err != nil {
			log.ErrorContext(ctx, "하루 수를 세지 못함", "error", err)
			refuse(w, http.StatusServiceUnavailable, "daily_counts_unavailable")
			return
		}
		reply(w, http.StatusOK, counts)
	})
}

func countDay(ctx context.Context, db *pgxpool.Pool, day time.Time) (dailyCounts, error) {
	out := dailyCounts{Day: day.Format(time.DateOnly), BotRuns: map[string]int64{}, Proposals: map[string]int64{}}
	rows, err := db.Query(ctx, "SELECT kind, bot, count FROM daily_counts($1)", day)
	if err != nil {
		return dailyCounts{}, err
	}
	var kind, bot string
	var n int64
	_, err = pgx.ForEachRow(rows, []any{&kind, &bot, &n}, func() error {
		counts := out.BotRuns
		if kind == "proposal" {
			counts = out.Proposals
		}
		counts[bot] = n
		return nil
	})
	return out, err
}
