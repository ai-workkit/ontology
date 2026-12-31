//go:build integration

package rules

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ontology/authz"
	"ontology/defs"
	"ontology/internal/pgtest"
)

func TestPostgres(t *testing.T) {
	pgtest.Deploy(t)
	set := definitions(t)
	admin := connect(t)
	exec := func(t *testing.T, tx pgx.Tx, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	insert := func(t *testing.T, tx pgx.Tx, o object) {
		t.Helper()
		row := map[string]any{"id": o.ID, "source_system": "test", "source_version": "1", "observed_at": "2026-12-20T00:00:00Z", "markings": []string{},
			"valid_from": "2026-12-20T00:00:00Z", "recorded_at": "2026-12-20T00:00:00Z"}
		for name, value := range o.Properties {
			row[name] = value
		}
		data, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		table := "obj_" + defs.TableName(o.Type)
		exec(t, tx, "INSERT INTO "+table+" SELECT (jsonb_populate_record(NULL::"+table+", $1::text::jsonb)).*", string(data))
	}
	// load는 벡터의 저장소를 그대로 만듦. 끝 객체가 없는 링크는 보이지 않으므로 빈 객체를 채움.
	load := func(t *testing.T, tx pgx.Tx, v vector) {
		t.Helper()
		known := map[string]bool{}
		add := func(o object) {
			known[o.ID] = true
			if slices.Contains([]string{"Repo", "PullRequest", "Issue", "CheckRun"}, o.Type) {
				o.Properties = maps.Clone(o.Properties)
				o.Properties["markings"] = []string{"repo:hidden"} // 공개로 확인되지 않은 저장소의 객체는 표지가 있어야 보임
			}
			insert(t, tx, o)
		}
		for _, o := range v.Objects {
			add(o)
		}
		for _, l := range v.Links {
			for _, id := range []string{l.From, l.To} {
				if !known[id] {
					add(object{set.TypeOf(id), id, map[string]any{"markings": []string{"security"}}})
				}
			}
			exec(t, tx, "INSERT INTO "+pgx.Identifier{"link_" + l.Link}.Sanitize()+" (from_id, to_id, source_version, observed_at) VALUES ($1, $2, '1', now())", l.From, l.To)
		}
	}
	inside := func(t *testing.T, f func(pgx.Tx)) {
		t.Helper()
		tx, err := admin.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		exec(t, tx, "INSERT INTO repo_access VALUES ('repo:hidden', 'private', '{}', now())")
		f(tx)
	}

	t.Run("벡터", func(t *testing.T) {
		for _, v := range readVectors(t) {
			t.Run(v.Rule+"/"+v.Name, func(t *testing.T) {
				inside(t, func(tx pgx.Tx) {
					load(t, tx, v)
					exec(t, tx, "SET LOCAL ROLE ontology_api")
					if err := authz.SeeAll(t.Context(), tx); err != nil {
						t.Fatal(err)
					}
					err := v.run(t.Context(), NewPostgres(tx, set))
					if *v.Pass {
						if err != nil {
							t.Errorf("오류 %v, 원함 통과", err)
						}
						return
					}
					wantRefusal(t, err, "validation:id_of_check")
				})
			})
		}
	})
	t.Run("지운_객체", func(t *testing.T) {
		inside(t, func(tx pgx.Tx) {
			insert(t, tx, object{"IpBlock", "ip_block:1", map[string]any{"cidr": "198.51.100.0/24", "deleted_at": "2026-12-20T00:00:00Z"}})
			exec(t, tx, "SET LOCAL ROLE ontology_api")
			if err := authz.SeeAll(t.Context(), tx); err != nil {
				t.Fatal(err)
			}
			if found, err := NewPostgres(tx, set).Objects(t.Context(), "IpBlock", nil); err != nil || len(found) != 0 {
				t.Errorf("지운 객체 %v, %v", found, err)
			}
		})
	})
	t.Run("모두_보이는_주체", func(t *testing.T) {
		inside(t, func(tx pgx.Tx) {
			for i, marking := range []string{"security", "data:customer", "pii", "repo:hidden", "repo:gone", "team:x"} {
				insert(t, tx, object{"IpBlock", "ip_block:" + string(rune('a'+i)), map[string]any{"markings": []string{marking}}})
			}
			insert(t, tx, object{"Repo", "repo:gone", map[string]any{"markings": []string{"repo:gone"}, "deleted_at": "2026-12-20T00:00:00Z"}})
			insert(t, tx, object{"Team", "team:x", nil})
			insert(t, tx, object{"Person", "person:1", map[string]any{"active": true}})
			exec(t, tx, "SET LOCAL ROLE ontology_api")
			count := func() (n int) {
				t.Helper()
				found, err := NewPostgres(tx, set).Objects(t.Context(), "IpBlock", nil)
				if err != nil {
					t.Fatal(err)
				}
				return len(found)
			}
			exec(t, tx, "SELECT set_config('ontology.subject', 'person:1', true)")
			if n := count(); n != 0 {
				t.Errorf("표지가 없는 사람에게 %d개가 보임", n)
			}
			if err := authz.SeeAll(t.Context(), tx); err != nil {
				t.Fatal(err)
			}
			if n := count(); n != 6 {
				t.Errorf("%d개가 보임, 원함 6", n)
			}
		})
	})
	t.Run("행_보안이_걸리지_않는_접속", func(t *testing.T) {
		inside(t, func(tx pgx.Tx) {
			if err := authz.SeeAll(t.Context(), tx); !errors.Is(err, authz.ErrUnprotected) {
				t.Errorf("오류 %v, 원함 %v", err, authz.ErrUnprotected)
			}
		})
	})
	t.Run("정의에_없는_이름", func(t *testing.T) {
		inside(t, func(tx pgx.Tx) {
			store := NewPostgres(tx, set)
			_, typ := store.Objects(t.Context(), "Wiki", nil)
			_, where := store.Objects(t.Context(), "Alert", map[string]any{"title": "x"})
			_, read := store.Objects(t.Context(), "Alert", nil, "title")
			_, link := store.LinkTargets(t.Context(), "likes", "alert:1")
			if slices.Contains([]error{typ, where, read, link}, nil) {
				t.Errorf("오류 %v, %v, %v, %v", typ, where, read, link)
			}
		})
	})
}

func connect(t *testing.T) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig("")
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = pgtest.Database
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
