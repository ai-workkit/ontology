//go:build integration

package catalog

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/collect/core"
	"ontology/collect/github"
	"ontology/internal/pgtest"
)

func TestPostgres(t *testing.T) {
	pgtest.Deploy(t)
	sync, admin := connect(t, "ontology_sync"), connect(t, "")
	for name, test := range map[string]func(env){
		"쓰고_다시_씀":      testSync,
		"읽지_못한_파일":     testUnreadable,
		"저장소의_표지":      testMarkings,
		"두_저장소가_적은_이름": testTaken,
		"동시에_적은_이름":    testRace,
		"옮긴_서비스":       testMoved,
		"늦게_온_응답":      testLate,
		"다른_기록의_서비스":   testForeign,
	} {
		t.Run(name, func(t *testing.T) {
			e := env{t, sync, admin, &fakeRepos{files: map[string]func() (github.Catalog, error){}}}
			e.exec("TRUNCATE obj_service, obj_service_history, link_service_in_repo, link_service_in_repo_history")
			test(e)
		})
	}
}

// env는 수집기의 역할과 superuser의 접속, 저장소의 파일.
type env struct {
	*testing.T
	sync, admin *pgxpool.Pool
	repos       *fakeRepos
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

func (e env) exec(sql string) {
	e.Helper()
	if _, err := e.admin.Exec(e.Context(), sql); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
}

// file은 저장소의 카탈로그를 서비스 이름들로 바꿈.
func (e env) file(repo string, names ...string) {
	text := "api_version: catalog.v1\nservices: [" + strings.Join(names, ", ") + "]\n"
	e.repos.files[repo] = func() (github.Catalog, error) {
		return github.Catalog{Found: true, Text: text, Markings: []string{}}, nil
	}
}

func (e env) run(repo string) (core.Result, error) {
	return core.NewStore(e.sync).Sync(e.Context(), New(e.repos), core.Ref{Type: "Service", ID: repo})
}

func (e env) synced(repo string, want core.Result) {
	e.Helper()
	if got, err := e.run(repo); err != nil || got != want {
		e.Errorf("%s: %q, %v. 기대값 %q", repo, got, err, want)
	}
}

// want는 지워지지 않은 서비스와 그 저장소.
func (e env) want(want ...string) {
	e.Helper()
	e.rows(`SELECT concat_ws(' ', s.id, l.to_id) FROM obj_service s LEFT JOIN link_service_in_repo l ON l.from_id = s.id WHERE s.deleted_at IS NULL ORDER BY 1`, want...)
}

func (e env) rows(sql string, want ...string) {
	e.Helper()
	rows, err := e.admin.Query(e.Context(), sql)
	if err != nil {
		e.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || strings.Join(got, "\n") != strings.Join(want, "\n") {
		e.Errorf("저장된 것 %q, %v. 기대값 %q", got, err, want)
	}
}

func testSync(e env) {
	text := example(e.T)
	e.repos.files["repo:1"] = func() (github.Catalog, error) {
		return github.Catalog{Found: true, Text: text, Markings: []string{}}, nil
	}
	e.synced("repo:1", core.Changed)
	e.synced("repo:1", core.Same)
	e.want("service:checkout repo:1", "service:checkout-worker repo:1")
	e.rows(`SELECT concat_ws('|', source_system, name, coalesce(tier::text, '-'), runtime, deploy_target, slo_ref, markings) FROM obj_service ORDER BY id`,
		"github|checkout|-|go|seoul-1|docs/slo/checkout.md|{}", "github|checkout-worker|-|{}")
	e.rows("SELECT count(*)::text FROM obj_service_history", "0") // 그대로인 파일은 이력을 남기지 않음

	text = strings.Replace(text, "runtime: go", "runtime: rust", 1)
	e.synced("repo:1", core.Changed)
	e.rows("SELECT runtime FROM obj_service WHERE id = 'service:checkout'", "rust")
	e.file("repo:1", "{name: checkout-worker}", "{name: refund}") // 하나는 빠지고 하나는 생김
	e.synced("repo:1", core.Changed)
	e.want("service:checkout-worker repo:1", "service:refund repo:1")
	e.file("repo:2", "{name: search}")
	e.synced("repo:2", core.Changed)

	e.repos.files["repo:1"] = func() (github.Catalog, error) { return github.Catalog{Markings: []string{}}, nil } // 파일을 지움
	e.synced("repo:1", core.Changed)
	e.synced("repo:1", core.Same)
	e.want("service:search repo:2")
	delete(e.repos.files, "repo:2") // 저장소를 지움
	e.synced("repo:2", core.Changed)
	e.want()
	e.file("repo:2", "{name: search}")
	e.synced("repo:2", core.Changed)
	e.want("service:search repo:2")
}

// 읽지 못한 것은 파일이 없는 것과 다름.
func testUnreadable(e env) {
	e.file("repo:1", "{name: a}")
	e.synced("repo:1", core.Changed)
	for name, c := range map[string]struct {
		file    github.Catalog
		err     error
		invalid bool
	}{
		"형식이 다름":    {github.Catalog{Found: true, Text: "services: []", Markings: []string{}}, nil, true},
		"끝까지 읽지 못함": {github.Catalog{}, core.ErrInvalid, true},
		"GitHub 오류": {github.Catalog{}, errors.New("502"), false},
	} {
		e.repos.files["repo:1"] = func() (github.Catalog, error) { return c.file, c.err }
		if _, err := e.run("repo:1"); err == nil || errors.Is(err, core.ErrInvalid) != c.invalid {
			e.Errorf("%s: %v", name, err)
		}
		e.want("service:a repo:1")
	}
}

func testMarkings(e env) {
	e.file("repo:1", "{name: a}")
	e.synced("repo:1", core.Changed)
	public := e.repos.files["repo:1"]
	e.repos.files["repo:1"] = func() (github.Catalog, error) {
		file, err := public()
		file.Markings = []string{"repo:1"}
		return file, err
	}
	e.synced("repo:1", core.Changed)
	e.rows("SELECT markings::text FROM obj_service", "{repo:1}")
}

func testTaken(e env) {
	e.file("repo:1", "{name: pay, runtime: go}")
	e.synced("repo:1", core.Changed)
	e.file("repo:2", "{name: a}", "{name: pay, runtime: rust}", "{name: z}")
	for range 2 {
		_, err := e.run("repo:2")
		if !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "경보 catalog: 2번째 서비스는 이미 repo:1에 있어") || strings.Contains(err.Error(), "pay") {
			e.Errorf("겹친 이름: %v", err)
		}
	}
	e.want("service:a repo:2", "service:pay repo:1", "service:z repo:2")
	e.rows("SELECT runtime FROM obj_service WHERE id = 'service:pay'", "go")
	e.synced("repo:1", core.Same)
	e.file("repo:2") // 겹친 이름을 뺀 저장소가 남의 서비스를 지우지 않음
	e.synced("repo:2", core.Changed)
	e.want("service:pay repo:1")
}

// 여러 저장소가 같은 이름을 처음으로 함께 적어도 하나만 씀.
func testRace(e env) {
	const repos = 8
	for round := range 5 {
		name := fmt.Sprintf("{name: s%d}", round)
		for i := range repos {
			e.file(fmt.Sprintf("repo:%d", i), name)
		}
		var running sync.WaitGroup
		errs := make([]error, repos)
		for i := range repos {
			running.Go(func() { _, errs[i] = e.run(fmt.Sprintf("repo:%d", i)) })
		}
		running.Wait()
		refused := 0
		for _, err := range errs {
			if errors.Is(err, core.ErrInvalid) {
				refused++
			}
		}
		if refused != repos-1 {
			e.Errorf("%d번째: 거부 %d번, 기대값 %d. %v", round+1, refused, repos-1, errs)
		}
		e.rows(fmt.Sprintf("SELECT count(*)::text FROM link_service_in_repo WHERE from_id = 'service:s%d'", round), "1")
	}
}

// 서비스가 저장소를 옮김. 새 저장소가 먼저 적으면 옛 저장소에서 빠진 뒤에 다시 읽을 때 들어옴.
func testMoved(e env) {
	e.file("repo:1", "{name: a}")
	e.synced("repo:1", core.Changed)
	e.file("repo:2", "{name: a}")
	if _, err := e.run("repo:2"); !errors.Is(err, core.ErrInvalid) {
		e.Errorf("옮기는 중: %v", err)
	}
	e.file("repo:1")
	e.synced("repo:1", core.Changed)
	e.want()
	e.synced("repo:2", core.Changed)
	e.want("service:a repo:2")
	e.synced("repo:1", core.Same) // 옛 저장소를 다시 읽어도 지워지지 않음
	e.want("service:a repo:2")
}

// 먼저 읽은 응답이 늦게 오면 그 사이에 쓴 상태를 되돌리지 않음.
func testLate(e env) {
	late := func(repo string, services string, before func()) (core.Result, error) {
		e.repos.files[repo] = func() (github.Catalog, error) {
			before()
			return github.Catalog{Found: true, Text: "api_version: catalog.v1\nservices: " + services, Markings: []string{}}, nil
		}
		return e.run(repo)
	}
	e.file("repo:1", "{name: a}")
	e.synced("repo:1", core.Changed)
	got, err := late("repo:1", "[{name: a}, {name: old}]", func() {
		e.file("repo:1", "{name: a}")
		e.synced("repo:1", core.Same)
	})
	if err != nil || got != core.Skipped {
		e.Errorf("같은 저장소: %q, %v", got, err)
	}
	e.want("service:a repo:1")

	// 새 저장소를 읽는 사이 옛 저장소에서 지운 서비스는 다시 읽어야 씀. 버리면 다음 재대조까지 없음
	_, err = late("repo:2", "[{name: a}]", func() {
		e.file("repo:1")
		e.synced("repo:1", core.Changed)
	})
	if err == nil || errors.Is(err, core.ErrInvalid) {
		e.Errorf("지운 서비스: %v, 기대값 다시 시도할 오류", err)
	}
	e.file("repo:2", "{name: a}")
	e.synced("repo:2", core.Changed)
	e.want("service:a repo:2")
}

// 저장소가 없는 기록(collect/mapped나 손으로 넣은 것)과 서로 덮지 않음.
func testForeign(e env) {
	e.exec(`INSERT INTO obj_service (id, source_system, source_version, observed_at, markings, name) VALUES ('service:a', 'example', '1', now(), '{}', 'a')`)
	e.file("repo:1", "{name: a}", "{name: b}")
	if _, err := e.run("repo:1"); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "저장소가 없는 기록") {
		e.Errorf("%v", err)
	}
	e.want("service:a", "service:b repo:1")
	got, err := core.NewStore(e.sync).Write(e.Context(), source, core.Ref{Type: "Service", ID: "service:b"}, time.Now().Add(time.Minute),
		core.Snapshot{System: "example", Version: time.Unix(0, 0), Markings: []string{}, Properties: map[string]any{"name": "덮음"}})
	if err != nil || got != core.Skipped {
		e.Errorf("collect/mapped의 버전으로 쓴 결과 %q, %v", got, err)
	}
}
