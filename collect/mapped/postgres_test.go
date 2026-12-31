//go:build integration

package mapped

import (
	"encoding/json/jsontext"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/defs"
	"ontology/internal/pgtest"
	"ontology/mapping"
)

func TestPostgres(t *testing.T) {
	pgtest.Deploy(t)
	set, err := mapping.Definitions("../..")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := mapping.Read("../../mapping/testdata/service.yaml", set)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("../../mapping/testdata/records.json")
	if err != nil {
		t.Fatal(err)
	}
	sync, admin := connect(t, "ontology_sync"), connect(t, "")
	for name, test := range map[string]func(env){
		"쓰고_다시_씀":    testSync,
		"확정_없으면_거부":  testUnconfirmed,
		"오류면_그대로":    testRollback,
		"다른_수집기의_객체": testNewer,
	} {
		t.Run(name, func(t *testing.T) {
			e := env{t, sync, admin, set, rules, string(body)}
			e.exec("TRUNCATE obj_service, obj_service_history")
			test(e)
		})
	}
}

// env는 수집기의 역할과 superuser의 접속, 확정한 예시 매핑과 레코드.
type env struct {
	*testing.T
	sync, admin *pgxpool.Pool
	set         defs.Set
	rules       mapping.Mapping
	records     string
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

func (e env) want(want ...string) {
	e.Helper()
	rows, err := e.admin.Query(e.Context(), `SELECT concat_ws('|', id, source_system, name, tier, runtime, deploy_target, slo_ref, markings) FROM obj_service ORDER BY id`)
	if err != nil {
		e.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || strings.Join(got, "\n") != strings.Join(want, "\n") {
		e.Errorf("저장된 것 %q, %v. 기대값 %q", got, err, want)
	}
}

func (e env) run(m mapping.Mapping, body string) (Report, error) {
	return Sync(e.Context(), e.sync, e.set, m, func() ([]jsontext.Value, error) { return Decode(strings.NewReader(body)) })
}

const (
	checkout = "service:checkout|example-catalog|결제|1|go|seoul-1|{}"
	search   = "service:search|example-catalog|검색|3|{}"
)

func testSync(e env) {
	for _, want := range []Report{{Changed: 2}, {Same: 2}} {
		if got, err := e.run(e.rules, e.records); err != nil || got != want {
			e.Errorf("결과 %+v, %v. 기대값 %+v", got, err, want)
		}
	}
	e.want(checkout, search)
	if got, err := e.run(e.rules, strings.Replace(e.records, `"low"`, `"medium"`, 1)); err != nil || got != (Report{Changed: 1, Same: 1}) {
		e.Errorf("바뀐 레코드: %+v, %v", got, err)
	}
	e.want(checkout, strings.Replace(search, "|3|", "|2|", 1))
}

func testUnconfirmed(e env) {
	m := e.rules
	m.Confirmed = nil
	report, err := Sync(e.Context(), e.sync, e.set, m, func() ([]jsontext.Value, error) {
		e.Error("확정하지 않은 매핑인데 레코드를 읽음")
		return Decode(strings.NewReader(e.records))
	})
	if !errors.Is(err, mapping.ErrUnconfirmed) || report != (Report{}) {
		e.Errorf("결과 %+v, %v", report, err)
	}
	e.want()
}

func testRollback(e env) {
	if _, err := e.run(e.rules, e.records); err != nil {
		e.Fatal(err)
	}
	// 앞 레코드는 바뀌었지만 뒤 레코드가 매핑에 맞지 않거나 DB가 받지 않는 글자(NUL)임
	changed := strings.Replace(e.records, "결제", "결제2", 1)
	for name, c := range map[string]struct {
		body string
		want error
	}{
		"매핑과 다름": {strings.Replace(changed, `"low"`, `"none"`, 1), mapping.ErrRecords},
		"빈 목록":   {"[]", ErrEmpty},
		"DB의 거부": {strings.Replace(changed, `"name": "search"`, `"name": "search\u0000"`, 1), nil},
		"잘린 파일":  {changed[:len(changed)/2], nil},
	} {
		if report, err := e.run(e.rules, c.body); err == nil || c.want != nil && !errors.Is(err, c.want) || report != (Report{}) {
			e.Errorf("%s: %+v, %v", name, report, err)
		}
	}
	e.want(checkout, search)
}

// 출처의 시각을 버전으로 쓰는 수집기가 이미 쓴 객체는 덮지 않음.
func testNewer(e env) {
	e.exec(`INSERT INTO obj_service (id, source_system, source_version, observed_at, markings, name) VALUES ('service:search', 'other', '2026-12-31T00:00:00.000000000Z', now(), '{}', '원래')`)
	if _, err := e.run(e.rules, e.records); err == nil || !strings.Contains(err.Error(), "2번째 레코드") {
		e.Errorf("더 새 객체가 있을 때: %v", err)
	}
	e.want("service:search|other|원래|{}")
}
