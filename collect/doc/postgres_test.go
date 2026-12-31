//go:build integration

package doc

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/collect/core"
	"ontology/internal/pgtest"
)

func TestPostgres(t *testing.T) {
	pgtest.Deploy(t)
	sync, admin := connect(t, "ontology_sync"), connect(t, "")
	for name, test := range map[string]func(env){
		"생성_갱신_삭제": testSync,
		"빈_목록":     testEmpty,
		"급격한_감소":   testDrop,
		"다른_저장소":   testOtherRepo,
		"표지":       testMarkings,
		"오류면_그대로":  testRollback,
		"권한":       testPrivileges,
	} {
		t.Run(name, func(t *testing.T) {
			e := env{t, sync, admin}
			e.exec("TRUNCATE obj_doc, obj_doc_history, link_doc_owned_by, link_doc_owned_by_history")
			test(e)
		})
	}
}

// env는 수집기의 역할과 superuser의 접속.
type env struct {
	*testing.T
	sync, admin *pgxpool.Pool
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

func (e env) want(what, sql, want string) {
	e.Helper()
	if got := e.query(sql); got != want {
		e.Errorf("%s: %q, 기대값 %q", what, got, want)
	}
}

// query는 첫 열을 쉼표로 이은 글.
func (e env) query(sql string) string {
	e.Helper()
	rows, err := e.admin.Query(e.Context(), sql)
	if err != nil {
		e.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
	return strings.Join(got, ",")
}

func (e env) run(r Repo, x Export, allowDrop bool) (Report, error) {
	return Sync(e.Context(), e.sync, r, func() (Export, error) { return x, nil }, allowDrop)
}

func (e env) apply(r Repo, x Export, want Report) {
	e.Helper()
	if got, err := e.run(r, x, false); err != nil || got != want {
		e.Errorf("결과 %+v, %v. 기대값 %+v", got, err, want)
	}
}

const (
	docs       = "SELECT concat_ws('|', id, title, canonical, deleted_at IS NOT NULL) FROM obj_doc ORDER BY id"
	owned      = "SELECT from_id || '>' || to_id FROM link_doc_owned_by ORDER BY 1"
	everything = `SELECT to_jsonb(r)::text FROM obj_doc r UNION ALL SELECT to_jsonb(r)::text FROM obj_doc_history r
		UNION ALL SELECT to_jsonb(r)::text FROM link_doc_owned_by r UNION ALL SELECT to_jsonb(r)::text FROM link_doc_owned_by_history r ORDER BY 1`
	deploy  = "doc:github/acme/wiki/norms/배포.md"
	payment = "doc:github/acme/wiki/wiki/결제 조사.md"
)

func testSync(e env) {
	r, x := repo(e.T, "acme/wiki", "public"), example(e.T)
	e.apply(r, x, Report{Changed: 2})
	e.want("생성", docs, deploy+"|배포|t|f,"+payment+"|결제 조사|f|f")
	e.want("담당", owned, deploy+">team:platform")
	e.want("나머지 속성", "SELECT concat_ws(' ', source_system, kind, url, source_hash, markings::text) FROM obj_doc WHERE title = '배포'",
		"llm-wiki wiki "+x.Objects[0].URL+" "+x.Objects[0].SourceHash+" {}")

	// 두 번 돌려도 같음
	const state = "SELECT (to_jsonb(d) - 'observed_at')::text FROM obj_doc d ORDER BY id"
	before := e.query(state)
	e.apply(r, x, Report{Same: 2})
	e.want("두 번째 뒤의 객체", state, before)
	e.want("두 번째 뒤의 이력", "SELECT count(*)::text FROM (SELECT FROM obj_doc_history UNION ALL SELECT FROM link_doc_owned_by_history) h", "0")

	// 갱신: 제목과 담당이 바뀜
	x.Objects[0].Title, x.Links[0].To = "배포 규칙", "team:release"
	e.apply(r, x, Report{Changed: 1, Same: 1})
	e.want("갱신", docs, deploy+"|배포 규칙|t|f,"+payment+"|결제 조사|f|f")
	e.want("바뀐 담당", owned, deploy+">team:release")
	x.Links = []Link{}
	e.apply(r, x, Report{Changed: 1, Same: 1})
	e.want("없어진 담당", owned, "")

	// 삭제와 되살아남
	all := x.Objects
	x.Objects = all[:1]
	e.apply(r, x, Report{Same: 1, Deleted: 1})
	e.want("삭제", docs, deploy+"|배포 규칙|t|f,"+payment+"|결제 조사|f|t")
	e.apply(r, x, Report{Same: 1})
	x.Objects = all
	e.apply(r, x, Report{Changed: 1, Same: 1})
	e.want("되살아남", docs, deploy+"|배포 규칙|t|f,"+payment+"|결제 조사|f|f")
}

// many는 문서 n개가 든 목록.
func many(t *testing.T, name string, n int) Export {
	x := Export{Links: []Link{}}
	for i := range n {
		d := example(t).Objects[0]
		d.ID = fmt.Sprintf("doc:github/%s/wiki/%02d.md", name, i)
		x.Objects = append(x.Objects, d)
	}
	return x
}

func (e env) refused(r Repo, x Export, allowDrop bool, reason string) {
	e.Helper()
	before := e.query(everything)
	if report, err := e.run(r, x, allowDrop); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), reason) || report != (Report{}) {
		e.Errorf("결과 %+v, 오류 %v, 기대한 이유 %s", report, err, reason)
	}
	if after := e.query(everything); after != before {
		e.Errorf("거부했는데 바뀜\n앞 %s\n뒤 %s", before, after)
	}
}

func testEmpty(e env) {
	r, none := repo(e.T, "acme/wiki", "public"), Export{Objects: []Doc{}, Links: []Link{}}
	e.refused(r, none, false, "문서가 없음") // 저장된 것이 없어도 거부함
	e.apply(r, example(e.T), Report{Changed: 2})
	e.refused(r, none, false, "문서가 없음")
	e.refused(r, none, true, "문서가 없음")
}

func testDrop(e env) {
	r, x := repo(e.T, "acme/wiki", "public"), many(e.T, "acme/wiki", 20)
	e.apply(r, x, Report{Changed: 20})
	few := x
	few.Objects = x.Objects[5:]
	e.refused(r, few, false, "20개 중 5개")
	few.Objects = x.Objects[4:]
	e.apply(r, few, Report{Same: 16, Deleted: 4}) // 20%까지는 받음
	few.Objects = x.Objects[10:]
	if got, err := e.run(r, few, true); err != nil || got != (Report{Same: 10, Deleted: 6}) {
		e.Errorf("받아들인 감소 %+v, %v", got, err)
	}
	few.Objects = x.Objects[12:]
	e.apply(r, few, Report{Same: 8, Deleted: 2})
	small := many(e.T, "acme/small", 3) // 문서가 적은 저장소에서 둘까지는 받음
	s := repo(e.T, "acme/small", "public")
	e.apply(s, small, Report{Changed: 3})
	small.Objects = small.Objects[:1]
	e.apply(s, small, Report{Same: 1, Deleted: 2})
}

// 한 저장소의 목록이 다른 저장소의 문서를 지우거나 고치지 못함. 이름이 앞부분만 같은 저장소도 다른 저장소임.
func testOtherRepo(e env) {
	e.apply(repo(e.T, "acme/wiki", "public"), example(e.T), Report{Changed: 2})
	other := repo(e.T, "acme/wiki-ops", "public")
	e.apply(other, many(e.T, "acme/wiki-ops", 1), Report{Changed: 1})
	e.apply(repo(e.T, "acme/wiki", "public"), example(e.T), Report{Same: 2})
	e.want("모두 남음", "SELECT count(*)::text FROM obj_doc WHERE deleted_at IS NULL", "3")
	before := e.query(everything)
	if report, err := e.run(other, example(e.T), true); err == nil || report != (Report{}) {
		e.Errorf("다른 저장소의 목록: %+v, %v", report, err)
	}
	e.want("다른 저장소의 목록을 받은 뒤", everything, before)
}

func testMarkings(e env) {
	const markings = "SELECT DISTINCT markings::text FROM obj_doc"
	e.apply(repo(e.T, "acme/wiki", "team:docs,security"), example(e.T), Report{Changed: 2})
	e.want("좁은 저장소", markings, "{security,team:docs}")
	e.apply(repo(e.T, "acme/wiki", "team:docs"), example(e.T), Report{Changed: 2})
	e.want("설정을 바꿈", markings, "{team:docs}")
}

// 중간에 실패하면 앞서 쓴 객체도 남지 않음.
func testRollback(e env) {
	r, x := repo(e.T, "acme/wiki", "public"), example(e.T)
	x.Objects[1].Title = "\x00"
	if report, err := e.run(r, x, false); !errors.Is(err, core.ErrInvalid) || report != (Report{}) {
		e.Errorf("결과 %+v, %v", report, err)
	}
	e.want("남은 상태", everything, "")
	broken := errors.New("읽지 못함")
	if _, err := Sync(e.Context(), e.sync, r, func() (Export, error) { return Export{}, broken }, true); !errors.Is(err, broken) {
		e.Errorf("읽기 오류: %v", err)
	}
}

func testPrivileges(e env) {
	for _, sql := range []string{"DELETE FROM obj_doc", "UPDATE obj_doc SET stale = true", "INSERT INTO link_doc_mentions (from_id, to_id, source_version, observed_at) VALUES ('doc:1', 'repo:1', '1', now())"} {
		pgtest.Denied(e.T, "ontology_sync", "BEGIN; SET LOCAL ROLE ontology_sync_doc; "+sql)
	}
}
