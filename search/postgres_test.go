//go:build integration

package search_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/authz"
	"ontology/internal/pgtest"
	"ontology/search"
	"ontology/search/searchtest"
)

func TestPostgres(t *testing.T) {
	pgtest.Deploy(t)
	admin, derive, api := connect(t, ""), connect(t, "ontology_derive"), connect(t, "ontology_api")
	for name, test := range map[string]func(env){
		"트리거":         testTriggers,
		"수집기의_쓰기":     testCollectorWrite,
		"한_행":         testOneRow,
		"두_번_반영":      testTwice,
		"늦은_커밋":       testLateCommit,
		"반영하는_사이의_변경": testChangedMeanwhile,
		"쓰는_중인_행":     testLockedRow,
		"엔진_장애":       testOutage,
		"문서_거부":       testRejected,
		"두_색인기":       testTwoIndexers,
		"접속_끊김":       testLostConnection,
		"지연":          testLag,
		"재색인":         testReindex,
		"재색인_도중의_변경":  testReindexMeanwhile,
		"재색인_실패":      testReindexFails,
		"두_재색인":       testTwoReindexes,
		"찾기_표지":       testFindMarkings,
		"찾기_늦은_색인":    testFindStale,
		"찾기_수":        testFindCounts,
		"찾기_거부":       testFindRejects,
		"정확_일치":       testExact,
		"정확_일치의_인덱스":  testExactIndexes,
		"멈춘_엔진":       testEngineDown,
		"느린_엔진":       testEngineSlow,
		"끝난_요청":       testRequestOver,
	} {
		t.Run(name, func(t *testing.T) {
			e := env{t, admin, derive, api, &searchtest.Memory{}}
			e.exec(`TRUNCATE obj_alert, obj_bot, obj_doc, obj_endpoint, obj_incident, obj_issue, obj_pull_request, obj_repo, obj_service, obj_team, obj_unit,
				obj_person, link_member_of, link_issue_in, repo_access, search_outbox`)
			test(e)
		})
	}
}

type env struct {
	*testing.T
	admin, derive, api *pgxpool.Pool
	engine             *searchtest.Memory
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

func (e env) want(what, sql string, want ...string) {
	e.Helper()
	rows, err := e.admin.Query(e.Context(), sql)
	if err != nil {
		e.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.Fatal(err)
	}
	if !slices.Equal(got, want) {
		e.Errorf("%s: %q, 기대값 %q", what, got, want)
	}
}

const poll = 20 * time.Millisecond

const pending = "SELECT object_id FROM search_outbox ORDER BY seq"

// put은 표지와 제목이 있는 문서를 넣거나 고침.
func (e env) put(id, title string, markings ...string) {
	e.Helper()
	e.exec(`INSERT INTO obj_doc (id, source_system, source_version, observed_at, markings, title) VALUES ($1, 'test', '1', now(), $2, $3)
		ON CONFLICT (id) DO UPDATE SET title = excluded.title, markings = excluded.markings`, id, append([]string{}, markings...), title)
}

func (e env) indexer() *search.Indexer {
	x := search.NewIndexer(e.derive, e.engine, slog.New(slog.DiscardHandler))
	x.SetPoll(poll)
	return x
}

// step은 한 묶음을 반영함.
func (e env) step() (n int, err error) {
	e.Helper()
	conn, err := e.derive.Acquire(e.Context())
	if err != nil {
		e.Fatal(err)
	}
	defer conn.Release()
	return e.indexer().Step(e.Context(), conn.Conn())
}

func (e env) index(want int) {
	e.Helper()
	if n, err := e.step(); err != nil || n != want {
		e.Errorf("반영한 행 %d개, %v, 기대값 %d개", n, err, want)
	}
}

// has는 엔진에 든 문서의 제목. 표지를 거르지 않음.
func (e env) has(want ...string) {
	e.Helper()
	if got := e.engine.Titles(); !slices.Equal(got, want) {
		e.Errorf("엔진의 문서 %q, 기대값 %q", got, want)
	}
}

// 색인하는 속성, 표지, 삭제가 바뀔 때만 아웃박스에 적힘.
func testTriggers(e env) {
	var names []string
	for name, k := range search.Indexed() {
		names = append(names, k.Table)
		e.exec("TRUNCATE search_outbox")
		one := func(what, sql string, want ...string) {
			e.Helper()
			e.exec("DELETE FROM search_outbox")
			e.exec(sql)
			e.want(name+" "+what, "SELECT object_id || ' ' || kind FROM search_outbox", want...)
		}
		row := "x:1 " + k.Table
		one("넣기", fmt.Sprintf("INSERT INTO %s (id, source_system, source_version, observed_at, markings) VALUES ('x:1', 'test', '1', now(), '{}')", k.Table), row)
		one("색인하지 않는 값", fmt.Sprintf("UPDATE %s SET observed_at = now(), source_version = '2'", k.Table))
		for _, column := range k.Texts {
			one(column, fmt.Sprintf("UPDATE %s SET %s = 'a'", k.Table, column), row)
			one(column+" 그대로", fmt.Sprintf("UPDATE %s SET %s = 'a'", k.Table, column))
		}
		for _, column := range append([]string{"markings"}, k.Lists...) {
			one(column, fmt.Sprintf("UPDATE %s SET %s = '{a}'", k.Table, column), row)
		}
		one("삭제 표시", fmt.Sprintf("UPDATE %s SET deleted_at = now()", k.Table), row)
		one("행 지우기", "DELETE FROM "+k.Table, row)
	}
	e.want("색인하지 않는 유형의 트리거", "SELECT tgrelid::regclass::text FROM pg_trigger WHERE tgfoid = 'queue_search'::regproc AND tgrelid::regclass::text <> ALL ('{"+
		strings.Join(names, ",")+"}')")
}

// 객체를 쓰는 역할은 아웃박스의 권한이 없어도 됨.
func testCollectorWrite(e env) {
	tx, err := connect(e.T, "ontology_sync").Begin(e.Context())
	if err != nil {
		e.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.Context()) }()
	if _, err := tx.Exec(e.Context(), "SET LOCAL ROLE ontology_sync_issue"); err != nil {
		e.Fatal(err)
	}
	if _, err := tx.Exec(e.Context(), "INSERT INTO obj_issue (id, source_system, source_version, observed_at, markings, title) VALUES ('issue:1', 'github', '1', now(), '{}', '제목')"); err != nil {
		e.Fatal(err)
	}
	if err := tx.Commit(e.Context()); err != nil {
		e.Fatal(err)
	}
	e.want("수집기가 쓴 객체", pending, "issue:1")
}

func testOneRow(e env) {
	e.put("doc:a", "처음")
	e.exec("UPDATE search_outbox SET queued_at = '2026-01-01', attempts = 3, due_at = 'infinity'")
	e.put("doc:b", "다른 문서")
	e.put("doc:a", "바뀜")
	e.want("합쳐진 행", pending, "doc:b", "doc:a")
	e.want("첫 변경의 시각과 처음부터 다시 세는 시도", `SELECT concat_ws(' ', (queued_at = '2026-01-01')::text, attempts, (due_at <= clock_timestamp())::text)
		FROM search_outbox WHERE object_id = 'doc:a'`, "true 0 true")
	e.index(2)
	e.has("바뀜", "다른 문서")
	e.want("반영한 뒤", pending)
	e.index(0)

	e.exec("UPDATE obj_doc SET deleted_at = now() WHERE id = 'doc:a'")
	e.exec("DELETE FROM obj_doc WHERE id = 'doc:b'")
	e.index(2)
	e.has()
}

// 엔진에는 반영했는데 아웃박스를 정리하지 못하고 죽음. 같은 행을 다시 반영해도 같음.
func testTwice(e env) {
	e.put("doc:a", "남음")
	e.put("doc:b", "지워짐")
	e.exec("DELETE FROM obj_doc WHERE id = 'doc:b'")
	e.exec("CREATE TABLE before_crash AS SELECT * FROM search_outbox")
	defer e.exec("DROP TABLE before_crash")
	e.index(2)
	e.has("남음")
	e.exec("INSERT INTO search_outbox SELECT * FROM before_crash")
	e.index(2)
	e.has("남음")
	e.want("정리한 뒤", pending)
}

// 번호를 먼저 받은 트랜잭션이 나중에 커밋해도 잃지 않음.
func testLateCommit(e env) {
	tx, err := e.admin.Begin(e.Context())
	if err != nil {
		e.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.Context()) }()
	if _, err := tx.Exec(e.Context(), "INSERT INTO obj_doc (id, source_system, source_version, observed_at, markings, title) VALUES ('doc:late', 'test', '1', now(), '{}', '늦음')"); err != nil {
		e.Fatal(err)
	}
	e.put("doc:early", "이름")
	e.index(1)
	if err := tx.Commit(e.Context()); err != nil {
		e.Fatal(err)
	}
	e.index(1)
	e.has("이름", "늦음")
}

func testChangedMeanwhile(e env) {
	e.put("doc:a", "처음")
	e.put("doc:b", "그대로")
	e.engine.Before = func(context.Context, []search.Change) error { // 엔진이 답하는 동안 수집기가 기다리지 않고 씀
		e.engine.Before = nil
		ctx, cancel := context.WithTimeout(e.Context(), 5*time.Second)
		defer cancel()
		_, err := e.admin.Exec(ctx, "UPDATE obj_doc SET title = '나중' WHERE id = 'doc:a'")
		return err
	}
	e.index(2)
	e.want("그 사이에 바뀐 객체", pending, "doc:a")
	e.index(1)
	e.has("나중", "그대로")
}

// 반영을 마친 행을 다른 트랜잭션이 쓰고 있으면 기다리지 않고 남겨 둠.
func testLockedRow(e env) {
	e.put("doc:a", "처음")
	e.put("doc:b", "그대로")
	tx, err := e.admin.Begin(e.Context())
	if err != nil {
		e.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.Context()) }()
	if _, err := tx.Exec(e.Context(), "UPDATE obj_doc SET title = '쓰는 중' WHERE id = 'doc:a'"); err != nil {
		e.Fatal(err)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(e.Context(), 5*time.Second)
	defer cancel()
	conn, err := e.derive.Acquire(ctx)
	if err != nil {
		e.Fatal(err)
	}
	if n, err := e.indexer().Step(ctx, conn.Conn()); err != nil || n != 2 {
		e.Errorf("반영한 행 %d개, %v (%v)", n, err, time.Since(start))
	}
	conn.Release()
	e.want("쓰는 중인 객체", pending, "doc:a")
	if err := tx.Commit(e.Context()); err != nil {
		e.Fatal(err)
	}
	e.index(1)
	e.has("쓰는 중", "그대로")
}

func testOutage(e env) {
	e.put("doc:a", "처음")
	down := errors.New("연결 거부")
	e.engine.Before = func(context.Context, []search.Change) error { return down }
	if _, err := e.step(); !errors.Is(err, search.ErrEngine) || !errors.Is(err, down) {
		e.Errorf("엔진의 오류 %v", err)
	}
	e.want("남은 행", "SELECT concat_ws(' ', object_id, attempts, (due_at <= clock_timestamp())::text) FROM search_outbox", "doc:a 0 true")

	// Run은 멈추지 않고 다시 함
	failures := 3
	e.engine.Before = func(context.Context, []search.Change) error {
		if failures--; failures >= 0 {
			return down
		}
		return nil
	}
	stop := e.run()
	e.eventually("다시 반영함", func() bool { return len(e.engine.Titles()) == 1 })
	if err := stop(); err != nil {
		e.Errorf("정상 종료: %v", err)
	}
}

func testRejected(e env) {
	e.put("doc:bad", "거부")
	e.put("doc:good", "받음")
	e.engine.Reject = func(c search.Change) error {
		if c.ID == "doc:bad" {
			return errors.New("형식 오류")
		}
		return nil
	}
	e.index(2)
	e.has("받음")
	e.want("미룬 행", "SELECT concat_ws(' ', object_id, attempts, (due_at > clock_timestamp())::text) FROM search_outbox", "doc:bad 1 true")
	e.index(0)
	e.exec("UPDATE search_outbox SET attempts = 40, due_at = now()")
	e.index(1)
	e.want("미루는 시간의 상한", "SELECT (due_at - clock_timestamp() BETWEEN interval '9 minutes' AND interval '10 minutes')::text FROM search_outbox", "true")
	e.engine.Reject = nil
	e.put("doc:bad", "고침") // 객체가 바뀌면 기다리지 않음
	e.index(1)
	e.has("고침", "받음")
}

func testTwoIndexers(e env) {
	stopFirst := e.run()
	e.put("doc:a", "첫째가 함")
	e.eventually("첫 색인기", func() bool { return len(e.engine.Titles()) == 1 })
	second := env{e.T, e.admin, e.derive, e.api, &searchtest.Memory{}}
	stopSecond := second.run()
	for n := range 30 { // 둘째가 접속한 뒤에도 이어지게 나눠 씀
		e.put(fmt.Sprintf("doc:b%d", n), "이것도")
		time.Sleep(poll)
	}
	e.eventually("첫 색인기가 계속함", func() bool { return len(e.engine.Titles()) == 31 })
	second.has()
	if err := stopFirst(); err != nil {
		e.Error(err)
	}
	e.put("doc:c", "둘째가 이어받음")
	e.eventually("이어받음", func() bool { return len(second.engine.Titles()) == 1 })
	if err := stopSecond(); err != nil {
		e.Error(err)
	}
}

// 접속이 끊기면 잠금도 풀렸으므로 다시 잇지 않고 멈춤.
func testLostConnection(e env) {
	ctx, cancel := context.WithTimeout(e.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.indexer().Run(ctx) }()
	const held = "SELECT count(*)::text FROM pg_locks l JOIN pg_stat_activity a USING (pid) WHERE l.locktype = 'advisory' AND a.usename = 'ontology_derive'"
	e.eventually("잠금", func() bool {
		var n string
		return e.admin.QueryRow(e.Context(), held).Scan(&n) == nil && n == "1"
	})
	e.exec("SELECT pg_terminate_backend(pid) FROM pg_locks l JOIN pg_stat_activity a USING (pid) WHERE l.locktype = 'advisory' AND a.usename = 'ontology_derive'")
	if err := <-done; err == nil || ctx.Err() != nil {
		e.Errorf("접속이 끊긴 뒤 %v", err)
	}
}

// run은 색인기를 띄우고 멈추는 함수를 돌려줌.
func (e env) run() (stop func() error) {
	ctx, cancel := context.WithCancel(e.Context())
	done := make(chan error, 1)
	go func() { done <- e.indexer().Run(ctx) }()
	return func() error { cancel(); return <-done }
}

func (e env) eventually(what string, ok func() bool) {
	e.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			e.Fatalf("%s: 10초 안에 되지 않음", what)
		}
	}
}

func (e env) reindex(want int) error {
	e.Helper()
	search.SetCopyWait(time.Millisecond)
	n, err := search.Reindex(e.Context(), e.derive, e.engine, slog.New(slog.DiscardHandler))
	if n != want {
		e.Errorf("옮긴 객체 %d개, %v, 기대값 %d개", n, err, want)
	}
	return err
}

func testReindex(e env) {
	e.put("doc:lost", "원본에서 사라짐")
	e.index(1)
	e.exec("DELETE FROM obj_doc")
	e.exec(`INSERT INTO obj_doc (id, source_system, source_version, observed_at, markings, title)
		SELECT format('doc:%s', i), 'test', '1', now(), '{}', '결제' FROM generate_series(1, 1001) i`)
	e.exec("UPDATE obj_doc SET deleted_at = now() WHERE id = 'doc:7'")
	e.exec("INSERT INTO obj_team (id, source_system, source_version, observed_at, markings, name) VALUES ('team:pay', 'idp', '1', now(), '{}', '결제')")
	e.exec("INSERT INTO obj_person (id, source_system, source_version, observed_at, markings) VALUES ('person:a', 'idp', '1', now(), '{}')")
	e.exec("TRUNCATE search_outbox") // 아웃박스가 생기기 전부터 있던 객체
	if err := e.reindex(1001); err != nil {
		e.Error(err)
	}
	titles := e.engine.Titles()
	if len(titles) != 1001 || slices.ContainsFunc(titles, func(s string) bool { return s != "결제" }) || e.engine.Indexes() != 1 {
		e.Errorf("문서 %d개, 색인 %d개", len(titles), e.engine.Indexes())
	}
	e.want("아웃박스에 넣지 않음", pending)
}

// 옮길 문서를 읽은 뒤, 새 색인에 쓰기 전에 객체가 바뀌고 색인기가 반영함.
func testReindexMeanwhile(e env) {
	e.put("doc:a", "처음")
	e.put("doc:b", "지워짐")
	e.put("doc:c", "반영을 기다림")
	e.index(3)
	e.engine.BeforeCopy = func(context.Context, []search.Change) error {
		e.engine.BeforeCopy = nil
		e.put("doc:a", "나중")
		e.exec("DELETE FROM obj_doc WHERE id = 'doc:b'")
		e.index(2)
		e.has("나중", "반영을 기다림") // 옮기는 동안에도 전의 색인으로 찾음
		e.put("doc:c", "아직 반영하지 않음")
		return nil
	}
	if err := e.reindex(3); err != nil {
		e.Error(err)
	}
	e.has("나중", "반영을 기다림")
	e.index(1)
	e.has("나중", "아직 반영하지 않음")
}

func testReindexFails(e env) {
	e.put("doc:a", "처음")
	e.index(1)
	calls, down := 0, errors.New("연결 거부")
	e.engine.BeforeCopy = func(context.Context, []search.Change) error {
		calls++
		return down
	}
	if err := e.reindex(0); !errors.Is(err, down) || calls != search.CopyAttempts {
		e.Errorf("%d번 해 봄: %v", calls, err)
	}
	e.engine.BeforeCopy = nil
	e.engine.Reject = func(c search.Change) error { return errors.New("형식 오류") }
	if err := e.reindex(0); err == nil || !strings.Contains(err.Error(), "doc:a") {
		e.Errorf("거부된 문서: %v", err)
	}
	e.engine.Reject = nil
	if e.engine.Indexes() != 1 {
		e.Errorf("실패한 뒤의 색인 %d개", e.engine.Indexes())
	}
	e.has("처음")

	calls = 0
	e.engine.BeforeCopy = func(context.Context, []search.Change) error {
		if calls++; calls < search.CopyAttempts {
			return down
		}
		return nil
	}
	if err := e.reindex(1); err != nil {
		e.Errorf("잠깐의 장애: %v", err)
	}
	e.has("처음")
}

func testTwoReindexes(e env) {
	e.put("doc:a", "처음")
	e.engine.BeforeCopy = func(context.Context, []search.Change) error {
		e.engine.BeforeCopy = nil
		if err := e.reindex(0); err == nil {
			e.Error("재색인 둘이 함께 돎")
		}
		return nil
	}
	if err := e.reindex(1); err != nil {
		e.Errorf("먼저 시작한 재색인: %v", err)
	}
	e.has("처음")
}

// people은 표지마다 한 사람. person:a는 team:a, person:b는 team:b의 구성원.
func (e env) people() {
	e.Helper()
	for _, name := range []string{"a", "b"} {
		e.exec("INSERT INTO obj_person (id, source_system, source_version, observed_at, markings, active) VALUES ($1, 'idp', '1', now(), '{}', true)", "person:"+name)
		e.exec("INSERT INTO obj_team (id, source_system, source_version, observed_at, markings) VALUES ($1, 'idp', '1', now(), '{}')", "team:"+name)
		e.exec("INSERT INTO link_member_of (from_id, to_id, source_version, observed_at) VALUES ($1, $2, '1', now())", "person:"+name, "team:"+name)
	}
}

func (e env) find(person string, r search.Request) (page search.Page, err error) {
	e.Helper()
	e.as(person, func(tx pgx.Tx, s authz.Subject) { page, err = search.Find(e.Context(), e.engine, tx, s, r) })
	return page, err
}

func (e env) as(person string, f func(pgx.Tx, authz.Subject)) {
	e.Helper()
	none := map[string][]string{}
	config := authz.Config{Roles: none, Markings: none}
	if err := authz.NewDecider(e.api, config).As(e.Context(), person, func(tx pgx.Tx, s authz.Subject) error {
		f(tx, s)
		return nil
	}); err != nil {
		e.Fatal(err)
	}
}

// finds는 결과의 ID와 제목이 want이고 더 있다고 하지 않는지 봄.
func (e env) finds(person, text string, want ...string) {
	e.Helper()
	page, err := e.find(person, search.Request{Text: text, Limit: 10})
	var got []string
	for _, r := range page.Results {
		got = append(got, r.ID+" "+r.Title)
	}
	if err != nil || page.More || !slices.Equal(got, want) {
		e.Errorf("%s의 %q: %q, 더 있음 %t, %v, 기대값 %q", person, text, got, page.More, err, want)
	}
}

func testFindMarkings(e env) {
	e.people()
	e.put("doc:1", "결제 공개")
	e.put("doc:2", "결제 a팀", "team:a")
	e.put("doc:3", "결제 두 팀", "team:a", "team:b")
	e.put("doc:4", "결제 보안", "security")
	e.exec("INSERT INTO obj_pull_request (id, source_system, source_version, observed_at, markings, title) VALUES ('pr:closed#1', 'github', '1', now(), '{}', '결제 표지 빠짐')")
	for n := 1; n > 0; {
		var err error
		if n, err = e.step(); err != nil {
			e.Fatal(err)
		}
	}
	e.finds("person:a", "결제", "doc:1 결제 공개", "doc:2 결제 a팀")
	e.finds("person:b", "결제", "doc:1 결제 공개")
	// 엔진이 표지를 전혀 거르지 않아도 새지 않음
	e.engine.Unfiltered = true
	e.finds("person:a", "결제", "doc:1 결제 공개", "doc:2 결제 a팀")
	e.finds("person:b", "결제", "doc:1 결제 공개")
}

// 표지, 삭제, 제목이 바뀌었는데 색인이 아직 옛 상태임.
func testFindStale(e env) {
	e.people()
	e.put("doc:1", "결제 하나")
	e.put("doc:2", "결제 둘")
	e.put("doc:3", "결제 셋")
	if _, err := e.step(); err != nil {
		e.Fatal(err)
	}
	e.finds("person:a", "결제", "doc:1 결제 하나", "doc:2 결제 둘", "doc:3 결제 셋")
	e.put("doc:1", "결제 하나", "team:b")
	e.exec("UPDATE obj_doc SET deleted_at = now() WHERE id = 'doc:2'")
	e.put("doc:3", "새 제목")
	e.finds("person:a", "결제", "doc:3 새 제목")
	if _, err := e.step(); err != nil {
		e.Fatal(err)
	}
	e.finds("person:a", "결제")
	e.finds("person:b", "결제", "doc:1 결제 하나")
}

// 볼 수 없는 문서가 아무리 많아도 결과의 수와 More가 달라지지 않음.
func testFindCounts(e env) {
	e.people()
	e.exec(`INSERT INTO obj_doc (id, source_system, source_version, observed_at, markings, title)
		SELECT format('doc:%s', to_char(i, 'FM000')), 'test', '1', now(), '{}', '결제' FROM generate_series(1, 250) i`)
	if _, err := e.step(); err != nil {
		e.Fatal(err)
	}
	e.exec("UPDATE obj_doc SET markings = '{team:b}' WHERE id <> ALL ('{doc:050,doc:150,doc:250}')") // 색인은 아직 모름
	for _, c := range []struct {
		person string
		limit  int
		found  int
		more   bool
	}{{"person:a", 2, 2, true}, {"person:a", 3, 3, false}, {"person:a", 10, 3, false}, {"person:b", 200, 200, true}, {"person:b", 250, 250, false}} {
		page, err := e.find(c.person, search.Request{Text: "결제", Limit: c.limit})
		if err != nil || len(page.Results) != c.found || page.More != c.more {
			e.Errorf("%s 상한 %d: %d개, 더 있음 %t, %v", c.person, c.limit, len(page.Results), page.More, err)
		}
	}
}

func testFindRejects(e env) {
	e.people()
	for name, r := range map[string]search.Request{"빈 말": {Limit: 1}, "0개": {Text: "a"}, "색인하지 않는 유형": {Text: "a", Limit: 1, Kinds: []string{"Person"}}} {
		if page, err := e.find("person:a", r); err == nil || errors.Is(err, search.ErrUnavailable) {
			e.Errorf("%s: %v, %v", name, page, err)
		}
	}
	e.engine.Down = errors.New("연결 거부")
	if _, err := e.find("person:a", search.Request{Text: "a", Limit: 1}); !errors.Is(err, search.ErrUnavailable) {
		e.Errorf("엔진 장애: %v", err)
	}
}

// engine은 부른 횟수를 세고 정한 대로 답하는 엔진.
type engine struct {
	search.Engine
	calls  int
	search func(context.Context, search.Query) ([]search.Hit, error)
}

func (g *engine) Search(ctx context.Context, q search.Query) ([]search.Hit, error) {
	g.calls++
	return g.search(ctx, q)
}

func (e env) searcher(engine search.Engine, person string, r search.Request) (page search.Page, err error) {
	e.Helper()
	searcher := search.NewSearcher(engine, slog.New(slog.DiscardHandler))
	e.as(person, func(tx pgx.Tx, s authz.Subject) { page, err = searcher.Find(e.Context(), tx, s, r) })
	return page, err
}

func ids(page search.Page) string {
	var ids []string
	for _, r := range page.Results {
		ids = append(ids, r.ID)
	}
	return strings.Join(ids, " ")
}

func testExact(e env) {
	e.people()
	e.engine.Down = errors.New("연결 거부")
	const row = " (id, source_system, source_version, observed_at, markings, "
	e.exec("INSERT INTO obj_issue" + row + `key, title, labels) VALUES
		('issue:1', 't', '1', now(), '{}', 'PAY-7', 'Checkout 느림', '{payments}'), ('issue:2', 't', '1', now(), '{}', 'PAY-70', 'pay-7', '{}'),
		('issue:3', 't', '1', now(), '{team:b}', 'pay-7', '숨은 이슈', '{}')`)
	e.exec("INSERT INTO obj_repo" + row + "visibility, full_name) VALUES ('repo:open', 't', '1', now(), '{}', 'public', 'acme/open')")
	e.exec("INSERT INTO repo_access VALUES ('repo:open', 'public', '{}', now())")
	e.exec("INSERT INTO link_issue_in (from_id, to_id, source_version, observed_at) SELECT id, 'repo:open', '1', now() FROM obj_issue") // 저장소를 모르는 이슈는 아무도 못 봄
	e.exec("INSERT INTO obj_team" + row + "slug, name) VALUES ('team:c', 't', '1', now(), '{}', 'payments', '결제팀')")
	e.exec("INSERT INTO obj_service" + row + "name) VALUES ('service:1', 't', '1', now(), '{}', 'Payments')")
	e.exec("INSERT INTO obj_endpoint" + row + "service, method, route) VALUES ('endpoint:1', 't', '1', now(), '{}', 'payments', 'GET', '/pay')")
	e.put("doc:1", "PAY-7")
	e.put("doc:2", "PAY-7", "team:b")
	e.put("doc:3", "PAY-7")
	e.exec("UPDATE obj_doc SET deleted_at = now() WHERE id = 'doc:3'")
	// btree 인덱스라면 넣지 못함. 되풀이하는 글은 압축되어 한도에 걸리지 않으므로 해시를 이음
	e.exec("INSERT INTO obj_doc" + row + "title) SELECT 'doc:4', 't', '1', now(), '{}', string_agg(md5(i::text), '') FROM generate_series(1, 300) i")
	e.exec("INSERT INTO obj_doc" + row + "title) VALUES ('doc:5', 't', '1', now(), '{}', normalize('자소', NFD))")
	for _, c := range []struct {
		what, person string
		request      search.Request
		want         string
		more         bool
	}{
		{"대소문자가 다른 제목과 키", "person:a", search.Request{Text: "pAy-7", Limit: 10}, "doc:1 issue:1 issue:2", false},
		{"볼 수 있는 사람", "person:b", search.Request{Text: "pay-7", Limit: 10}, "doc:1 doc:2 issue:1 issue:2 issue:3", false},
		{"유형", "person:a", search.Request{Text: "pay-7", Limit: 10, Kinds: []string{"Issue", "Doc", "Issue"}}, "doc:1 issue:1 issue:2", false},
		{"유형 하나", "person:a", search.Request{Text: "pay-7", Limit: 10, Kinds: []string{"Issue"}}, "issue:1 issue:2", false},
		{"딱 맞는 수", "person:a", search.Request{Text: "pay-7", Limit: 3}, "doc:1 issue:1 issue:2", false},
		{"유형 안에서 끊긴 수", "person:a", search.Request{Text: "pay-7", Limit: 2}, "doc:1 issue:1", true},
		{"유형 사이에서 끊긴 수", "person:a", search.Request{Text: "pay-7", Limit: 1}, "doc:1", true},
		{"제목의 일부", "person:a", search.Request{Text: "Checkout", Limit: 10}, "", false},
		{"슬러그와 이름. 라벨과 서비스는 아님", "person:a", search.Request{Text: "payments", Limit: 10}, "service:1 team:c", false},
		{"ID", "person:a", search.Request{Text: "issue:1", Limit: 10}, "issue:1", false},
		{"볼 수 없는 ID", "person:a", search.Request{Text: "issue:3", Limit: 10}, "", false},
		{"지워진 ID", "person:a", search.Request{Text: "doc:3", Limit: 10}, "", false},
		{"자모를 나눠 적은 제목", "person:a", search.Request{Text: "자소", Limit: 10}, "doc:5", false},
	} {
		page, err := e.searcher(e.engine, c.person, c.request)
		if got := ids(page); err != nil || got != c.want || page.More != c.more || !page.Exact {
			e.Errorf("%s: %q, 더 있음 %t, 정확 일치 %t, %v. 기대값 %q, %t", c.what, got, page.More, page.Exact, err, c.want, c.more)
		}
	}
	for name, r := range map[string]search.Request{"빈 말": {Limit: 1}, "0개": {Text: "a"}, "색인하지 않는 유형": {Text: "a", Limit: 1, Kinds: []string{"Person"}}} {
		if page, err := e.searcher(e.engine, "person:a", r); err == nil {
			e.Errorf("%s: %v", name, page)
		}
	}
}

// 행 보안 아래에서도 조건마다 인덱스를 탐. 하나라도 못 타면 표 전체를 읽음.
func testExactIndexes(e env) {
	e.people()
	e.as("person:a", func(tx pgx.Tx, _ authz.Subject) {
		// 표가 작아 계획이 순차 읽기를 고르지 않게 함. 인덱스를 못 타는 조건이면 꺼도 순차 읽기가 남음
		if _, err := tx.Exec(e.Context(), "SET LOCAL enable_seqscan = off; SET LOCAL enable_indexscan = off"); err != nil {
			e.Fatal(err)
		}
		for name, columns := range search.Indexed() {
			sql, same := search.Equal(name)
			rows, err := tx.Query(e.Context(), "EXPLAIN (COSTS OFF) "+sql, "a", 1)
			if err != nil {
				e.Fatal(err)
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				e.Fatal(err)
			}
			plan := strings.Join(lines, "\n")
			if strings.Contains(plan, "Seq Scan on "+columns.Table) || !strings.Contains(plan, "Index Cond: (id = ") {
				e.Errorf("%s의 계획\n%s", name, plan)
			}
			for _, column := range same {
				if !strings.Contains(plan, "Index Cond: ("+column+" = ") {
					e.Errorf("%s.%s에 인덱스를 타지 않음\n%s", name, column, plan)
				}
			}
		}
	})
}

func testEngineDown(e env) {
	e.people()
	e.put("doc:1", "결제")
	e.put("doc:2", "결제 문서")
	e.index(4) // 팀 둘과 문서 둘
	down := errors.New("연결 거부")
	g := &engine{search: func(ctx context.Context, q search.Query) ([]search.Hit, error) {
		if down != nil {
			return nil, down
		}
		return e.engine.Search(ctx, q)
	}}
	var log strings.Builder
	searcher := search.NewSearcher(g, slog.New(slog.NewTextHandler(&log, nil)))
	finds := func(what, want string, exact bool) {
		e.Helper()
		e.as("person:a", func(tx pgx.Tx, s authz.Subject) {
			page, err := searcher.Find(e.Context(), tx, s, search.Request{Text: "결제", Limit: 10})
			if got := ids(page); err != nil || got != want || page.Exact != exact {
				e.Errorf("%s: %q, 정확 일치 %t, %v", what, got, page.Exact, err)
			}
		})
	}
	finds("멈춘 엔진", "doc:1", true)
	if !strings.Contains(log.String(), "연결 거부") || strings.Contains(log.String(), "결제") {
		e.Errorf("로그 %s", log.String())
	}
	down = nil
	finds("바로 살아난 엔진", "doc:1 doc:2", false)
}

func testEngineSlow(e env) {
	e.people()
	e.put("doc:1", "결제")
	hang := func(ctx context.Context, _ search.Query) ([]search.Hit, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	g := &engine{search: hang}
	searcher := search.NewSearcher(g, slog.New(slog.DiscardHandler))
	const patience, rest = 200 * time.Millisecond, time.Second
	searcher.SetWaits(patience, rest)
	finds := func(what string, exact bool, calls int) (took time.Duration) {
		e.Helper()
		e.as("person:a", func(tx pgx.Tx, s authz.Subject) {
			g.calls = 0
			start := time.Now()
			page, err := searcher.Find(e.Context(), tx, s, search.Request{Text: "결제", Limit: 10})
			took = time.Since(start)
			if got := ids(page); err != nil || exact && got != "doc:1" || page.Exact != exact || g.calls != calls {
				e.Errorf("%s: %q, 정확 일치 %t, 엔진을 %d번 부름, %v", what, got, page.Exact, g.calls, err)
			}
		})
		return took
	}
	if took := finds("답하지 않는 엔진", true, 1); took < patience || took > patience+5*time.Second {
		e.Errorf("엔진을 %v 기다림", took)
	}
	finds("쉬는 동안", true, 0)
	time.Sleep(rest)
	// 후보마다 새 쪽이라 상한이 쪽마다라면 열 번을 다 부름
	g.search = func(ctx context.Context, q search.Query) ([]search.Hit, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(patience * 2 / 5):
		}
		hits := make([]search.Hit, q.Limit)
		for i := range hits {
			hits[i] = search.Hit{Kind: "Doc", ID: fmt.Sprint("doc:none-", q.Offset+i)}
		}
		return hits, nil
	}
	finds("쪽마다 느린 엔진", true, 3)
	time.Sleep(rest)
	g.search = func(context.Context, search.Query) ([]search.Hit, error) { return nil, nil }
	finds("쉰 뒤에 살아난 엔진", false, 1)
}

// 요청이 끝난 것은 엔진의 장애가 아님. 정확 일치로 넘어가지도, 다음 요청이 엔진을 건너뛰지도 않음.
func testRequestOver(e env) {
	e.people()
	g := &engine{search: func(ctx context.Context, _ search.Query) ([]search.Hit, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	var log strings.Builder
	searcher := search.NewSearcher(g, slog.New(slog.NewTextHandler(&log, nil)))
	searcher.SetWaits(time.Minute, time.Minute)
	e.as("person:a", func(tx pgx.Tx, s authz.Subject) {
		ctx, cancel := context.WithTimeout(e.Context(), 50*time.Millisecond)
		defer cancel()
		if page, err := searcher.Find(ctx, tx, s, search.Request{Text: "a", Limit: 1}); !errors.Is(err, context.DeadlineExceeded) || page.Exact || log.Len() > 0 {
			e.Errorf("끝난 요청: %+v, %v, 로그 %s", page, err, log.String())
		}
		g.search = func(context.Context, search.Query) ([]search.Hit, error) { return nil, nil }
		if page, err := searcher.Find(e.Context(), tx, s, search.Request{Text: "a", Limit: 1}); err != nil || page.Exact || g.calls != 2 {
			e.Errorf("다음 요청: %+v, %v, 엔진을 %d번 부름", page, err, g.calls)
		}
	})
}
