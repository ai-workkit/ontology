//go:build integration

package opensearch

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os/exec"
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

func output(t *testing.T, name string, args ...string) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, &stderr)
	}
	return strings.TrimSpace(string(out))
}

// start는 OpenSearch 컨테이너를 띄움. 다시 띄워도 주소가 같게 포트를 먼저 고름.
func start(t *testing.T) (c *Client, container string) {
	t.Helper()
	image := output(t, "docker", "build", "-q", "testdata")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	container = output(t, "docker", "run", "-d", "-p", address+":9200", "--memory=1500m", "-e", "discovery.type=single-node", "-e", "DISABLE_SECURITY_PLUGIN=true",
		"-e", "DISABLE_INSTALL_DEMO_CONFIG=true", "-e", "OPENSEARCH_JAVA_OPTS=-Xms512m -Xmx512m", image)
	t.Cleanup(func() { output(t, "docker", "rm", "-fv", container) })
	t.Setenv("OPENSEARCH_URL", "http://"+address)
	c, err = New()
	if err != nil {
		t.Fatal(err)
	}
	ready(t, c, container)
	return c, container
}

func ready(t *testing.T, c *Client, container string) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
		err := c.call(t.Context(), http.MethodGet, "/_cluster/health?wait_for_status=yellow&timeout=1s", nil, new(jsontext.Value))
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("OpenSearch가 뜨지 않음: %v\n%s", err, output(t, "docker", "logs", "--tail", "30", container))
		}
	}
}

// visible은 쓴 것이 바로 보이게 함. 운영에서는 1초쯤 늦음.
type visible struct{ *Client }

func (v visible) Apply(ctx context.Context, changes []search.Change) (map[string]error, error) {
	rejected, err := v.Client.Apply(ctx, changes)
	if err != nil {
		return rejected, err
	}
	return rejected, v.call(ctx, http.MethodPost, "/"+alias+"*/_refresh", nil, new(jsontext.Value))
}

func empty(t *testing.T, c *Client) {
	t.Helper()
	index, err := c.Create(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Promote(t.Context(), index); err != nil {
		t.Fatal(err)
	}
}

func TestPostgres(t *testing.T) {
	c, container := start(t)
	if _, err := c.Apply(t.Context(), []search.Change{{ID: "doc:a", Version: 1}}); err == nil {
		t.Error("색인이 없는데 씀")
	}
	if _, err := c.Search(t.Context(), search.Query{Text: "a", Limit: 1}); err == nil {
		t.Error("색인이 없는데 찾음")
	}
	t.Run("계약", func(t *testing.T) {
		empty(t, c)
		searchtest.Check(t, visible{c})
		searchtest.CheckReindex(t, visible{c})
		if all, err := c.indexes(t.Context()); err != nil || len(all) != 1 {
			t.Errorf("남은 색인 %v, %v", all, err)
		}
	})
	t.Run("한국어", func(t *testing.T) { testKorean(t, c) })
	t.Run("많은_표지", func(t *testing.T) { testManyMarkings(t, c) })
	t.Run("지워진_색인", func(t *testing.T) { testVanishedIndex(t, c) })
	t.Run("장애와_복구", func(t *testing.T) { testOutage(t, c, container) })
}

func testKorean(t *testing.T, c *Client) {
	empty(t, c)
	var changes []search.Change
	for id, title := range map[string]string{
		"incident:1": "결제가 지연되었습니다", "incident:2": "로그인 서버 장애", "doc:1": "환불정책을 바꾸는 방법",
		"team:1": "가거도항 운영", "team:2": "데이터베이스 관리", "repo:1": "acme/payment-api", "endpoint:1": "/v1/orders/{id}",
	} {
		changes = append(changes, search.Change{ID: id, Version: 1, Document: &search.Document{Kind: "Doc", Title: title, Keywords: []string{"PAY-7", "긴급"}, Markings: []string{}}})
	}
	long := "doc:" + strings.Repeat("가", 400) // 문서 ID의 상한 512바이트를 넘음
	changes = append(changes, search.Change{ID: long, Version: 1, Document: &search.Document{Kind: "Doc", Title: "긴 이름", Keywords: []string{}, Markings: []string{}}})
	if rejected, err := (visible{c}).Apply(t.Context(), changes); err != nil || len(rejected) > 0 {
		t.Fatalf("%v, %v", rejected, err)
	}
	for text, want := range map[string][]string{
		"결제": {"incident:1"}, "결제 지연": {"incident:1"}, "지연된 결제를": {"incident:1"}, "결제 장애": nil, "장애": {"incident:2"},
		"환불": {"doc:1"}, "정책": {"doc:1"}, "환불 정책": {"doc:1"}, "payment": {"repo:1"}, "PAYMENT-API": {"repo:1"}, "orders": {"endpoint:1"},
		"결제 긴급": {"incident:1"}, "이름": {long}, "은": nil, "가거도항": {"team:1"}, "데이터": {"team:2"}, "데이터베이스": {"team:2"}, "\"결제": {"incident:1"},
	} {
		hits, err := c.Search(t.Context(), search.Query{Text: text, Limit: 10})
		var got []string
		for _, h := range hits {
			got = append(got, h.ID)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %q, %v, 기대값 %q", text, got, err, want)
		}
	}
}

// 표지를 OpenSearch의 조건 수 상한(1,024)보다 많이 가진 사람도 찾음.
func testManyMarkings(t *testing.T, c *Client) {
	empty(t, c)
	document := func(markings ...string) *search.Document {
		return &search.Document{Kind: "Doc", Title: "결제", Keywords: []string{}, Markings: markings}
	}
	if rejected, err := (visible{c}).Apply(t.Context(), []search.Change{{ID: "doc:1", Version: 1, Document: document("repo:7", "repo:2999", "repo:7")},
		{ID: "doc:2", Version: 2, Document: document("repo:7", "repo:3001")}}); err != nil || len(rejected) > 0 {
		t.Fatalf("%v, %v", rejected, err)
	}
	markings := make([]string, 3000)
	for i := range markings {
		markings[i] = fmt.Sprint("repo:", i)
	}
	hits, err := c.Search(t.Context(), search.Query{Text: "결제", Markings: markings, Limit: 10})
	if err != nil || len(hits) != 1 || hits[0] != (search.Hit{Kind: "Doc", ID: "doc:1"}) {
		t.Errorf("%v, %v", hits, err)
	}
}

// 색인의 목록을 읽은 뒤에 재색인이 지운 색인으로 쓰면 오류가 나고 색인이 새로 생기지 않음.
func testVanishedIndex(t *testing.T, c *Client) {
	empty(t, c)
	index, err := c.Create(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Discard(t.Context(), index); err != nil {
		t.Fatal(err)
	}
	for _, d := range []*search.Document{nil, {Kind: "Doc", Title: "결제"}} {
		if rejected, err := c.Copy(t.Context(), index, []search.Change{{ID: "doc:1", Version: 1, Document: d}}); err == nil {
			t.Errorf("지워진 색인에 씀: %v", rejected)
		}
	}
	var found map[string]jsontext.Value
	if err := c.call(t.Context(), http.MethodGet, "/"+alias+"*", nil, &found); err != nil || len(found) != 1 {
		t.Errorf("색인 %d개, %v", len(found), err)
	}
}

// 색인기가 도는 동안 OpenSearch를 죽였다 살림. 그 사이의 변경, 지운 객체, 거둔 표지가 모두 반영됨.
func testOutage(t *testing.T, c *Client, container string) {
	pgtest.Deploy(t)
	connect := func(user string) *pgxpool.Pool {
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
	admin, derive, api := connect(""), connect("ontology_derive"), connect("ontology_api")
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec("INSERT INTO obj_person (id, source_system, source_version, observed_at, markings, active) VALUES ('person:a', 'idp', '1', now(), '{}', true)")
	exec(`INSERT INTO obj_doc (id, source_system, source_version, observed_at, markings, title) VALUES
		('doc:1', 't', '1', now(), '{}', '결제 하나'), ('doc:2', 't', '1', now(), '{}', '결제 둘'), ('doc:3', 't', '1', now(), '{}', '결제 셋'),
		('doc:4', 't', '1', now(), '{security}', '결제 넷')`)
	log := slog.New(slog.DiscardHandler)
	if n, err := search.Reindex(t.Context(), derive, c, log); err != nil || n != 4 {
		t.Fatalf("재색인: %d개, %v", n, err)
	}
	find := func() (titles []string, err error) {
		failed := authz.NewDecider(api, authz.Config{Roles: map[string][]string{}, Markings: map[string][]string{}}).As(t.Context(), "person:a", func(tx pgx.Tx, s authz.Subject) error {
			page, failed := search.Find(t.Context(), c, tx, s, search.Request{Text: "결제", Limit: 10})
			for _, r := range page.Results {
				titles = append(titles, r.Title)
			}
			err = failed
			return nil
		})
		if failed != nil {
			t.Fatal(failed)
		}
		slices.Sort(titles)
		return titles, err
	}
	if titles, err := find(); err != nil || !slices.Equal(titles, []string{"결제 둘", "결제 셋", "결제 하나"}) {
		t.Errorf("재색인한 뒤 %q, %v", titles, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- search.NewIndexer(derive, c, log).Run(ctx) }()
	settled := func() {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(200 * time.Millisecond) {
			var left int
			if err := admin.QueryRow(t.Context(), "SELECT count(*) FROM search_outbox").Scan(&left); err != nil {
				t.Fatal(err)
			}
			if left == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("반영하지 못한 객체 %d개", left)
			}
		}
	}
	settled()
	output(t, "docker", "kill", container)
	exec("UPDATE obj_doc SET title = '결제 새 이름' WHERE id = 'doc:1'")
	exec("UPDATE obj_doc SET markings = '{security}' WHERE id = 'doc:2'")
	exec("UPDATE obj_doc SET deleted_at = now() WHERE id = 'doc:3'")
	if _, err := find(); err == nil {
		t.Error("멈춘 엔진으로 찾음")
	}
	if err := authz.NewDecider(api, authz.Config{Roles: map[string][]string{}, Markings: map[string][]string{}}).As(t.Context(), "person:a", func(tx pgx.Tx, s authz.Subject) error {
		page, err := search.NewSearcher(c, log).Find(t.Context(), tx, s, search.Request{Text: "결제 새 이름", Limit: 10})
		if len(page.Results) != 1 || page.Results[0].ID != "doc:1" || !page.Exact {
			t.Errorf("멈춘 엔진 대신 찾은 것 %+v", page)
		}
		return err
	}); err != nil {
		t.Error(err)
	}
	time.Sleep(3 * time.Second) // 색인기가 몇 번 실패하게 둠
	output(t, "docker", "start", container)
	ready(t, c, container)
	settled()
	if err := c.call(t.Context(), http.MethodPost, "/"+alias+"/_refresh", nil, new(jsontext.Value)); err != nil {
		t.Fatal(err)
	}
	if titles, err := find(); err != nil || !slices.Equal(titles, []string{"결제 새 이름"}) {
		t.Errorf("살아난 뒤 %q, %v", titles, err)
	}
	// 색인만 보아도 옛 상태가 없음. 결과를 행 보안이 가린 것이 아님
	hits, err := c.Search(t.Context(), search.Query{Text: "결제", Limit: 10})
	if err != nil || len(hits) != 1 || hits[0].ID != "doc:1" {
		t.Errorf("표지 없이 찾은 후보 %v, %v", hits, err)
	}
	hits, err = c.Search(t.Context(), search.Query{Text: "결제", Markings: []string{"security"}, Limit: 10})
	if err != nil || len(hits) != 3 || slices.ContainsFunc(hits, func(h search.Hit) bool { return h.ID == "doc:3" }) {
		t.Errorf("표지로 찾은 후보 %v, %v", hits, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("색인기의 끝: %v", err)
	}
}
