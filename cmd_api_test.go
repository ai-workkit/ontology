package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
)

const apiKeyText = "0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c"

// newAPI는 서명을 확인하고 status와 body로 답하는 질의 API의 주소와, 받은 본문이다.
func newAPI(t *testing.T, status int, body string) (string, *[]map[string]any) {
	t.Helper()
	key, err := reqauth.ParseKey(apiKeyText)
	if err != nil {
		t.Fatal(err)
	}
	asked := &[]map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if caller, err := reqauth.Verify(map[string][]reqauth.Key{"ontology-ui": {key}}, r, data, time.Now()); err != nil || caller != "ontology-ui" || r.URL.Path != "/v1/query" {
			t.Errorf("%s: 호출자 %q, %v", r.URL, caller, err)
		}
		var q map[string]any
		if err := json.Unmarshal(data, &q); err != nil {
			t.Error(err)
		}
		*asked = append(*asked, q)
		if status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	setAPI(t, apiKeyText)
	return server.URL, asked
}

func setAPI(t *testing.T, key string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(file, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONTOLOGY_API_KEY_FILE", file)
	t.Setenv("ONTOLOGY_SUBJECT", "person:1")
}

func TestAPIRefusesBeforeAsking(t *testing.T) {
	for name, c := range map[string]struct {
		subject, key string
		args         []string
		want         string
	}{
		"저널에만 있는 명령": {"person:1", apiKeyText, []string{"-api", "http://127.0.0.1:1", "show", "Deploy", "x"}, "list와 count에만"},
		"저장된 질의":     {"person:1", apiKeyText, []string{"-api", "http://127.0.0.1:1", "q", "results"}, "list와 count에만"},
		"저널과 함께":     {"person:1", apiKeyText, []string{"-api", "http://127.0.0.1:1", "-d", "x", "list", "Deploy"}, "함께 쓸 수 없습니다 (-d)"},
		"요약과 함께":     {"person:1", apiKeyText, []string{"-api", "http://127.0.0.1:1", "-stat", "x", "count", "Deploy", "env"}, "함께 쓸 수 없습니다 (-stat)"},
		"평문 주소":      {"person:1", apiKeyText, []string{"-api", "http://ontology.example", "list", "Deploy"}, "https여야"},
		"주소에 비밀번호":   {"person:1", apiKeyText, []string{"-api", "https://u:secret@ontology.example", "list", "Deploy"}, "사용자 정보"},
		"사람이 아님":     {"team:1", apiKeyText, []string{"-api", "http://127.0.0.1:1", "list", "Deploy"}, "ONTOLOGY_SUBJECT"},
		"키가 아님":      {"person:1", "secret", []string{"-api", "http://127.0.0.1:1", "list", "Deploy"}, "ONTOLOGY_API_KEY_FILE"},
		"모르는 종류":     {"person:1", apiKeyText, []string{"-api", "http://127.0.0.1:1", "list", "run"}, `"run"를 모릅니다`},
		"모르는 열":      {"person:1", apiKeyText, []string{"-api", "http://127.0.0.1:1", "count", "Deploy", "nope"}, `"nope"가 없습니다`},
	} {
		t.Run(name, func(t *testing.T) {
			setAPI(t, c.key)
			t.Setenv("ONTOLOGY_SUBJECT", c.subject)
			var out bytes.Buffer
			err := run(c.args, &out, quiet(), testNow)
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "secret") {
				t.Errorf("오류 %v, 기대값 %q", err, c.want)
			}
		})
	}
}

func TestAPIAnswers(t *testing.T) {
	object := `{"objects":[{"type":"Team","id":"team:a","properties":{"channel_id":null,"name":"가\n나","oncall_schedule_ref":"","parent":null,"slug":"a"}}],"next":""}`
	address, asked := newAPI(t, 200, object)
	if got, want := table(t, "-api", address+"/", "list", "Team", "slug=a"), "key\tchannel_id\tname\toncall_schedule_ref\tparent\tslug\nteam:a\t\t가 나\t\t\ta\n"; got != want {
		t.Errorf("%q, 기대값 %q", got, want)
	}
	zone, err := localZone()
	if err != nil {
		t.Fatal(err)
	}
	q := (*asked)[0]
	if q["subject"] != "person:1" || q["type"] != "Team" || q["time_zone"] != zone || q["limit"] != 10000.0 || q["where"].([]any)[0] != "slug=a" {
		t.Errorf("보낸 질의 %v", q)
	}
	for name, c := range map[string]struct {
		status     int
		body, want string
	}{
		"거부한 까닭":    {400, `{"code":"bad_request","reason":"없는 속성"}`, "400 bad_request로 답했습니다: 없는 속성"},
		"JSON이 아님":  {502, `<html>`, "502로 답했습니다"},
		"다른 곳으로 보냄": {302, ``, "302로 답했습니다"},
		"잘린 응답":     {200, object[:40], "읽을 수 없습니다"},
		"나눈 응답":     {200, strings.Replace(object, `"next":""`, `"next":"x"`, 1), "나눠 보냈습니다"},
		"정의가 다름":    {200, strings.Replace(object, `"slug":"a"`, `"slag":"a"`, 1), "Team의 slug가 없습니다"},
	} {
		t.Run(name, func(t *testing.T) {
			address, asked := newAPI(t, c.status, c.body)
			var out bytes.Buffer
			if err := run([]string{"-api", address, "list", "Team"}, &out, quiet(), testNow); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("오류 %v, 기대값 %q", err, c.want)
			}
			if len(*asked) != 1 {
				t.Errorf("질의를 %d번 보냄", len(*asked))
			}
		})
	}
}

func TestAPICounts(t *testing.T) {
	address, _ := newAPI(t, 200, `{"counts":[{"values":[""],"count":1},{"values":["=a"],"count":2},{"values":[null],"count":4}]}`)
	if got, want := table(t, "-api", address, "-csv", "count", "BotRun", "model"), "model,count\n,5\n'=a,2\n"; got != want {
		t.Errorf("빈 글자와 없는 값: %q, 기대값 %q", got, want)
	}
	// 수인 칸의 -는 스프레드시트의 수식이 아니라서 '를 붙이지 않는다
	address, _ = newAPI(t, 200, `{"counts":[{"values":[-0.5],"count":1}]}`)
	if got, want := table(t, "-api", address, "-csv", "count", "BotRun", "cost_usd"), "cost_usd,count\n-0.5,1\n"; got != want {
		t.Errorf("음수: %q, 기대값 %q", got, want)
	}
}
