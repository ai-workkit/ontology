package main

import (
	"strings"
	"testing"
)

func TestOutcomeCommand(t *testing.T) {
	t.Setenv("ONTOLOGY_OUTCOME_DATABASE_URL", "")
	t.Setenv("ONTOLOGY_ANALYST_DATABASE_URL", "")
	for name, c := range map[string]struct {
		args []string
		code int
		want string
	}{
		"모르는 인자":       {[]string{"outcome", "exprot"}, 2, "모르는 인자"},
		"기록의 접속이 없음":   {[]string{"outcome"}, 1, "ONTOLOGY_OUTCOME_DATABASE_URL가 비어 있음"},
		"내보내기의 접속이 없음": {[]string{"outcome", "export"}, 1, "ONTOLOGY_ANALYST_DATABASE_URL가 비어 있음"},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr strings.Builder
			if code := run(t.Context(), c.args, &stderr); code != c.code || !strings.Contains(stderr.String(), c.want) {
				t.Errorf("종료 코드 %d, 출력 %q. 기대값 %d, %q", code, stderr.String(), c.code, c.want)
			}
		})
	}
}
