//go:build integration

package api

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"ontology/collect/catalog"
	"ontology/collect/core"
	"ontology/collect/endpoint"
	"ontology/collect/github"
)

// catalogs는 저장소마다의 service.yaml. 빈 글은 파일이 없는 것임.
type catalogs map[string]string

func (catalogs) Refs(core.Event) ([]core.Ref, error) { return nil, nil }

func (catalogs) List(context.Context, string, time.Time, func(core.Ref) error) error { return nil }

func (c catalogs) Catalog(_ context.Context, repo string) (github.Catalog, error) {
	return github.Catalog{Found: c[repo] != "", Text: c[repo], Markings: []string{}}, nil
}

// testImpactCollected는 카탈로그와 호출 파일을 수집기로 넣어 뒤 단계를 채움. 엔드포인트와 저장소의 팀은 다른 수집기가 쓰는 것이라 손으로 넣음.
func testImpactCollected(e storedEnv) {
	pool := connect(e.T, "ontology_sync")
	store := core.NewStore(pool)
	e.exec("TRUNCATE obj_service, obj_service_history, link_service_in_repo, link_service_in_repo_history, link_calls, link_calls_history")
	for service, id := range map[string]string{"gateway": "gateway/GET /checkout", "orders": "orders/POST /orders", "catalog": "catalog/GET /items/{id}"} {
		e.object("endpoint", "endpoint:"+id, "{}", `{}`)
		e.link("endpoint_of", "endpoint:"+id, "service:"+service)
	}
	for _, name := range []string{"shop", "stock"} {
		e.repo("repo:"+name, "public")
		e.object("team", "team:"+name, "{}", `{}`)
		e.link("repo_owned_by", "repo:"+name, "team:"+name)
	}
	e.alert("endpoint:catalog/GET /items/{id}")
	wants := func(step, want string) {
		e.Helper()
		if got := e.impact("U1", alertQuery); got != want {
			e.Errorf("%s: %q, 기대값 %q", step, got, want)
		}
	}
	files := catalogs{}
	collect := func(repo, text string) {
		e.Helper()
		files[repo] = text
		if _, err := store.Sync(e.Context(), catalog.New(files), core.Ref{Type: "Service", ID: repo}); err != nil {
			e.Fatal(err)
		}
	}
	const alone = "endpoints: catalog/GET /items/{id}"
	wants("수집하기 전", alone)
	collect("repo:stock", "api_version: catalog.v1\nservices: [{name: catalog}]\n")
	wants("카탈로그만", alone+", services: catalog, teams: stock")
	collect("repo:shop", "api_version: catalog.v1\nservices: [{name: gateway}, {name: orders}]\n")

	golden, err := os.ReadFile("../collect/endpoint/testdata/endpoint-calls.v1.golden.jsonl")
	if err != nil {
		e.Fatal(err)
	}
	dir := e.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "endpoint-calls.v1.20261221T040000Z.jsonl"), golden, 0o600); err != nil {
		e.Fatal(err)
	}
	if _, err := endpoint.SyncCalls(e.Context(), dir, pool); err != nil {
		e.Fatal(err)
	}
	const callers = "callers: catalog/GET /items/{id} gateway/GET /checkout orders/POST /orders, calling_services: catalog gateway orders"
	wants("호출까지", alone+", services: catalog, "+callers+", teams: shop stock")

	collect("repo:shop", "api_version: catalog.v1\nservices: [{name: gateway}]\n") // orders가 카탈로그에서 사라짐
	wants("사라진 서비스", alone+", services: catalog, callers: catalog/GET /items/{id} gateway/GET /checkout orders/POST /orders, calling_services: catalog gateway, teams: shop stock")
	collect("repo:shop", "")
	wants("지워진 카탈로그", alone+", services: catalog, callers: catalog/GET /items/{id} gateway/GET /checkout orders/POST /orders, calling_services: catalog, teams: stock")
}
