//go:build integration && rehearse

// Package rehearse는 호출 경보마다 장애를 만들어 경보, 런북의 명령, 복구를 확인함. tools/rehearse/run.sh로 돌림.
// 실제 api 프로세스, 수집 골격, Temporal 개발 서버, Prometheus를 띄움. 출처와 실행기는 흉내 냄.
package rehearse

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"

	"ontology/collect/core"
	"ontology/collect/ops"
	"ontology/internal/pgtest"
	"ontology/telemetry"
)

const (
	botRuntime  = "github.com/ai-workkit/bot-runtime@78dcc65706b7bd6ed6a7574fb15110777a1fbbc0" // inbox의 마이그레이션. collect/core와 같은 커밋
	temporalCLI = "v1.11.0"
	prometheus  = "docker.io/prom/prometheus:v3.17.0@sha256:a6f2ddb4d32d78318cb4b13444db5bc15121785be19b74599ae1067a9a20761c" // tools/alerts.sh와 같음
	runtimeDB   = "runtime"
	root        = "../.."
)

// stage는 띄운 것과 기록.
type stage struct {
	*testing.T
	began    time.Time
	mu       sync.Mutex
	log      []string
	api      string // api의 주소
	prom     string // Prometheus의 주소
	temporal *testsuite.DevServer
	objects  *pgxpool.Pool // superuser로 접속한 ontology DB
	inbox    *pgxpool.Pool
}

// note는 시작한 뒤 지난 시간과 함께 기록함.
func (s *stage) note(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line := fmt.Sprintf("| %s | %s |", time.Since(s.began).Round(time.Second), fmt.Sprintf(format, args...))
	s.log = append(s.log, line)
	s.Log(line)
}

func TestRehearsal(t *testing.T) {
	s := &stage{T: t}
	s.startDatabases()
	s.startPrometheus()
	db := s.startAPI()
	alerts := &alertmanager{}
	collector := s.startCollector(alerts)
	s.began = time.Now()
	s.traffic(20)
	s.quiet()
	s.note("모두 띄움. 호출 경보 없음")
	s.failReadback()

	var wait sync.WaitGroup
	wait.Go(func() { s.apiErrors(db) })
	wait.Go(func() {
		s.wait("OntologyReadbackFailed", true, 3*time.Minute)
		s.follow("readback-failed.md")
	})
	wait.Go(func() { s.collectorTrouble(alerts, collector) })
	wait.Wait()
	s.Logf("기록\n%s", strings.Join(s.log, "\n"))
}

// apiErrors는 api와 DB 사이를 끊었다가 이음.
func (s *stage) apiErrors(db *proxy) {
	const name = "OntologyApiErrorBudgetBurn"
	db.cut(true)
	s.note("api와 DB 사이를 끊음")
	if code := s.get("/readyz"); code != http.StatusServiceUnavailable {
		s.Errorf("끊긴 동안 readyz %d", code)
	}
	s.traffic(10)
	s.wait(name, true, 3*time.Minute)
	s.follow("api-errors.md")
	db.cut(false)
	if code := s.get("/readyz"); code != http.StatusOK {
		s.Errorf("이은 뒤 readyz %d", code)
	}
	s.note("DB를 이음. readyz 200")
	// 앞선 여섯 시간의 요청이 없어 30분 창이 빌 때까지 울림. 성공한 요청으로 실패의 비율을 0.6% 아래로 낮춤
	s.traffic(4000)
	s.wait(name, false, 3*time.Minute)
}

// failReadback은 실행기가 보낸 되읽기 실패를 기록함. DB를 끊기 전에 부름.
func (s *stage) failReadback() {
	_, err := s.objects.Exec(s.Context(), `INSERT INTO obj_proposal (id, source_system, source_version, observed_at, markings, action_type, action_type_version, params, reason, requested_by)
		VALUES ('proposal:p-rehearse', 'action', '1', now(), '{}', 'block_ip', '0123456789abcdef', '{"cidr": "203.0.113.0/24", "ttl": 3600, "gateway": "edge", "evidence": "alert:1"}', '리허설', 'person:1')`)
	if err != nil {
		s.Fatal(err)
	}
	now := time.Now().Unix()
	body := fmt.Appendf(nil, `{"nonce": "0af7651916cd43dd8448eb211c80319c", "key_id": "k", "executor_version": "1", "started_at": %d, "finished_at": %d, "result": "failed", "reason": "readback_absent", "external_ref": ""}`, now-3, now)
	if code := s.send("POST", "/v1/proposals/p-rehearse/executions", "guard", body); code != http.StatusOK {
		s.Fatalf("실행 결과의 기록 %d", code)
	}
	s.note("block_ip의 되읽기 실패(readback_absent)를 기록함")
}

// collectorTrouble은 알림 관리자를 멈췄다가 살린 뒤 수집기를 멈췄다가 다시 띄움.
func (s *stage) collectorTrouble(alerts *alertmanager, stop func()) {
	alerts.down.Store(true)
	_, err := s.inbox.Exec(s.Context(), `INSERT INTO inbox (received_at, state, source, dedupe_key, tenant, type, body_role, body_origin, body)
		VALUES (now() - interval '16 minutes', 'stored', 'alertmanager', 'rehearse', 'acme', 'alerts', 'data', 'alertmanager', $1)`,
		`{"alerts": [{"fingerprint": "f1", "startsAt": "`+firedAt+`"}]}`)
	if err != nil {
		s.Error(err)
		return
	}
	s.note("알림 관리자가 503을 돌려주는 동안 16분 전에 받은 알림 이벤트가 있음")
	s.wait("OntologyOpsSyncLate", true, 3*time.Minute)
	s.follow("sync-late.md")
	alerts.down.Store(false)
	s.until("알림을 씀", 2*time.Minute, func() bool {
		var n int
		err := s.objects.QueryRow(s.Context(), "SELECT count(*) FROM obj_alert WHERE id LIKE 'alert:f1%'").Scan(&n)
		return err == nil && n == 1
	})
	s.until("커서가 끝까지 감", time.Minute, func() bool {
		left, err := core.NewInbox(s.inbox).Backlog(s.Context())
		return err == nil && left == 0
	})
	s.note("알림 관리자를 살림. 알림이 써지고 밀린 이벤트가 0이 됨")

	stop()
	s.note("수집기를 멈춤")
	s.wait("OntologyCollectorStopped", true, 14*time.Minute)
	again := s.startCollector(alerts)
	defer again()
	s.note("수집기를 다시 띄움")
	s.wait("OntologyCollectorStopped", false, 2*time.Minute)
	s.wait("OntologyOpsSyncLate", false, 14*time.Minute)
}

// firing은 호출 등급에서 울리는 경보의 이름.
func (s *stage) firing() ([]string, error) {
	var answer struct {
		Data struct {
			Alerts []struct {
				State  string            `json:"state"`
				Labels map[string]string `json:"labels"`
			} `json:"alerts"`
		} `json:"data"`
	}
	if err := s.ask("/api/v1/alerts", &answer); err != nil {
		return nil, err
	}
	var names []string
	for _, a := range answer.Data.Alerts {
		if a.State == "firing" && a.Labels["severity"] == "page" {
			names = append(names, a.Labels["alertname"])
		}
	}
	return names, nil
}

func (s *stage) ask(path string, to any) error {
	res, err := http.Get(s.prom + path)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("prometheus의 응답 %d %s", res.StatusCode, body)
	}
	return json.Unmarshal(body, to)
}

// quiet는 지표가 들어온 뒤에도 호출 경보가 없는지 봄.
func (s *stage) quiet() {
	s.Helper()
	s.until("첫 지표", time.Minute, func() bool {
		return s.rows("ontology_inbox_backlog") > 0 && s.rows("ontology_api_request_duration_seconds_count") > 0 && s.rows("ontology_execution_readback_failed_total") > 0
	})
	time.Sleep(15 * time.Second) // 규칙을 세 번 평가함
	if names, err := s.firing(); err != nil || len(names) > 0 {
		s.Fatalf("장애가 없는데 울리는 경보 %v, %v", names, err)
	}
}

func (s *stage) wait(name string, want bool, limit time.Duration) {
	what := map[bool]string{true: "울림", false: "꺼짐"}[want]
	if s.until(name+" "+what, limit, func() bool {
		names, err := s.firing()
		return err == nil && slices.Contains(names, name) == want
	}) {
		s.note("`%s` %s", name, what)
	}
}

func (s *stage) until(what string, limit time.Duration, ok func() bool) bool {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(time.Second) {
		if ok() {
			return true
		}
	}
	s.Errorf("%v 안에 되지 않음: %s", limit, what)
	return false
}

// rows는 PromQL의 결과 수. 틀린 식이면 -1.
func (s *stage) rows(query string) int {
	var answer struct {
		Data struct {
			Result []json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := s.ask("/api/v1/query?query="+url.QueryEscape(query), &answer); err != nil {
		s.Logf("%s: %v", query, err)
		return -1
	}
	return len(answer.Data.Result)
}

var (
	block  = regexp.MustCompile("(?s)```(sql|promql|sh)\n(.*?)```")
	target = regexp.MustCompile(`^-- (ontology|runtime)\n`)
)

// follow는 런북의 sql, promql, temporal 명령을 그대로 실행함. 장애가 난 동안이라 결과가 있어야 함.
func (s *stage) follow(file string) {
	text, err := os.ReadFile(filepath.Join(root, "docs/runbooks", file))
	if err != nil {
		s.Error(err)
		return
	}
	ran := 0
	for _, m := range block.FindAllStringSubmatch(string(text), -1) {
		kind, body := m[1], strings.TrimSpace(m[2])
		switch {
		case kind == "sql":
			db := target.FindStringSubmatch(body)
			if db == nil {
				s.Errorf("%s: 어느 DB의 것인지 없음: %s", file, body)
				continue
			}
			pool := map[string]*pgxpool.Pool{"ontology": s.objects, "runtime": s.inbox}[db[1]]
			rows, err := pool.Query(s.Context(), body)
			n := 0
			if err == nil {
				for rows.Next() {
					n++
					values, _ := rows.Values()
					s.Logf("%s: %v", file, values)
				}
				err = rows.Err()
			}
			if err != nil || n == 0 {
				s.Errorf("%s: %d행, %v\n%s", file, n, err, body)
			}
		case kind == "promql":
			if n := s.rows(body); n <= 0 {
				s.Errorf("%s: 결과 %d개\n%s", file, n, body)
			}
		case strings.HasPrefix(body, "temporal "):
			args := append(strings.Fields(body)[1:], "--address", s.temporal.FrontendHostPort())
			out, err := exec.CommandContext(s.Context(), filepath.Join(os.TempDir(), "temporal-cli-"+temporalCLI), args...).CombinedOutput()
			s.Logf("%s: %s", file, out)
			if err != nil {
				s.Errorf("%s: %v\n%s", file, err, body)
			}
		default:
			continue
		}
		ran++
	}
	if ran == 0 {
		s.Errorf("%s에 실행할 명령이 없음", file)
	}
	s.note("런북 `%s`의 명령 %d개를 실행함", file, ran)
}

const firedAt = "2026-12-31T00:00:00Z"

// alertmanager는 알림 하나가 울리는 알림 관리자.
type alertmanager struct{ down atomic.Bool }

func (a *alertmanager) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	if a.down.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	_, _ = io.WriteString(w, `[{"fingerprint": "f1", "startsAt": "`+firedAt+`", "labels": {"alertname": "slo-burn", "severity": "page", "service": "shop"}}]`)
}

// startCollector는 알림 수집기 하나를 띄우고 멈추는 함수를 돌려줌.
func (s *stage) startCollector(alerts *alertmanager) (stop func()) {
	server := httptest.NewServer(alerts)
	s.Cleanup(server.Close)
	tool, err := ops.NewAlertmanager(server.URL, "", "team=security")
	if err != nil {
		s.Fatal(err)
	}
	ctx, cancel := context.WithCancel(s.Context())
	quiet := slog.New(slog.DiscardHandler)
	meters, flush, err := telemetry.Meters(ctx, "ontology-collector", quiet)
	if err != nil {
		s.Fatal(err)
	}
	sync1 := s.connect("ontology_sync", pgtest.Password, pgtest.Database)
	done := make(chan error, 1)
	go func() {
		done <- core.Run(ctx, s.temporal.Client(), core.NewInbox(s.inbox), core.NewStore(sync1), []core.Source{ops.Alerts(tool, sync1)}, meters)
	}()
	return sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			s.Errorf("수집기: %v", err)
		}
		flush()
	})
}

func (s *stage) connect(user, password, database string) *pgxpool.Pool {
	s.Helper()
	config, err := pgxpool.ParseConfig("")
	if err != nil {
		s.Fatal(err)
	}
	config.ConnConfig.Database = database
	if user != "" {
		config.ConnConfig.User, config.ConnConfig.Password = user, password
	}
	pool, err := pgxpool.NewWithConfig(s.Context(), config)
	if err != nil {
		s.Fatal(err)
	}
	s.Cleanup(pool.Close)
	return pool
}

func (s *stage) startDatabases() {
	pgtest.Deploy(s.T)
	pgtest.RuntimeRoles(s.T)
	admin := s.connect("", "", "postgres")
	if _, err := admin.Exec(s.Context(), "CREATE DATABASE "+runtimeDB); err != nil {
		s.Fatal(err)
	}
	s.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+runtimeDB+" WITH (FORCE)"); err != nil {
			s.Error(err)
		}
	})
	s.objects, s.inbox = s.connect("", "", pgtest.Database), s.connect("", "", runtimeDB)
	var module struct{ Dir string }
	if err := json.Unmarshal([]byte(pgtest.Run(s.T, exec.Command("go", "mod", "download", "-json", botRuntime))), &module); err != nil {
		s.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(module.Dir, "migrations", "*.sql"))
	if err != nil || len(files) == 0 {
		s.Fatalf("bot-runtime의 마이그레이션 %v: %v", files, err)
	}
	for _, file := range files {
		sql, err := os.ReadFile(file)
		if err != nil {
			s.Fatal(err)
		}
		if _, err := s.inbox.Exec(s.Context(), string(sql)); err != nil {
			s.Fatalf("%s: %v", file, err)
		}
	}
	// 16분 전이 어제일 수 있음
	if _, err := s.inbox.Exec(s.Context(), "SELECT inbox_add_partition((now() AT TIME ZONE 'UTC')::date + d) FROM generate_series(-1, 1) d"); err != nil {
		s.Fatal(err)
	}
	s.temporal, err = testsuite.StartDevServer(s.Context(), testsuite.DevServerOptions{
		CachedDownload: testsuite.CachedDownload{Version: temporalCLI}, ClientOptions: &client.Options{Logger: slogger{}}, LogLevel: "error",
	})
	if err != nil {
		s.Fatal(err)
	}
	s.Cleanup(func() { _ = s.temporal.Stop() })
}

// slogger는 재시도마다 나오는 SDK의 로그를 버림.
type slogger struct{}

func (slogger) Debug(string, ...any) {}
func (slogger) Info(string, ...any)  {}
func (slogger) Warn(string, ...any)  {}
func (slogger) Error(string, ...any) {}

func (s *stage) startPrometheus() {
	dir := s.TempDir()
	config := "global: {evaluation_interval: 5s}\nrule_files: [ontology.yaml]\nstorage: {tsdb: {out_of_order_time_window: 10m}}\n"
	if err := os.WriteFile(filepath.Join(dir, "prometheus.yml"), []byte(config), 0o644); err != nil {
		s.Fatal(err)
	}
	id := strings.TrimSpace(pgtest.Run(s.T, exec.Command("docker", "create", "-p", "127.0.0.1::9090", prometheus,
		"--config.file=/etc/prometheus/prometheus.yml", "--web.enable-otlp-receiver")))
	s.Cleanup(func() { pgtest.Run(s.T, exec.Command("docker", "rm", "-fv", id)) })
	for _, file := range []string{filepath.Join(dir, "prometheus.yml"), filepath.Join(root, "docs/alerts/ontology.yaml")} {
		pgtest.Run(s.T, exec.Command("docker", "cp", "-q", file, id+":/etc/prometheus/"))
	}
	pgtest.Run(s.T, exec.Command("docker", "start", id))
	s.prom = "http://" + strings.TrimSpace(pgtest.Run(s.T, exec.Command("docker", "port", id, "9090")))
	if !s.until("Prometheus 시작", 2*time.Minute, func() bool {
		var ready any
		return s.ask("/api/v1/query?query=vector(1)", &ready) == nil
	}) {
		s.FailNow()
	}
	s.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", s.prom+"/api/v1/otlp")
	s.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "5000") // 1분을 기다리지 않음
}

func keyOf(pair string) string { return strings.Repeat(pair, 32) }

var callers = map[string]string{"bot-record": "0b", "guard": "0f"}

func (s *stage) startAPI() *proxy {
	dir := s.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			s.Fatal(err)
		}
		return path
	}
	bot, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		s.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&bot.PublicKey)
	if err != nil {
		s.Fatal(err)
	}
	keys := map[string][]string{"approval": {keyOf("0a")}, "bot-runtime": {keyOf("0e")}, "publisher": {keyOf("1f")}, "ontology-ui": {keyOf("0c")}}
	for caller, pair := range callers {
		keys[caller] = []string{keyOf(pair)}
	}
	list, err := json.Marshal(keys)
	if err != nil {
		s.Fatal(err)
	}
	db := startProxy(s.T, net.JoinHostPort(os.Getenv("PGHOST"), os.Getenv("PGPORT")))
	bin := filepath.Join(dir, "api")
	pgtest.Run(s.T, exec.Command("go", "build", "-o", bin, root+"/cmd/api"))
	api := exec.Command(bin)
	api.Env = append(os.Environ(),
		"ONTOLOGY_API_LISTEN_ADDRESS=127.0.0.1:0",
		"ONTOLOGY_API_DATABASE_URL=postgres://ontology_api:"+pgtest.Password+"@"+db.address+"/"+pgtest.Database,
		"ONTOLOGY_ROLES_FILE="+root+"/authz/testdata/roles.json", "ONTOLOGY_DEFINITIONS_DIR="+root,
		"ONTOLOGY_ACTION_CONFIG_FILE="+root+"/proposals/testdata/config.json", "ONTOLOGY_SLACK_WORKSPACE=T0EXAMPLE",
		"ONTOLOGY_CALLER_KEYS_FILE="+write("keys.json", string(list)), "ONTOLOGY_APPROVAL_URL=http://127.0.0.1:1", "ONTOLOGY_APPROVAL_KEY_FILE="+write("gate", keyOf("0b")),
		"ONTOLOGY_BOT_KEYS_FILE="+write("bots.pem", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}))))
	logs := &output{}
	api.Stderr = logs
	if err := api.Start(); err != nil {
		s.Fatal(err)
	}
	s.Cleanup(func() {
		if err := errors.Join(api.Process.Signal(syscall.SIGTERM), api.Wait()); err != nil {
			s.Errorf("api: %v\n%s", err, logs)
		}
	})
	address := regexp.MustCompile(`"address":"([^"]+)"`)
	if !s.until("api 시작", 30*time.Second, func() bool {
		m := address.FindStringSubmatch(logs.String())
		if m != nil {
			s.api = "http://" + m[1]
		}
		return m != nil
	}) {
		s.Fatal(logs)
	}
	return db
}

type output struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

func (s *stage) get(path string) int { return s.send("GET", path, "", nil) }

// send는 서명한 요청의 상태. caller가 비면 서명하지 않음.
func (s *stage) send(method, path, caller string, body []byte) int {
	r, err := http.NewRequestWithContext(s.Context(), method, s.api+path, bytes.NewReader(body))
	if err != nil {
		s.Error(err)
		return 0
	}
	if caller != "" {
		key, err := reqauth.ParseKey(keyOf(callers[caller]))
		if err != nil {
			s.Error(err)
			return 0
		}
		reqauth.Sign(r, body, caller, key, time.Now())
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		s.Error(err)
		return 0
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// traffic은 bot-record의 하루 집계를 n번 부름.
func (s *stage) traffic(n int) {
	path := "/v1/daily-counts?day=" + time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	codes := map[int]int{}
	for range n {
		codes[s.send("GET", path, "bot-record", nil)]++
	}
	s.note("요청 %d건의 상태 %v", n, codes)
}

// proxy는 끊을 수 있는 TCP 중계.
type proxy struct {
	address string
	mu      sync.Mutex
	down    bool
	open    map[net.Conn]bool
}

func startProxy(t *testing.T, to string) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	p := &proxy{address: listener.Addr().String(), open: map[net.Conn]bool{}}
	go func() {
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			if err != nil || !p.add(in, out) {
				_ = in.Close()
				if out != nil {
					_ = out.Close()
				}
				continue
			}
			for _, pair := range [][2]net.Conn{{in, out}, {out, in}} {
				go func() {
					_, _ = io.Copy(pair[0], pair[1])
					_, _ = pair[0].Close(), pair[1].Close()
				}()
			}
		}
	}()
	return p
}

func (p *proxy) add(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return false
	}
	for _, c := range conns {
		p.open[c] = true
	}
	return true
}

func (p *proxy) cut(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
	for c := range p.open {
		_ = c.Close()
	}
	clear(p.open)
}
