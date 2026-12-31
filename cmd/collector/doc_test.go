package main

import (
	"strings"
	"testing"
)

func TestRunDoc_RejectsBadSetup(t *testing.T) {
	const unreachable = "postgres://u:secret@127.0.0.1:1/db?sslmode=disable&connect_timeout=1"
	for name, c := range map[string]struct {
		args                                []string
		file, repo, markings, objects, want string
		code                                int
	}{
		"모르는 인자":   {[]string{"doc", "all"}, "docs.json", "acme/wiki", "public", unreachable, "모르는 인자", 2},
		"모르는 플래그":  {[]string{"doc", "-force"}, "docs.json", "acme/wiki", "public", unreachable, "-allow-drop", 2},
		"파일 설정 없음": {[]string{"doc"}, "", "acme/wiki", "public", unreachable, "DOC_EXPORT_FILE이 비어 있음", 3},
		"저장소 없음":   {[]string{"doc"}, "docs.json", "", "public", unreachable, "DOC_REPO", 3},
		"표지 없음":    {[]string{"doc"}, "docs.json", "acme/wiki", "", unreachable, "DOC_MARKINGS", 3},
		"주소 없음":    {[]string{"doc"}, "docs.json", "acme/wiki", "public", "", "ONTOLOGY_DATABASE_URL가 비어 있음", 3},
		"없는 본문 폴더": {[]string{"doc"}, "docs.json", "acme/wiki", "public", unreachable, "DOC_ROOT", 3},
		"닿지 않는 DB": {[]string{"doc", "-allow-drop"}, "docs.json", "acme/wiki", "public", unreachable, "ONTOLOGY_DATABASE_URL", 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DOC_EXPORT_FILE", c.file)
			t.Setenv("DOC_REPO", c.repo)
			t.Setenv("DOC_MARKINGS", c.markings)
			t.Setenv("DOC_ROOT", map[string]string{"없는 본문 폴더": "testdata/nothing"}[name])
			t.Setenv("ONTOLOGY_DATABASE_URL", c.objects)
			var stderr strings.Builder
			if code := run(t.Context(), c.args, &stderr); code != c.code || !strings.Contains(stderr.String(), c.want) {
				t.Errorf("종료 코드 %d, 출력 %q. 기대값 %d, %q", code, stderr.String(), c.code, c.want)
			}
			if strings.Contains(stderr.String(), "secret") {
				t.Errorf("비밀번호가 출력에 있음: %q", stderr.String())
			}
		})
	}
}
