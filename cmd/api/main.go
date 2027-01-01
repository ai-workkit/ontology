// api는 온톨로지 API 서버. 경로는 api/openapi.yaml, 환경 변수는 docs/design/query.md 「설정」에 있음.
package main

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // 시간대 자료가 없는 이미지에서도 time_zone을 읽음

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	"ontology/api"
	"ontology/authz"
	"ontology/defs"
	"ontology/proposals"
	"ontology/rules"
	"ontology/search"
	"ontology/search/opensearch"
	"ontology/telemetry"
)

// 두 풀을 합한 10은 bot-deploy의 PgBouncer가 ontology에 여는 연결 수(pool_size)와 같음.
const (
	queryConns = 6
	checkConns = 4
)

const (
	readyTimeout    = 2 * time.Second
	readTimeout     = 10 * time.Second
	writeTimeout    = 30 * time.Second
	shutdownTimeout = 20 * time.Second
)

// callers는 키 파일에 적을 수 있는 호출자.
var callers = []string{"approval", "bot-record", "bot-runtime", "guard", "ontology-ui", "publisher"}

// workspaceID는 Slack 워크스페이스의 ID. 이름을 적으면 방의 구성원이 모두 모르는 사람이 됨.
var workspaceID = regexp.MustCompile(`^[TE][A-Z0-9]+$`)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, stderr io.Writer) int {
	if len(args) > 0 {
		_, _ = fmt.Fprintln(stderr, "api는 인자를 받지 않음. 설정은 환경 변수로 줌")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	if err := serve(ctx, log); err != nil {
		log.Error("온톨로지 API를 멈춤", "error", err)
		return 1
	}
	return 0
}

type settings struct {
	listen, database string
	workspace        string
	roles            authz.Config
	keys             map[string][]reqauth.Key
	set              defs.Set
	actions          map[string]defs.Action
	stored           api.Stored
	config           rules.Config
	botKeys          []byte
	gate             *proposals.Gate
	engine           search.Engine // OPENSEARCH_URL이 비면 nil이고 검색의 경로가 없음
}

func readSettings() (settings, error) {
	var s settings
	var roles, keys, config, botKeys, gate, gateKey string
	for name, to := range map[string]*string{
		"ONTOLOGY_API_LISTEN_ADDRESS": &s.listen,
		"ONTOLOGY_API_DATABASE_URL":   &s.database, // 비면 PG* 환경 변수의 다른 역할로 접속할 수 있음
		"ONTOLOGY_SLACK_WORKSPACE":    &s.workspace,
		"ONTOLOGY_ROLES_FILE":         &roles,
		"ONTOLOGY_CALLER_KEYS_FILE":   &keys,
		"ONTOLOGY_ACTION_CONFIG_FILE": &config,
		"ONTOLOGY_BOT_KEYS_FILE":      &botKeys,
		"ONTOLOGY_APPROVAL_URL":       &gate,
		"ONTOLOGY_APPROVAL_KEY_FILE":  &gateKey,
	} {
		if *to = os.Getenv(name); *to == "" {
			return settings{}, fmt.Errorf("%s가 비어 있음", name)
		}
	}
	if !workspaceID.MatchString(s.workspace) {
		return settings{}, fmt.Errorf("ONTOLOGY_SLACK_WORKSPACE가 워크스페이스의 ID가 아님: %q", s.workspace)
	}
	var err error
	if s.roles, err = readRoles(roles); err != nil {
		return settings{}, fmt.Errorf("ONTOLOGY_ROLES_FILE: %w", err)
	}
	if s.keys, err = readKeys(keys); err != nil {
		return settings{}, fmt.Errorf("ONTOLOGY_CALLER_KEYS_FILE: %w", err)
	}
	definitions := cmp.Or(os.Getenv("ONTOLOGY_DEFINITIONS_DIR"), ".")
	if s.set, s.actions, err = readDefinitions(definitions); err != nil {
		return settings{}, fmt.Errorf("ONTOLOGY_DEFINITIONS_DIR: %w", err)
	}
	if s.stored, err = readQueries(definitions, s.set); err != nil {
		return settings{}, fmt.Errorf("ONTOLOGY_DEFINITIONS_DIR: %w", err)
	}
	if s.config, err = readConfig(config); err != nil {
		return settings{}, fmt.Errorf("ONTOLOGY_ACTION_CONFIG_FILE: %w", err)
	}
	if s.botKeys, err = os.ReadFile(botKeys); err != nil {
		return settings{}, fmt.Errorf("ONTOLOGY_BOT_KEYS_FILE: %w", err)
	}
	if s.gate, err = openGate(gate, gateKey); err != nil {
		return settings{}, err
	}
	if os.Getenv("OPENSEARCH_URL") != "" {
		if s.engine, err = opensearch.New(); err != nil {
			return settings{}, err
		}
	}
	return s, nil
}

func readRoles(path string) (authz.Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return authz.Config{}, err
	}
	defer func() { _ = f.Close() }()
	return authz.ReadConfig(f)
}

// readKeys는 호출자마다 하나나 둘인 키를 읽음. 둘은 키를 바꾸는 동안 씀.
// 키를 엉뚱한 자리에 적었을 수 있어 파일의 글자는 오류에 넣지 않음.
func readKeys(path string) (map[string][]reqauth.Key, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var listed map[string][]string
	if json.Unmarshal(data, &listed) != nil {
		return nil, errors.New("호출자마다 키의 목록을 적은 JSON이 아니거나 겹친 이름이 있음")
	}
	keys := map[string][]reqauth.Key{}
	for _, caller := range slices.Sorted(maps.Keys(listed)) {
		if !slices.Contains(callers, caller) {
			return nil, fmt.Errorf("모르는 호출자가 있음. 적을 수 있는 이름은 %s", strings.Join(callers, ", "))
		}
		if n := len(listed[caller]); n < 1 || n > 2 {
			return nil, fmt.Errorf("%s의 키가 %d개임. 하나나 둘을 적음", caller, n)
		}
		for _, text := range listed[caller] {
			key, err := reqauth.ParseKey(text)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", caller, err)
			}
			keys[caller] = append(keys[caller], key)
		}
	}
	return keys, nil
}

func validator(dir, name string) (*defs.Validator, error) {
	schema, err := os.ReadFile(filepath.Join(dir, "schema", name))
	if err != nil {
		return nil, err
	}
	return defs.NewValidator(schema)
}

func readQueries(dir string, set defs.Set) (api.Stored, error) {
	v, err := validator(dir, "query.v1.json")
	if err != nil {
		return api.Stored{}, err
	}
	queries, err := v.LoadQueries(os.DirFS(dir))
	if err != nil {
		return api.Stored{}, err
	}
	return api.NewStored(set, queries)
}

func readDefinitions(dir string) (defs.Set, map[string]defs.Action, error) {
	objects, err := validator(dir, "ontology.v1.json")
	if err != nil {
		return defs.Set{}, nil, err
	}
	set, err := objects.LoadSet(os.DirFS(dir))
	if err != nil {
		return defs.Set{}, nil, err
	}
	actions, err := validator(dir, "action_type.v1.json")
	if err != nil {
		return defs.Set{}, nil, err
	}
	loaded, err := actions.LoadActions(os.DirFS(dir), set)
	return set, loaded, err
}

func readConfig(path string) (rules.Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return rules.Config{}, err
	}
	defer func() { _ = f.Close() }()
	return proposals.ReadConfig(f)
}

// openGate는 승인 게이트의 주소와 16진 64자 키 하나를 적은 파일을 읽음.
func openGate(url, keyFile string) (*proposals.Gate, error) {
	data, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("ONTOLOGY_APPROVAL_KEY_FILE: %w", err)
	}
	key, err := reqauth.ParseKey(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, fmt.Errorf("ONTOLOGY_APPROVAL_KEY_FILE: %w", err)
	}
	gate, err := proposals.NewGate(url, key)
	if err != nil {
		return nil, fmt.Errorf("ONTOLOGY_APPROVAL_URL: %w", err)
	}
	return gate, nil
}

// pools는 연결 풀 둘. 10초짜리 질의가 몰려도 1초 안에 답할 승인 확인이 연결을 기다리지 않게 나눔.
type pools struct{ queries, checks *pgxpool.Pool }

// openPools는 접속해 보지 않음. DB에 닿는지는 readyz가 알림.
func openPools(ctx context.Context, url string) (pools, error) {
	open := func(size int32) (*pgxpool.Pool, error) {
		config, err := pgxpool.ParseConfig(url)
		if err != nil {
			return nil, fmt.Errorf("ONTOLOGY_API_DATABASE_URL: %w", err)
		}
		config.MaxConns = size
		config.MinConns, config.MinIdleConns = min(config.MinConns, size), min(config.MinIdleConns, size)
		return pgxpool.NewWithConfig(ctx, config)
	}
	queries, err := open(queryConns)
	if err != nil {
		return pools{}, err
	}
	checks, err := open(checkConns)
	if err != nil {
		queries.Close()
		return pools{}, err
	}
	return pools{queries, checks}, nil
}

func (p pools) close() {
	p.queries.Close()
	p.checks.Close()
}

func routes(p pools, s settings, meters metric.MeterProvider, log *slog.Logger) (http.Handler, error) {
	mux := http.NewServeMux()
	queries := authz.NewDecider(p.queries, s.roles)
	mux.Handle("POST /v1/query", api.Query(queries, s.set, s.keys, log))
	// 요청자의 Slack 계정은 이 워크스페이스의 것만 받음
	bots, err := authz.NewBots(queries, s.botKeys, []string{"slack:" + s.workspace})
	if err != nil {
		return nil, fmt.Errorf("ONTOLOGY_BOT_KEYS_FILE: %w", err)
	}
	mux.Handle("GET /v1/queries/{name}", api.StoredQuery(bots, s.stored, log))
	if s.engine != nil {
		searcher := search.NewSearcher(s.engine, log)
		mux.Handle("POST /v1/search", api.Search(queries, searcher, s.keys, log))
		mux.Handle("POST /v1/queries/"+api.SearchName, api.BotSearch(bots, searcher, log))
	}
	submitter, err := proposals.NewSubmitter(bots, p.queries, s.set, s.actions, s.config, s.gate)
	if err != nil {
		return nil, fmt.Errorf("ONTOLOGY_ACTION_CONFIG_FILE: %w", err)
	}
	mux.Handle("POST /v1/proposals", api.SubmitProposal(submitter, log))
	recorder, err := proposals.NewRecorder(p.queries, s.set, s.actions, meters)
	if err != nil {
		return nil, err
	}
	mux.Handle("POST /v1/proposals/{id}/decisions", api.Decide(recorder, s.keys, log))
	mux.Handle("POST /v1/proposals/{id}/executions", api.Execute(recorder, s.keys, log))
	checks := authz.NewDecider(p.checks, s.roles)
	mux.Handle("GET /v1/proposals/{id}/status", api.ProposalStatus(p.checks, s.keys, log))
	mux.Handle("GET /v1/proposals/{id}/sign-check", api.SignCheck(proposals.NewSignChecker(p.checks, s.set, s.actions, s.config), s.keys, log))
	mux.Handle("GET /v1/proposals/{id}", api.Proposal(p.checks, checks, s.set, s.keys, log))
	mux.Handle("POST /v1/authz/role-check", api.RoleCheck(checks, s.keys, log))
	mux.Handle("POST /v1/authz/room-check", api.RoomCheck(authz.NewRoom(checks, s.workspace), s.keys, log))
	mux.Handle("GET /v1/issues/{id}", api.IssueOwner(p.checks, s.set, s.keys, log))
	mux.Handle("GET /v1/reviews/{id}", api.Review(p.checks, s.keys, log))
	mux.Handle("GET /v1/daily-counts", api.DailyCounts(p.queries, s.keys, log))
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		var protected bool
		err := p.checks.QueryRow(ctx, "SELECT row_security_active('public.obj_person')").Scan(&protected)
		if err == nil && !protected {
			err = authz.ErrUnprotected
		}
		if err != nil {
			log.ErrorContext(ctx, "요청을 받을 수 없음", "error", err)
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	return api.Measure(mux, meters)
}

func serve(ctx context.Context, log *slog.Logger) error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	p, err := openPools(context.WithoutCancel(ctx), s.database)
	if err != nil {
		return err
	}
	defer p.close()
	meters, flush, err := telemetry.Meters(ctx, "ontology-api", log)
	if err != nil {
		return err
	}
	defer flush()
	handler, err := routes(p, s, meters, log)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", s.listen)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelError),
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	log.Info("요청을 받음", "address", listener.Addr().String())
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	closing, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return server.Shutdown(closing)
}
