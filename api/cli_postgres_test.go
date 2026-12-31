//go:build integration

package api

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"ontology/authz"
	"ontology/internal/pgtest"
)

// journalRows는 실행 셋과 단계 다섯. {n}은 오늘 정오에서 n일 전(UTC)의 밀리초.
const journalRows = `
INSERT INTO runs (id, task_id, title, started_at, ended_at, outcome, cost_micros) VALUES
	(1, 'T-1', '가', {20}, {20}, 'escalated', 1500000), (2, 'T-1', '가', {9}, {9}, 'published', 250000), (3, 'T-2', '나', {1}, NULL, '', 0);
INSERT INTO steps (id, run_id, attempt, name, ok, detail, started_at, ended_at) VALUES
	(1, 1, 1, 'verify', 0, '', {20}, {20}), (2, 1, 2, 'verify', 1, '', {20}, {19}), (3, 2, 1, '=리뷰', 1, '', {9}, {9}),
	(4, 2, 1, 'verify', 1, '', {8}, 0), (5, 3, 10, '', 0, '', {1} + 5 * 3600000, 0); -- 5번은 UTC와 서울의 날짜가 다름
-- 수집기가 저널을 객체로 옮기는 대응. 저널 모드도 이 뷰를 읽어 같은 이름으로 물음
CREATE VIEW bot_run AS SELECT 'bot_run:sf-' || id AS id, 'software-factory' AS bot, cost_micros / 1000000.0 AS cost_usd, outcome AS execution_status,
	CAST(NULL AS INTEGER) AS latency_ms, NULL AS model, NULL AS prompt_version, task_id AS task_key, NULL AS trace_id, NULL AS trigger,
	CAST(NULL AS INTEGER) AS unverified, CAST(NULL AS INTEGER) AS verified FROM runs;
CREATE VIEW check_run AS SELECT 'check_run:sf-' || id AS id, attempt, ended_at AS completed_at, CASE ok WHEN 1 THEN 'success' ELSE 'failure' END AS conclusion,
	NULL AS head_sha, name, started_at, CASE ended_at WHEN 0 THEN 'in_progress' ELSE 'completed' END AS status, NULL AS workflow_ref FROM steps;
`

const journalSchema = `objects:
  bot_run:
    table: bot_run
    key: id
    properties: [bot, cost_usd, execution_status, latency_ms, model, prompt_version, task_key, trace_id, trigger, unverified, verified]
    numbers: [latency_ms, unverified, verified]
  check_run:
    table: check_run
    key: id
    properties: [attempt, completed_at, conclusion, head_sha, name, started_at, status, workflow_ref]
    times: [completed_at, started_at]
    numbers: [attempt]
`

// 저널을 읽은 결과와, 그 저널을 수집한 객체를 API로 읽은 결과가 바이트까지 같은지 실제 명령으로 봄.
func TestCLIMatchesAPI(t *testing.T) {
	pgtest.Deploy(t)
	api, admin := connect(t, "ontology_api"), connect(t, "")
	f, err := os.Open("../authz/testdata/roles.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	config, err := authz.ReadConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	e := env{t, api, admin, authz.NewDecider(api, config)}
	e.person("person:1")
	e.repo("repo:1", "private", "person:1")
	e.object("check_run", "check_run:hidden", "{repo:2}", `{"name": "verify"}`) // 볼 수 없는 객체는 세지도 않음

	dir := t.TempDir()
	journal, schema, key, binary := filepath.Join(dir, "journal.db"), filepath.Join(dir, "schema.yaml"), filepath.Join(dir, "key"), filepath.Join(dir, "ontology")
	e.collect(journal)
	for path, text := range map[string]string{schema: journalSchema, key: strings.Repeat("0c", 32)} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = ".."
	pgtest.Run(t, build)
	server := httptest.NewServer(Query(e.decider, definitions(t), queryKeys(t), slog.New(slog.DiscardHandler)))
	t.Cleanup(server.Close)

	command := func(zone string, args ...string) (string, int) {
		cmd := exec.CommandContext(t.Context(), binary, args...)
		cmd.Env = append(os.Environ(), "TZ="+zone, "ONTOLOGY_SUBJECT=person:1", "ONTOLOGY_API_KEY_FILE="+key)
		out, err := cmd.Output()
		exit, failed := errors.AsType[*exec.ExitError](err)
		if err != nil && !failed {
			t.Fatal(err)
		}
		if failed {
			return string(out) + string(exit.Stderr), exit.ExitCode()
		}
		return string(out), 0
	}
	day := func(ago int) string { return noon(ago).Format(time.DateOnly) }
	for _, c := range []struct {
		args  string // 빈칸으로 나눔
		lines int    // 결과의 줄 수. 둘 다 비어서 같은 것을 거름. 날, 주, 달로 묶으면 오늘과 시간대에 따라 달라져 이보다 적지 않은지만 봄
	}{
		{"list bot_run", 4},
		{"list bot_run task_key=T-1", 3},
		{"list bot_run execution_status!=escalated", 3},
		{"list bot_run execution_status=", 2},
		{"list check_run", 6},
		{"list check_run name=verify attempt>=2", 2},
		{"list check_run attempt<10", 5},
		{"list check_run completed_at=", 3},
		{"list check_run completed_at!=", 4},
		{"list check_run started_at>=" + day(9), 4},
		{"list check_run started_at<=" + day(9), 4},
		{"list check_run started_at>" + day(9) + "T22:00", 3},
		{"list check_run started_at<" + day(9) + "T12:00:00+00:00", 3},
		{"list check_run started_at>=15d", 4},
		{"list check_run name=nope", 1},
		{"-csv list check_run", 6},
		{"-json list check_run conclusion=success", 41},
		{"-json list check_run name=nope", 1},
		{"-fail list check_run name=verify", 4},
		{"-fail list check_run name=nope", 1},
		{"count bot_run execution_status", 4},
		{"count bot_run cost_usd", 4},
		{"count check_run name", 4},
		{"count check_run name,conclusion", 5},
		{"count check_run attempt", 4},
		{"count check_run started_at", 5},
		{"count check_run started_at:day", 21},
		{"count check_run started_at:day started_at>=" + day(9) + " started_at<" + day(5), 5},
		{"count check_run completed_at:day,name completed_at>=" + day(25), 50},
		{"count check_run started_at:week,conclusion started_at>=4w", 11},
		{"count check_run started_at:month name=nope started_at>=" + day(1), 2},
		{"-json count check_run name", 14},
		{"-csv count check_run name", 4},
		{"-wide count check_run name,conclusion", 4},
		{"-share count check_run started_at:day,conclusion", 21},
		{"-delta count check_run started_at:day", 21},
		{"-ratio conclusion=success count check_run name", 4},
		{"-fail count check_run name name=nope", 1},
	} {
		for _, zone := range []string{"Asia/Seoul", "America/Los_Angeles"} {
			t.Run(zone+"/"+c.args, func(t *testing.T) {
				t.Parallel()
				args := strings.Fields(c.args)
				want, wantCode := command(zone, append([]string{"-s", schema, "-d", journal}, args...)...)
				for i, arg := range args {
					args[i] = cmp.Or(map[string]string{"bot_run": "BotRun", "check_run": "CheckRun"}[arg], arg)
				}
				got, code := command(zone, append([]string{"-api", server.URL}, args...)...)
				if got != want || code != wantCode {
					t.Errorf("API %d\n%s저널 %d\n%s", code, got, wantCode, want)
				}
				if n := strings.Count(want, "\n"); n < c.lines || n > c.lines && !strings.Contains(c.args, "_at:") {
					t.Errorf("결과가 %d줄, 기대값 %d\n%s", n, c.lines, want)
				}
			})
		}
	}
}

func noon(ago int) time.Time {
	return time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -ago).Add(12 * time.Hour)
}

// collect는 팩토리의 표 정의로 저널을 만들고 뷰의 행을 객체로 씀. 저널의 0은 없는 시각임.
func (e env) collect(path string) {
	e.Helper()
	ddl, err := os.ReadFile("../testdata/factory-journal.sql")
	if err != nil {
		e.Fatal(err)
	}
	rows := journalRows
	for ago := range 30 {
		rows = strings.ReplaceAll(rows, fmt.Sprintf("{%d}", ago), fmt.Sprint(noon(ago).UnixMilli()))
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		e.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(string(ddl) + rows); err != nil {
		e.Fatal(err)
	}
	for table, query := range map[string]string{
		"bot_run": `SELECT id, json_object('bot', bot, 'cost_usd', cost_usd, 'execution_status', execution_status, 'task_key', task_key) FROM bot_run`,
		"check_run": `SELECT id, json_object('attempt', attempt, 'conclusion', conclusion, 'name', name, 'status', status,
			'started_at', strftime('%Y-%m-%dT%H:%M:%SZ', started_at / 1000, 'unixepoch'),
			'completed_at', strftime('%Y-%m-%dT%H:%M:%SZ', nullif(completed_at, 0) / 1000, 'unixepoch')) FROM check_run`,
	} {
		objects, err := db.Query(query)
		if err != nil {
			e.Fatal(err)
		}
		for objects.Next() {
			var id, properties string
			if err := objects.Scan(&id, &properties); err != nil {
				e.Fatal(err)
			}
			markings := "{}"
			if table == "check_run" {
				markings = "{repo:1}"
			}
			e.object(table, id, markings, properties)
		}
		if err := objects.Err(); err != nil {
			e.Fatal(err)
		}
	}
}
