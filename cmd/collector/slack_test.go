package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunSlackAccess_RejectsBadSetup(t *testing.T) {
	const unreachable = "postgres://u:secret@127.0.0.1:1/db?sslmode=disable&connect_timeout=1"
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("xoxb-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		args                 []string
		team, token, objects string
		want                 string
		code                 int
	}{
		"모르는 인자":   {[]string{"slack-access", "all"}, "T1", token, unreachable, "모르는 인자", 2},
		"빈 설정":     {[]string{"slack-access"}, "", token, unreachable, "워크스페이스 ID", 3},
		"토큰이 없음":   {[]string{"slack-access"}, "T1", "", unreachable, "토큰 파일", 3},
		"주소 없음":    {[]string{"slack-access"}, "T1", token, "", "ONTOLOGY_DATABASE_URL가 비어 있음", 3},
		"닿지 않는 DB": {[]string{"slack-access"}, "T1", token, unreachable, "ONTOLOGY_DATABASE_URL", 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("SLACK_TEAM", c.team)
			t.Setenv("SLACK_TOKEN_FILE", c.token)
			t.Setenv("ONTOLOGY_DATABASE_URL", c.objects)
			var stderr strings.Builder
			if code := run(t.Context(), c.args, &stderr); code != c.code || !strings.Contains(stderr.String(), c.want) {
				t.Errorf("종료 코드 %d, 출력 %q. 기대값 %d, %q", code, stderr.String(), c.code, c.want)
			}
			if strings.Contains(stderr.String(), "secret") {
				t.Errorf("비밀값이 출력에 있음: %q", stderr.String())
			}
		})
	}
}
