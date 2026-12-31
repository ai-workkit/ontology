package main

import (
	"os"
	"strings"
	"testing"
)

// examples는 예시 파일의 사본이 든 폴더. confirm이 파일을 고치므로 저장소의 것을 넘기지 않음.
func examples(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../mapping/testdata")); err != nil {
		t.Fatal(err)
	}
	return dir + "/"
}

func TestRun(t *testing.T) {
	t.Setenv("ONTOLOGY_DEFINITIONS_DIR", "../..")
	testdata := examples(t)
	for name, c := range map[string]struct {
		args []string
		code int
		want string
	}{
		"인자 없음":      {nil, 2, "사용법"},
		"모르는 명령":     {[]string{"draft", "x"}, 2, "사용법"},
		"이름 없는 확정":   {[]string{"confirm", testdata + "draft.yaml"}, 2, "사용법"},
		"확정한 파일":     {[]string{"check", testdata + "service.yaml"}, 0, "example"},
		"확정하지 않은 파일": {[]string{"check", testdata + "draft.yaml"}, 1, "확정되지 않은 매핑"},
		"미정이 남은 확정":  {[]string{"confirm", testdata + "draft.yaml", "example"}, 1, "미정인 속성 tier"},
		"이미 확정한 것":   {[]string{"confirm", testdata + "service.yaml", "example"}, 1, "이미 있음"},
		"없는 파일":      {[]string{"check", "없음.yaml"}, 3, "없음.yaml"},
		"매핑이 아닌 파일":  {[]string{"check", testdata + "records.json"}, 3, "mapping.v1"},
		"정확도":        {[]string{"score", testdata + "draft.yaml", testdata + "service.yaml"}, 0, "정확도 4/6 (66.7%)"},
		"정답에 미정이 있음": {[]string{"score", testdata + "service.yaml", testdata + "draft.yaml"}, 3, "정답에 미정"},
	} {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			if code := run(c.args, &out, &out); code != c.code || !strings.Contains(out.String(), c.want) {
				t.Errorf("종료 코드 %d, 출력 %q. 기대값 %d, %q", code, out.String(), c.code, c.want)
			}
		})
	}
}

func TestConfirmWritesFile(t *testing.T) {
	t.Setenv("ONTOLOGY_DEFINITIONS_DIR", "../..")
	path := examples(t) + "service.yaml"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body, _, _ := strings.Cut(string(data), "\nconfirmed:")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, args := range [][]string{{"confirm", path, "example"}, {"check", path}} {
		if code := run(args, &out, &out); code != 0 {
			t.Fatalf("%v: 종료 코드 %d, 출력 %q", args, code, out.String())
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(data) {
		t.Errorf("확정한 파일이 예시와 다름: %v\n%s", err, got)
	}
}
