package deploysql

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 고정 커밋 뒤의 sql/ 변경만 알리고, 고정 커밋을 읽거나 찾지 못하면 실패하는지 봄.
func TestCheck(t *testing.T) {
	script := read(t, "check.sh")
	pgtest := read(t, "../../internal/pgtest/pgtest.go")
	pinned := regexp.MustCompile(`bot-deploy@[0-9a-f]{40}`)
	if !pinned.MatchString(pgtest) {
		t.Fatal("pgtest.go에 고정 커밋이 없음")
	}
	for name, test := range map[string]struct {
		later   string // 고정 커밋 뒤에 main에서 바뀐 파일
		pin     string // 비면 main의 첫 커밋
		refusal string
	}{
		"같음":          {},
		"sql_밖의_변경":   {later: "compose/sql.yaml"},
		"sql_변경":      {later: "sql/roles/ontology.sql", refusal: "sql/roles/ontology.sql"},
		"sql_새_파일":    {later: "sql/roles/new.sql", refusal: "sql/roles/new.sql"},
		"main에_없는_커밋": {pin: strings.Repeat("0", 40), refusal: "bot-deploy main에 없음"},
		"커밋이_아닌_고정":   {pin: "main", refusal: "고정 커밋을 읽지 못함"},
		"main_밖의_브랜치": {pin: "side", refusal: "bot-deploy main에 없음"},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := t.TempDir()
			t.Chdir(upstream)
			git(t, "init", "-q", "-b", "main")
			write(t, "sql/roles/ontology.sql", "SELECT 1;\n")
			git(t, "add", ".")
			git(t, "commit", "-q", "-m", "pinned")
			pin := test.pin
			switch pin {
			case "":
				pin = git(t, "rev-parse", "HEAD")
			case "side":
				git(t, "checkout", "-q", "-b", "side")
				git(t, "commit", "-q", "--allow-empty", "-m", "side")
				pin = git(t, "rev-parse", "HEAD")
				git(t, "checkout", "-q", "main")
			}
			if test.later != "" {
				write(t, test.later, "SELECT 2;\n")
				git(t, "add", ".")
				git(t, "commit", "-q", "-m", "later")
			}

			t.Chdir(t.TempDir())
			write(t, "tools/deploysql/check.sh", script)
			write(t, "internal/pgtest/pgtest.go", pinned.ReplaceAllLiteralString(pgtest, "bot-deploy@"+pin))
			t.Setenv("BOT_DEPLOY_REPO", upstream)
			out, err := exec.Command("bash", "tools/deploysql/check.sh").CombinedOutput()
			if test.refusal == "" && err != nil {
				t.Errorf("오류 %v\n%s", err, out)
			}
			if test.refusal != "" && (err == nil || !strings.Contains(string(out), test.refusal)) {
				t.Errorf("오류 %v, 원함 %q\n%s", err, test.refusal, out)
			}
		})
	}
}

func read(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func write(t *testing.T, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
