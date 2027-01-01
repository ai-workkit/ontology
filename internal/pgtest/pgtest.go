//go:build integration

// Package pgtest는 Postgres 테스트가 함께 쓰는 배포 순서와 접속 도우미.
package pgtest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 배포에서 쓰는 도구와 역할. 도구는 PGSSLMODE=verify-full만 받아 TLS를 켠 서버가 필요함(tools/postgres-tls.sh).
// 도구도 마이그레이션 뒤에 권한을 맞춤. botDeploy의 권한 SQL은 아래에서 한 번 더 실행함.
// botDeploy 뒤에 bot-deploy의 sql/이 바뀌면 tools/deploysql/check.sh의 정기 검사가 실패함.
const (
	botMigrate = "github.com/ai-workkit/bot-deploy/tools/migrate@94d6b9eacbe8180d4015c5db5120a6eb1a2df5a8"
	botDeploy  = "github.com/ai-workkit/bot-deploy@a56af90c402be476c9bb9dca5e83faf3911e23cb"
)

const (
	Database = "ontology" // bot-deploy의 권한 SQL이 이 이름을 씀
	Owner    = "ontology"
	Password = "test"
)

// Run은 명령의 출력을 돌려줌. 실패하면 테스트를 멈춤.
func Run(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", cmd.Path, err, out)
	}
	return string(out)
}

func psql(args ...string) *exec.Cmd {
	return exec.Command("psql", append([]string{"-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1"}, args...)...)
}

// As는 역할의 비밀번호로 접속하는 psql. user가 비면 PG* 환경 변수의 superuser임.
func As(user string, args ...string) *exec.Cmd {
	cmd := psql(append([]string{"-d", Database}, args...)...)
	if user != "" {
		cmd.Env = append(os.Environ(), "PGUSER="+user, "PGPASSWORD="+Password)
	}
	return cmd
}

// Denied는 문장이 권한 때문에 거부되는지 봄.
func Denied(t *testing.T, user, sql string) {
	t.Helper()
	out, err := As(user, "-c", sql).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "permission denied") {
		t.Errorf("%s의 %s: 오류 %v, %s", user, sql, err, out)
	}
}

// botDeployFile은 고정한 bot-deploy에서 파일의 경로를 돌려줌.
func botDeployFile(t *testing.T, name string) string {
	t.Helper()
	var module struct{ Dir string }
	download, err := exec.Command("go", "mod", "download", "-json", botDeploy).Output()
	if err != nil {
		t.Fatalf("bot-deploy를 받지 못함: %v\n%s", err, download)
	}
	if err := json.Unmarshal(download, &module); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(module.Dir, name)
}

// DeployGrants는 bot-deploy의 접속 권한 SQL을 DB 소유자로 실행함. 배포의 마지막 단계임.
func DeployGrants(t *testing.T) {
	t.Helper()
	Run(t, As(Owner, "-f", botDeployFile(t, "sql/roles/ontology.sql")))
}

// RuntimeRoles는 runtime-pg의 로그인 역할을 bot-deploy의 SQL로 만듦. bot-runtime의 마이그레이션이 이 역할에 권한을 줌.
// 역할은 서버 전체에 생기므로 버려도 되는 서버에서만 실행함. 이 역할에 권한을 준 DB는 호출한 쪽이 먼저 지움.
func RuntimeRoles(t *testing.T) {
	t.Helper()
	names := []string{"runtime", "bot_approval", "bot_runtime", "bot_gateway", "bot_dispatcher", "bot_worker", "bot_publisher",
		"bot_budget_api", "bot_external_worker", "bot_ontology_collector"}
	create := psql("-d", "postgres", "-f", botDeployFile(t, "sql/roles/create/runtime.sql"))
	create.Env = os.Environ()
	for _, name := range names {
		create.Env = append(create.Env, "PASSWORD_"+name+"="+Password)
	}
	t.Cleanup(func() { Run(t, psql("-d", "postgres", "-c", "DROP ROLE IF EXISTS "+strings.Join(names, ", "))) })
	Run(t, create)
}

// Deploy는 bot-deploy의 순서대로 역할, 마이그레이션, 접속 권한을 적용함.
// 역할은 서버 전체에 생기므로 버려도 되는 서버에서만 실행함. 같은 이름의 DB가 있으면 실패함.
func Deploy(t *testing.T) {
	t.Helper()
	createRoles := botDeployFile(t, "sql/roles/create/ontology.sql")
	bin := t.TempDir()
	install := exec.Command("go", "install", botMigrate)
	install.Env = append(os.Environ(), "GOBIN="+bin)
	Run(t, install)

	Run(t, psql("-d", "postgres", "-c", "CREATE DATABASE "+Database))
	t.Cleanup(func() {
		Run(t, psql("-d", "postgres", "-c", "DROP DATABASE "+Database))
		Run(t, psql("-d", "postgres", "-c", `DO $$ DECLARE r name; BEGIN
			FOR r IN SELECT rolname FROM pg_roles WHERE rolname LIKE 'ontology%' OR rolname = 'action_audit' LOOP EXECUTE format('DROP ROLE %I', r); END LOOP; END $$`))
	})
	roles := psql("-d", "postgres", "-f", createRoles)
	roles.Env = os.Environ()
	for _, name := range []string{Owner, "ontology_analyst", "ontology_api", "ontology_derive", "ontology_sync", "ontology_export", "ontology_backup"} {
		roles.Env = append(roles.Env, "PASSWORD_"+name+"="+Password)
	}
	Run(t, roles)
	Run(t, psql("-d", "postgres", "-c", "ALTER DATABASE "+Database+" OWNER TO "+Owner))

	secret := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(secret, []byte(Password), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(strings.TrimSpace(Run(t, exec.Command("go", "env", "GOMOD"))))
	up := exec.Command(filepath.Join(bin, "migrate"), "up", "-dir", filepath.Join(root, "migrations"))
	up.Env = append(os.Environ(), "MIGRATE_SERVICE=ontology", "MIGRATE_RELEASE=test", "MIGRATE_PASSWORD_FILE="+secret,
		"PGDATABASE="+Database, "PGUSER="+Owner)
	Run(t, up)
	DeployGrants(t)
}
