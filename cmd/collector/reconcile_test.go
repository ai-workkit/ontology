package main

import (
	"strings"
	"testing"
)

func TestRun_ReconcileRejectsBadSetup(t *testing.T) {
	const unreachable = "postgres://u:secret@127.0.0.1:1/db?sslmode=disable&connect_timeout=1"
	for name, c := range map[string]struct {
		args                 []string
		lists, objects, want string
		code                 int
	}{
		"모르는 인자":    {[]string{"reconcile", "github"}, "", unreachable, "모르는 인자", 2},
		"잘못된 차단 목록": {[]string{"reconcile"}, "edge-1", unreachable, "GATEWAY_BLOCKLISTS", 1},
		"주소 없음":     {[]string{"reconcile"}, "", "", "ONTOLOGY_DATABASE_URL가 비어 있음", 1},
		"닿지 않는 DB":  {[]string{"reconcile"}, "", unreachable, "ONTOLOGY_DATABASE_URL", 1},
	} {
		t.Run(name, func(t *testing.T) {
			setOps(t, map[string]string{"GATEWAY_BLOCKLISTS": c.lists, "ONTOLOGY_DATABASE_URL": c.objects})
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
