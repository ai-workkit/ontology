package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric/noop"
)

const nowhere = "postgres://ontology_api@127.0.0.1:1/ontology?sslmode=disable&pool_max_conns=50"

func keyOf(pair string) string { return strings.Repeat(pair, 32) }

func setKeys(t *testing.T, content string) {
	t.Helper()
	setFile(t, "ONTOLOGY_CALLER_KEYS_FILE", content)
}

// setFile은 content를 적은 파일의 경로를 환경 변수 name에 둠.
func setFile(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(name, path)
}

type testKey struct {
	KID        string `json:"kid"`
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"`
}

// botKey는 RFC에 실린 시험 키.
func botKey(t *testing.T) testKey {
	t.Helper()
	data, err := os.ReadFile("../../authz/testdata/wltoken.vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Keys []testKey `json:"keys"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	return file.Keys[0]
}

// botToken은 ops-board의 토큰. names는 scope의 목록(queries나 actions)에 적을 이름.
func botToken(t *testing.T, scope, list string, names ...string) string {
	t.Helper()
	key := botKey(t)
	der, err := base64.StdEncoding.DecodeString(key.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"iss": "bot-runtime", "aud": []string{"ontology"}, "sub": "bot:ops-board", "iat": now, "exp": now + 120,
		"jti": "EXAMPLEEXAMPLEEXAMPLEEXAMP", "bot_version": "0123456789abcdef", "trace_id": "0af7651916cd43dd8448eb211c80319c", "trigger": "human",
		"on_behalf_of": "slack:T0EXAMPLE/U1", "act_chain": []string{"slack:T0EXAMPLE/U1", "bot:ops-board"}, "owner": "ops", "data_scope": "internal",
		"scope": scope, list: names})
	token.Header["typ"], token.Header["kid"] = "wltoken.v1+jwt", key.KID
	signed, err := token.SignedString(private)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

// setUp은 빠진 것이 없는 설정.
func setUp(t *testing.T) {
	t.Helper()
	t.Setenv("ONTOLOGY_API_LISTEN_ADDRESS", "127.0.0.1:0")
	t.Setenv("ONTOLOGY_API_DATABASE_URL", nowhere)
	t.Setenv("ONTOLOGY_ROLES_FILE", "../../authz/testdata/roles.json")
	t.Setenv("ONTOLOGY_DEFINITIONS_DIR", "../..")
	t.Setenv("ONTOLOGY_SLACK_WORKSPACE", "T0EXAMPLE")
	t.Setenv("ONTOLOGY_ACTION_CONFIG_FILE", "../../proposals/testdata/config.json")
	t.Setenv("ONTOLOGY_APPROVAL_URL", "http://127.0.0.1:1")
	for _, name := range []string{"OPENSEARCH_URL", "OPENSEARCH_USERNAME", "OPENSEARCH_PASSWORD"} {
		t.Setenv(name, "")
	}
	setFile(t, "ONTOLOGY_APPROVAL_KEY_FILE", keyOf("0b")+"\n")
	setFile(t, "ONTOLOGY_BOT_KEYS_FILE", botKey(t).PublicKey)
	setKeys(t, `{"approval": ["`+keyOf("0a")+`"], "bot-runtime": ["`+keyOf("0e")+`"], "bot-record": ["`+keyOf("0b")+`"], "guard": ["`+keyOf("0f")+`"], "publisher": ["`+keyOf("0f")+`"], "ontology-ui": ["`+keyOf("0c")+`", "`+keyOf("0d")+`"]}`)
}

func TestSettings(t *testing.T) {
	setUp(t)
	s, err := readSettings()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.keys["ontology-ui"]) != 2 || len(s.keys["approval"]) != 1 || len(s.set.Objects) == 0 || len(s.roles.Roles) == 0 || len(s.actions) == 0 {
		t.Errorf("읽은 설정 %+v", s)
	}
	for _, name := range []string{"ONTOLOGY_API_LISTEN_ADDRESS", "ONTOLOGY_API_DATABASE_URL", "ONTOLOGY_ROLES_FILE", "ONTOLOGY_CALLER_KEYS_FILE", "ONTOLOGY_SLACK_WORKSPACE",
		"ONTOLOGY_ACTION_CONFIG_FILE", "ONTOLOGY_BOT_KEYS_FILE", "ONTOLOGY_APPROVAL_URL", "ONTOLOGY_APPROVAL_KEY_FILE"} {
		t.Run(name, func(t *testing.T) {
			setUp(t)
			t.Setenv(name, "")
			if _, err := readSettings(); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("오류 %v", err)
			}
		})
	}
	t.Run("워크스페이스의 이름", func(t *testing.T) {
		setUp(t)
		t.Setenv("ONTOLOGY_SLACK_WORKSPACE", "acme")
		if _, err := readSettings(); err == nil || !strings.Contains(err.Error(), "ONTOLOGY_SLACK_WORKSPACE") {
			t.Errorf("오류 %v", err)
		}
	})
	t.Run("틀린 정의", func(t *testing.T) {
		setUp(t)
		t.Setenv("ONTOLOGY_DEFINITIONS_DIR", t.TempDir())
		if _, err := readSettings(); err == nil || !strings.Contains(err.Error(), "ONTOLOGY_DEFINITIONS_DIR") {
			t.Errorf("오류 %v", err)
		}
	})

	for name, content := range map[string]string{
		"ONTOLOGY_ACTION_CONFIG_FILE": `{}`,
		"ONTOLOGY_APPROVAL_KEY_FILE":  keyOf("ab")[2:],
	} {
		t.Run("틀린 "+name, func(t *testing.T) {
			setUp(t)
			setFile(t, name, content)
			if _, err := readSettings(); err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "abab") {
				t.Errorf("오류 %v", err)
			}
		})
	}
	t.Run("http인 게이트", func(t *testing.T) {
		setUp(t)
		t.Setenv("ONTOLOGY_APPROVAL_URL", "http://gate.example")
		if _, err := readSettings(); err == nil || !strings.Contains(err.Error(), "ONTOLOGY_APPROVAL_URL") {
			t.Errorf("오류 %v", err)
		}
	})
	t.Run("호출자가 빠진 키 파일", func(t *testing.T) {
		setUp(t)
		setKeys(t, `{"approval": ["`+keyOf("0a")+`"]}`)
		if s, err := readSettings(); err != nil || len(s.keys) != 1 {
			t.Errorf("키 %v, 오류 %v", s.keys, err)
		}
	})
	secret := keyOf("ab")
	for name, content := range map[string]string{
		"JSON이 아님":    secret,
		"목록이 아님":      `{"approval": "` + secret + `"}`,
		"겹친 이름":       `{"approval": ["` + secret + `"], "approval": ["` + secret + `"]}`,
		"모르는 호출자":     `{"other": ["` + secret + `"]}`,
		"없앤 호출자":      `{"approval": ["` + secret + `"], "bot-approval": ["` + keyOf("cd") + `"]}`,
		"이름 자리에 적은 키": `{"` + secret + `": ["approval"]}`,
		"빈 목록":        `{"approval": []}`,
		"null":        `{"approval": null}`,
		"셋":           `{"approval": ["` + secret + `", "` + secret + `", "` + secret + `"]}`,
		"짧은 키":        `{"approval": ["` + secret[2:] + `"]}`,
		"16진이 아닌 글자":  `{"approval": ["` + secret[2:] + `zz"]}`,
		"둘째 키가 비어 있음": `{"approval": ["` + secret + `", ""]}`,
	} {
		t.Run(name, func(t *testing.T) {
			setUp(t)
			setKeys(t, content)
			_, err := readSettings()
			if err == nil || !strings.Contains(err.Error(), "ONTOLOGY_CALLER_KEYS_FILE") {
				t.Fatalf("오류 %v", err)
			}
			if strings.Contains(err.Error(), "abab") {
				t.Errorf("오류에 키가 있음: %v", err)
			}
		})
	}
}

func TestPools(t *testing.T) {
	setUp(t)
	s, err := readSettings()
	if err != nil {
		t.Fatal(err)
	}
	opened, err := openPools(t.Context(), s.database)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.close()
	if q, c := opened.queries.Config().MaxConns, opened.checks.Config().MaxConns; q != 6 || c != 4 {
		t.Errorf("상한 %d와 %d", q, c)
	}

	// 접속하려는 풀의 이름을 적고 거부함
	var dialed []string
	named := func(name string) *pgxpool.Pool {
		config, err := pgxpool.ParseConfig(nowhere)
		if err != nil {
			t.Fatal(err)
		}
		config.BeforeConnect = func(context.Context, *pgx.ConnConfig) error {
			dialed = append(dialed, name)
			return errors.New("접속하지 않음")
		}
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	mux, err := routes(pools{named("queries"), named("checks")}, s, noop.NewMeterProvider(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	propose, query := botToken(t, "propose", "actions", "block_ip"), botToken(t, "query", "queries", "slow-endpoints")
	for _, c := range []struct{ method, path, caller, key, body, pool string }{
		{"POST", "/v1/query", "ontology-ui", "0d", `{"subject": "person:1", "type": "Repo"}`, "queries"},
		{"POST", "/v1/authz/role-check", "approval", "0a", `{"subject": "person:1", "roles": ["admin"]}`, "checks"},
		{"GET", "/v1/issues/issue:I_1=", "approval", "0a", "", "checks"},
		{"POST", "/v1/authz/room-check", "bot-runtime", "0e", `{"members": ["slack:T0EXAMPLE/U1"], "evidence": ["repo:1"]}`, "checks"},
		{"POST", "/v1/proposals", "", "", `{"action": "block_ip"}`, "queries"},
		{"GET", "/v1/proposals/p-1", "approval", "0a", "", "checks"},
		{"GET", "/v1/proposals/p-1/sign-check", "approval", "0a", "", "checks"},
		{"GET", "/v1/proposals/p-1/status", "bot-runtime", "0e", "", "checks"},
		{"POST", "/v1/proposals/p-1/decisions", "approval", "0a", `{"kind": "signed", "at": 1}`, "queries"},
		{"POST", "/v1/proposals/p-1/executions", "guard", "0f", `{"nonce": "0af7651916cd43dd8448eb211c80319c", "key_id": "k", "executor_version": "1", "started_at": 1, "finished_at": 1, "result": "succeeded", "reason": "readback_ok"}`, "queries"},
		{"GET", "/v1/reviews/9001", "guard", "0f", "", "checks"},
		{"GET", "/v1/queries/slow-endpoints", "", "", "", "queries"},
		{"GET", "/v1/daily-counts?day=2026-12-22", "bot-record", "0b", "", "queries"},
		{"GET", "/readyz", "", "", "", "checks"},
	} {
		dialed = nil
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		if c.caller != "" {
			key, err := reqauth.ParseKey(keyOf(c.key))
			if err != nil {
				t.Fatal(err)
			}
			reqauth.Sign(r, []byte(c.body), c.caller, key, time.Now())
		}
		token := propose
		if strings.HasPrefix(c.path, "/v1/queries/") {
			token = query
		}
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if names := slices.Compact(dialed); w.Code != http.StatusServiceUnavailable || !slices.Equal(names, []string{c.pool}) {
			t.Errorf("%s: 상태 %d, 쓴 풀 %q", c.path, w.Code, names)
		}
	}
	for request, want := range map[string]int{"GET /v1/query": 405, "GET /v1/other": 404, "GET /healthz": 200} {
		method, path, _ := strings.Cut(request, " ")
		w := httptest.NewRecorder()
		if mux.ServeHTTP(w, httptest.NewRequest(method, path, nil)); w.Code != want {
			t.Errorf("%s: 상태 %d, 기대값 %d", request, w.Code, want)
		}
	}
}

// 엔진의 주소가 없으면 검색의 경로가 없고 나머지는 그대로임.
func TestSearchRoutes(t *testing.T) {
	setUp(t)
	ask := func() map[string]int {
		t.Helper()
		s, err := readSettings()
		if err != nil {
			t.Fatal(err)
		}
		p, err := openPools(t.Context(), s.database)
		if err != nil {
			t.Fatal(err)
		}
		defer p.close()
		mux, err := routes(p, s, noop.NewMeterProvider(), slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		statuses := map[string]int{}
		for request, body := range map[string]string{"POST /v1/search": `{"subject": "person:1", "text": "a"}`, "POST /v1/queries/search": `{"text": "a"}`, "GET /v1/queries/search": ""} {
			method, path, _ := strings.Cut(request, " ")
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			key, err := reqauth.ParseKey(keyOf("0c"))
			if err != nil {
				t.Fatal(err)
			}
			reqauth.Sign(r, []byte(body), "ontology-ui", key, time.Now())
			r.Header.Set("Authorization", "Bearer "+botToken(t, "query", "queries", "search"))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			statuses[request] = w.Code
		}
		return statuses
	}
	// 503은 경로가 있어 DB에 접속하려 했다는 뜻임
	if got, want := ask(), map[string]int{"POST /v1/search": 404, "POST /v1/queries/search": 405, "GET /v1/queries/search": 503}; !maps.Equal(got, want) {
		t.Errorf("엔진이 없을 때 %v, 기대값 %v", got, want)
	}
	t.Setenv("OPENSEARCH_URL", "http://127.0.0.1:1")
	if got, want := ask(), map[string]int{"POST /v1/search": 503, "POST /v1/queries/search": 503, "GET /v1/queries/search": 503}; !maps.Equal(got, want) {
		t.Errorf("엔진이 있을 때 %v, 기대값 %v", got, want)
	}
	t.Setenv("OPENSEARCH_URL", "http://search.example")
	if _, err := readSettings(); err == nil || !strings.Contains(err.Error(), "OPENSEARCH_URL") {
		t.Errorf("https가 아닌 엔진: 오류 %v", err)
	}
}

// 제안이 올 때가 아니라 시작할 때 실패해야 하는 설정.
func TestRoutesFails(t *testing.T) {
	for name, content := range map[string]string{
		"ONTOLOGY_ACTION_CONFIG_FILE": `{"api_version": "action_config.v1"}`,
		"ONTOLOGY_BOT_KEYS_FILE":      "키가 아님",
	} {
		setUp(t)
		setFile(t, name, content)
		s, err := readSettings()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := routes(pools{}, s, noop.NewMeterProvider(), slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: 오류 %v", name, err)
		}
	}
}

func TestRun_StopsOnSignal(t *testing.T) {
	setUp(t)
	var sent atomic.Bool
	otlp := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { sent.Store(r.URL.Path == "/v1/metrics") }))
	t.Cleanup(otlp.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", otlp.URL)
	logs, stderr := io.Pipe()
	code := make(chan int, 1)
	go func() {
		code <- run(nil, stderr)
		_ = stderr.Close()
	}()
	lines := bufio.NewScanner(logs)
	if !lines.Scan() {
		t.Fatal("로그가 없음")
	}
	var started struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(lines.Bytes(), &started); err != nil || started.Address == "" {
		t.Fatalf("첫 로그 %s: %v", lines.Text(), err)
	}
	go func() {
		for lines.Scan() { // 뒤의 로그가 서버를 막지 않게 비움
		}
	}()
	response, err := http.Get("http://" + started.Address + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Errorf("healthz %d", response.StatusCode)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-code:
		if got != 0 {
			t.Errorf("종료 코드 %d", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("신호를 받고 끝나지 않음")
	}
	if !sent.Load() {
		t.Error("멈출 때 남은 지표를 보내지 않음")
	}
}

func TestRunFails(t *testing.T) {
	setUp(t)
	var stderr bytes.Buffer
	if code := run([]string{"serve"}, &stderr); code != 2 {
		t.Errorf("인자: 종료 코드 %d", code)
	}
	t.Setenv("ONTOLOGY_API_LISTEN_ADDRESS", "")
	if code := run(nil, &stderr); code != 1 || !strings.Contains(stderr.String(), "ONTOLOGY_API_LISTEN_ADDRESS") {
		t.Errorf("빠진 설정: 종료 코드 %d, %s", code, &stderr)
	}
}
