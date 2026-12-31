//go:build integration

package api

import (
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/internal/pgtest"
)

func TestDailyCountsPostgres(t *testing.T) {
	pgtest.Deploy(t)
	api, admin := connect(t, "ontology_api"), connect(t, "")
	e := env{T: t, api: api, admin: admin}
	ask := func(db *pgxpool.Pool, day string) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "/v1/daily-counts?day="+day, nil)
		reqauth.Sign(r, nil, dailyCaller, testKey(t, "0b"), time.Now())
		w := httptest.NewRecorder()
		DailyCounts(db, map[string][]reqauth.Key{dailyCaller: {testKey(t, "0b")}}, slog.New(slog.NewTextHandler(t.Output(), nil))).ServeHTTP(w, r)
		var sorted any // 봇의 순서는 정해져 있지 않음
		if err := json.Unmarshal(w.Body.Bytes(), &sorted); err != nil {
			t.Fatalf("응답 %d %s: %v", w.Code, w.Body, err)
		}
		body, err := json.Marshal(sorted, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		return w.Code, string(body)
	}
	is := func(what, day string, status int, want string) {
		t.Helper()
		if code, body := ask(api, day); code != status || body != want {
			t.Errorf("%s: 응답 %d %s, 기대값 %d %s", what, code, body, status, want)
		}
	}
	day := time.Now().UTC().AddDate(0, 0, -2).Truncate(24 * time.Hour)
	name, next := day.Format(time.DateOnly), day.AddDate(0, 0, 1)
	is("아무것도 없는 날", name, 200, `{"bot_runs":{},"day":"`+name+`","proposals":{}}`)

	span := func(trace, id, parent, bot string, at time.Time) {
		e.exec(`INSERT INTO bot_run_span SELECT (jsonb_populate_record(NULL::bot_run_span, jsonb_build_object('model', '', 'trigger', 'human', 'task_key', 't',
			'execution_status', 'success', 'data_scope', 'internal', 'prompt_version', '', 'latency_ms', 1)
			|| jsonb_build_object('trace_id', $1::text, 'span_id', $2::text, 'parent_id', $3::text, 'bot', $4::text, 'started_at', $5::timestamptz, 'ended_at', $5::timestamptz))).*`, trace, id, parent, bot, at)
	}
	run := func(trace, bot, markings string) {
		e.object("bot_run", "bot_run:"+trace, markings, `{"bot": "`+bot+`"}`)
	}
	// 하루의 양 끝. 비공개와 고객 데이터의 실행도 셈
	for trace, at := range map[string]time.Time{"before": day.Add(-time.Microsecond), "first": day, "last": next.Add(-time.Microsecond), "after": next} {
		run(trace, "review-bot", "{data:customer,repo:closed}")
		span(trace, "1", "", "review-bot", at)
	}
	// 재시도는 같은 trace라 하나. 모델 단계, 자식 실행, 같은 trace에 붙은 다른 봇의 기록은 세지 않음
	span("last", "2", "", "review-bot", day.Add(time.Hour))
	span("last", "3", "1", "", day.Add(time.Hour))
	span("last", "4", "1", "bot-approval", day.Add(time.Hour))
	span("before", "2", "", "bot-guard", day.Add(time.Hour))
	run("child", "ops-board", "{}")
	span("child", "1", "outside", "ops-board", day)
	// span은 받았지만 BotRun을 쓰지 못한 실행. 대사가 찾아야 함
	span("lost", "1", "", "ops-board", day)

	proposal := func(id, by, at string, markings string) {
		e.exec(`INSERT INTO obj_proposal (id, source_system, source_version, observed_at, markings, action_type, requested_by)
			VALUES ('proposal:' || $1, 'action', '1', $2::timestamptz, $3::text::text[], 'block_ip', $4)`, id, at, markings, by)
	}
	proposal("before", "bot:ops-board", day.Add(-time.Microsecond).Format(time.RFC3339Nano), "{}")
	proposal("first", "bot:ops-board", day.Format(time.RFC3339Nano), "{security}")
	proposal("last", "bot:ops-board", next.Add(-time.Microsecond).Format(time.RFC3339Nano), "{repo:closed}")
	proposal("after", "bot:ops-board", next.Format(time.RFC3339Nano), "{}")
	proposal("person", "person:1", day.Format(time.RFC3339Nano), "{}")
	proposal("refused", "bot:work-bot", day.Format(time.RFC3339Nano), "{}")
	proposal("failed", "bot:review-bot", day.Format(time.RFC3339Nano), "{}")
	e.exec("INSERT INTO proposal_event (id, proposal, status, refusal, actor, occurred_at) VALUES ('proposal_event:1', 'proposal:refused', 'refused', 'limit:per_day', 'svc:ontology', now())")
	e.exec("INSERT INTO proposal_event (id, proposal, status, refusal, actor, occurred_at) VALUES ('proposal_event:2', 'proposal:failed', 'failed', 'sign_failed', 'svc:approval', now())")
	is("하루", name, 200, `{"bot_runs":{"review-bot":2},"day":"`+name+`","proposals":{"ops-board":2,"review-bot":1}}`)

	// 끝나지 않은 날과 실행이 지워졌을 수 있는 날은 일부만 셀 수 있어 거부함
	refused := `{"code":"day_not_countable"}`
	is("오늘", time.Now().UTC().Format(time.DateOnly), 409, refused)
	is("앞날", time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly), 409, refused)
	expired := time.Now().UTC().AddDate(0, -13, 0)
	is("보관 기간이 지난 날", expired.AddDate(0, 0, -4).Format(time.DateOnly), 409, refused)
	kept := expired.AddDate(0, 0, 4).Format(time.DateOnly)
	is("보관 기간 안의 날", kept, 200, `{"bot_runs":{},"day":"`+kept+`","proposals":{}}`)

	pgtest.Denied(t, "ontology_api", "SELECT FROM bot_run_span")
	pgtest.Denied(t, "ontology_analyst", "SELECT * FROM daily_counts('"+name+"')")
	closed, err := pgxpool.New(t.Context(), "postgres://ontology_api@127.0.0.1:1/ontology?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closed.Close)
	if code, body := ask(closed, name); code != 503 || !strings.Contains(body, "daily_counts_unavailable") {
		t.Errorf("DB에 닿지 못함: 응답 %d %s", code, body)
	}
}
