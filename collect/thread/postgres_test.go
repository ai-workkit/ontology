//go:build integration

package thread

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/collect/core"
	"ontology/internal/pgtest"
)

type env struct {
	*testing.T
	sync, api, admin *pgxpool.Pool
	slack            *fakeSlack
	source           *Source
}

func TestPostgres(t *testing.T) {
	pgtest.Deploy(t)
	sync, api, admin := connect(t, "ontology_sync"), connect(t, "ontology_api"), connect(t, "")
	for name, test := range map[string]func(env){
		"스레드는_하나":   testOnce,
		"방의_사람만_봄":  testVisible,
		"실패하면_그대로":  testFailure,
		"늦게_온_목록":   testLate,
		"하루가_지난_목록": testExpiry,
		"계정과_사람":    testAccounts,
		"권한":        testPrivileges,
	} {
		t.Run(name, func(t *testing.T) {
			slack, source := newSlack(t)
			e := env{t, sync, api, admin, slack, source}
			e.exec("TRUNCATE channel_access, obj_thread, obj_thread_history, obj_person")
			test(e)
		})
	}
}

func connect(t *testing.T, user string) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig("")
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = pgtest.Database
	if user != "" {
		config.ConnConfig.User, config.ConnConfig.Password = user, pgtest.Password
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func (e env) exec(sql string, args ...any) {
	e.Helper()
	if _, err := e.admin.Exec(e.Context(), sql, args...); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
}

// query는 첫 열을 쉼표로 이은 글.
func (e env) query(sql string, args ...any) string {
	e.Helper()
	rows, err := e.admin.Query(e.Context(), sql, args...)
	if err != nil {
		e.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
	return strings.Join(got, ",")
}

func (e env) person(name, account string) {
	e.Helper()
	e.exec("INSERT INTO obj_person (id, source_system, source_version, observed_at, markings, slack_user_id, active) VALUES ($1, 'idp', '1', now(), '{}', $2, true)", "person:"+name, account)
}

// receive는 이벤트 하나를 수집기처럼 처리함.
func (e env) receive(event core.Event) {
	e.Helper()
	refs, err := e.source.Refs(event)
	if err != nil {
		e.Fatal(err)
	}
	for _, ref := range refs {
		if _, err := core.NewStore(e.sync).Sync(e.Context(), e.source, ref); err != nil {
			e.Fatal(err)
		}
	}
}

// access는 구성원의 목록을 한 번 맞춤. 로그에 방의 이름과 계정이 없는지도 봄.
func (e env) access(want Report) {
	e.Helper()
	var log bytes.Buffer
	got, err := e.source.SyncAccess(e.Context(), e.sync, slog.New(slog.NewJSONHandler(&log, nil)))
	if err != nil || got != want {
		e.Errorf("결과 %+v, %v. 기대값 %+v", got, err, want)
	}
	if text := log.String(); strings.Contains(text, secret) || strings.Contains(text, `"U`) || strings.Contains(text, token) {
		e.Errorf("로그에 남기지 않을 값이 있음: %s", text)
	}
}

// sees는 사람의 표지로 API의 역할이 읽은 스레드의 수.
func (e env) sees(person string, want int) {
	e.Helper()
	var got int
	err := pgx.BeginFunc(e.Context(), e.api, func(tx pgx.Tx) error {
		if _, err := tx.Exec(e.Context(), "SELECT set_config('ontology.subject', $1, true)", "person:"+person); err != nil {
			return err
		}
		return tx.QueryRow(e.Context(), "SELECT count(*) FROM obj_thread").Scan(&got)
	})
	if err != nil {
		e.Fatal(err)
	}
	if got != want {
		e.Errorf("%s이 본 스레드 %d개, 기대값 %d개", person, got, want)
	}
}

const state = "SELECT concat_ws(' ', id, started_at = to_timestamp(1800000000.0001), extract(epoch FROM last_at)::bigint, answered, bot_replies, markings::text, deleted_at IS NOT NULL) FROM obj_thread"

func testOnce(e env) {
	const r1, r2 = "1800000100.000000", "1800000200.000000"
	key := room + "/" + root
	is := func(what, rest string) {
		e.Helper()
		if got, want := e.query(state), "thread:"+key+" t "+rest; got != want {
			e.Errorf("%s: %q, 기대값 %q", what, got, want)
		}
	}
	e.slack.threads[key] = []map[string]any{post(root, "U1")}
	first, reply := event(nil), event(map[string]any{"ts": r1, "thread_ts": root})
	e.receive(first)
	is("첫 글", "1800000000 f 0 {channel:C0ROOM} f")
	e.slack.threads[key] = []map[string]any{post(root, "U1"), bot(r1), post(r2, "U2")}
	e.receive(reply)
	is("답", "1800000200 t 1 {channel:C0ROOM} f")
	row := "SELECT (to_jsonb(t) - 'observed_at')::text FROM obj_thread t"
	before := e.query(row)
	for range 2 {
		e.receive(first)
		e.receive(reply)
	}
	if after := e.query(row); after != before {
		e.Errorf("같은 이벤트를 다시 받은 뒤 %s, 앞의 행 %s", after, before)
	}
	// 마지막 글을 지우면 앞의 상태로 돌아감
	e.slack.threads[key] = []map[string]any{post(root, "U1"), bot(r1)}
	e.receive(event(map[string]any{"ts": "1800000300.000000", "subtype": "message_deleted", "deleted_ts": r2, "previous_message": map[string]any{"thread_ts": root}}))
	is("답을 지움", "1800000100 f 1 {channel:C0ROOM} f")
	delete(e.slack.threads, key)
	e.receive(event(map[string]any{"ts": "1800000400.000000", "subtype": "message_deleted", "deleted_ts": root}))
	if got := e.query("SELECT (deleted_at IS NOT NULL)::text FROM obj_thread"); got != "true" {
		e.Errorf("스레드를 지움: %s", got)
	}
	for _, table := range []string{"obj_thread", "obj_thread_history"} {
		if got := e.query("SELECT coalesce(string_agg(t::text, ' '), '') FROM " + table + " t"); got == "" || strings.Contains(got, secret) || strings.Contains(got, "U1") || strings.Contains(got, "U2") {
			e.Errorf("%s에 남은 것 %s", table, got)
		}
	}
}

func testVisible(e env) {
	e.person("in", "U1")
	e.person("out", "U2")
	e.slack.threads[room+"/"+root] = []map[string]any{post(root, "U1")}
	e.receive(event(nil))
	e.sees("in", 0) // 구성원을 아직 모름
	e.slack.members[room] = []string{"U1", "U0BOT"}
	e.slack.members["G0OTHER"] = []string{"U2", "U0BOT", "U7"}
	e.access(Report{Channels: 2, Unlinked: 3})
	e.sees("in", 1)
	e.sees("out", 0)
	e.sees("nobody", 0)
	e.slack.members[room] = []string{"U2", "U0BOT", "U1"} // 새 사람이 들어옴. 둘째 쪽까지 읽음
	e.access(Report{Channels: 2, Unlinked: 3})
	e.sees("in", 1)
	e.sees("out", 1)
	e.slack.members[room] = []string{"U2"} // 나간 사람은 바로 못 봄
	e.access(Report{Channels: 2, Unlinked: 2})
	e.sees("in", 0)
	e.exec("UPDATE obj_thread SET markings = '{}'")
	e.sees("out", 0) // 방의 표지가 빠진 스레드
}

func testFailure(e env) {
	e.person("a", "U1")
	e.person("b", "U2")
	e.slack.threads[room+"/"+root] = []map[string]any{post(root, "U1")}
	e.receive(event(nil))
	e.slack.members[room] = []string{"U1"}
	e.access(Report{Channels: 1})
	const all = "SELECT a::text FROM channel_access a"
	before := e.query(all)

	e.slack.members[room] = []string{"U2", "U0BOT", "U3"}
	refuse := func(w http.ResponseWriter, cursor string) bool {
		if cursor == "" {
			return false
		}
		send(w, map[string]any{"ok": false, "error": "not_in_channel"})
		return true
	}
	e.slack.fail["conversations.members"] = refuse
	e.access(Report{Channels: 1, Failed: 1})
	e.slack.fail["conversations.members"] = nil
	e.slack.members[room] = []string{}
	e.access(Report{Channels: 1, Failed: 1})
	e.slack.fail["users.conversations"] = func(w http.ResponseWriter, _ string) bool { return refuse(w, "1") }
	if _, err := e.source.SyncAccess(e.Context(), e.sync, slog.New(slog.DiscardHandler)); !errors.Is(err, slackError("not_in_channel")) {
		e.Errorf("방의 목록을 읽지 못함: %v", err)
	}
	if after := e.query(all); after != before {
		e.Errorf("실패한 뒤 %s, 앞의 목록 %s", after, before)
	}
	e.sees("a", 1)
	e.sees("b", 0)
}

const save = "SELECT save_channel_access($1, $2, now() + $3::text::interval)"

// 넓은 목록을 먼저 읽고 늦게 저장해도 그 사이에 거둔 권한이 돌아오지 않음.
func testLate(e env) {
	e.person("a", "U1")
	e.person("b", "U2")
	channel := "channel:" + room
	e.exec(save, channel, []string{"U1"}, "0")
	var linked *int
	if err := e.admin.QueryRow(e.Context(), save, channel, []string{"U1", "U2"}, "-1 minute").Scan(&linked); err != nil || linked != nil {
		e.Errorf("늦은 저장: %v, %v", linked, err)
	}
	readers := func(want string) {
		e.Helper()
		if got := e.query("SELECT readers::text FROM channel_access"); got != want {
			e.Errorf("구성원 %s, 기대값 %s", got, want)
		}
	}
	readers("{person:a}")
	// 앞선 시계가 적은 시각이 뒤의 저장을 막지 못함
	e.exec(save, channel, []string{"U1", "U2"}, "1 hour")
	e.exec(save, channel, []string{"U1"}, "0")
	readers("{person:a}")

	// Slack이 답하는 사이에 저장된 새 목록을 덮지 않음
	e.slack.members[room] = []string{"U1", "U2"}
	e.slack.fail["conversations.members"] = func(http.ResponseWriter, string) bool {
		e.exec(save, channel, []string{"U2"}, "0")
		return false
	}
	e.access(Report{Channels: 1})
	readers("{person:b}")
}

func testExpiry(e env) {
	e.person("a", "U1")
	e.slack.threads[room+"/"+root] = []map[string]any{post(root, "U1")}
	e.receive(event(nil))
	for ago, want := range map[string]int{"-23 hours": 1, "-24 hours -1 second": 0} {
		e.exec("TRUNCATE channel_access")
		e.exec(save, "channel:"+room, []string{"U1"}, ago)
		e.sees("a", want)
	}
}

func testAccounts(e env) {
	e.person("a", "U1")
	e.person("twin1", "U2")
	e.person("twin2", "U2")
	e.person("left", "U3")
	e.exec("UPDATE obj_person SET deleted_at = now() WHERE id = 'person:left'")
	e.slack.members[room] = []string{"U1", "U2", "U3"}
	e.access(Report{Channels: 1, Unlinked: 2})
	if got := e.query("SELECT readers::text FROM channel_access"); got != "{person:a}" {
		e.Errorf("구성원 %s", got)
	}
}

func testPrivileges(e env) {
	for _, sql := range []string{
		"SELECT * FROM channel_access", "SELECT * FROM fresh_channel_access",
		"INSERT INTO channel_access VALUES ('channel:C1', '{}', now())", "UPDATE channel_access SET readers = '{}'", "DELETE FROM channel_access",
	} {
		for _, role := range []string{"ontology_api", "ontology_analyst", "ontology_derive"} {
			pgtest.Denied(e.T, role, sql)
		}
		pgtest.Denied(e.T, "ontology_sync", "BEGIN; SET LOCAL ROLE ontology_sync_slack; "+sql)
	}
	call := fmt.Sprintf("SELECT save_channel_access('channel:C1', '{}', '%s')", time.Now().Format(time.RFC3339))
	pgtest.Denied(e.T, "ontology_api", call)
	for _, role := range []string{"ontology_sync_github", "ontology_sync_doc", "ontology_sync_idp"} {
		pgtest.Denied(e.T, "ontology_sync", "BEGIN; SET LOCAL ROLE "+role+"; "+call)
	}
}
