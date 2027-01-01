// Package alerts는 경보 규칙이 테스트와 코드에 맞는지 봄. 규칙의 판정은 tools/alerts.sh가 promtool로 봄.
package alerts

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func read(t *testing.T, path string, value any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, value); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

type rules struct {
	Groups []struct {
		Rules []struct {
			Alert, Expr string
			Labels      map[string]string
		}
	}
}

func TestEveryAlertHasBothCases(t *testing.T) {
	var r rules
	read(t, "ontology.yaml", &r)
	files, err := filepath.Glob("*_test.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("테스트 파일 %v, %v", files, err)
	}
	fires, quiet := map[string]bool{}, map[string]bool{}
	for _, file := range files {
		var suite struct {
			Tests []struct {
				Cases []struct {
					Name   string `yaml:"alertname"`
					Alerts []any  `yaml:"exp_alerts"`
				} `yaml:"alert_rule_test"`
			}
		}
		read(t, file, &suite)
		for _, test := range suite.Tests {
			for _, c := range test.Cases {
				if len(c.Alerts) > 0 {
					fires[c.Name] = true
				} else {
					quiet[c.Name] = true
				}
			}
		}
	}
	alerts := 0
	for _, group := range r.Groups {
		for _, rule := range group.Rules {
			if rule.Alert == "" {
				continue
			}
			alerts++
			if !fires[rule.Alert] || !quiet[rule.Alert] {
				t.Errorf("%s: 울리는 사례 %v, 울리지 않는 사례 %v", rule.Alert, fires[rule.Alert], quiet[rule.Alert])
			}
			if s := rule.Labels["severity"]; s != "page" && s != "ticket" {
				t.Errorf("%s의 severity %q", rule.Alert, s)
			}
		}
	}
	if alerts == 0 {
		t.Error("경보가 없음")
	}
}

func code(t *testing.T) []byte {
	t.Helper()
	var code bytes.Buffer
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		data, err := os.ReadFile(path)
		code.Write(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return code.Bytes()
}

// Prometheus가 job과 instance를 service.name과 service.instance.id로 덮어써 지표가 적은 값은 사라짐.
func TestLabelsAreNotReserved(t *testing.T) {
	code := code(t)
	if !regexp.MustCompile(`attribute\.String\("source"`).Match(code) {
		t.Fatal("속성을 붙이는 코드를 찾지 못함")
	}
	for _, found := range regexp.MustCompile(`attribute\.\w+\("(job|instance)"`).FindAll(code, -1) {
		t.Errorf("Prometheus가 덮어쓰는 속성 %s", found)
	}
}

// 이름이 틀린 규칙은 오류 없이 영영 울리지 않음.
func TestMetricsExist(t *testing.T) {
	code := code(t)
	var r rules
	read(t, "ontology.yaml", &r)
	seen := 0
	for _, group := range r.Groups {
		for _, rule := range group.Rules {
			for _, name := range regexp.MustCompile(`\bontology_[a-z_]+`).FindAllString(rule.Expr, -1) {
				seen++
				base := strings.TrimSuffix(strings.TrimSuffix(name, "_bucket"), "_count")
				if !bytes.Contains(code, []byte(`"`+base+`"`)) {
					t.Errorf("코드에 없는 지표 %s", name)
				}
			}
		}
	}
	if seen == 0 {
		t.Error("규칙이 보는 지표가 없음")
	}
}

// 호출을 받은 사람이 경보 이름으로 절차를 찾을 수 있어야 함.
func TestEveryPageHasRunbook(t *testing.T) {
	index, err := os.ReadFile("../runbooks/README.md")
	if err != nil {
		t.Fatal(err)
	}
	var r rules
	read(t, "ontology.yaml", &r)
	pages := map[string]bool{}
	for _, group := range r.Groups {
		for _, rule := range group.Rules {
			if rule.Labels["severity"] == "page" {
				pages[rule.Alert] = true
			}
		}
	}
	listed := map[string]bool{}
	for _, row := range regexp.MustCompile("(?m)^\\| `(\\w+)` \\| \\[[^]]+\\]\\(([a-z-]+\\.md)#([a-z]+)\\) \\|$").FindAllStringSubmatch(string(index), -1) {
		name, file, anchor := row[1], row[2], row[3]
		listed[name] = true
		text, err := os.ReadFile("../runbooks/" + file)
		if err != nil {
			t.Error(err)
			continue
		}
		if anchor != strings.ToLower(name) || !strings.Contains(string(text), "\n## "+name+"\n") {
			t.Errorf("%s의 절이 %s에 없음", name, file)
		}
		if !pages[name] {
			t.Errorf("%s는 호출 경보가 아님", name)
		}
	}
	for name := range pages {
		if !listed[name] {
			t.Errorf("%s의 런북이 없음", name)
		}
	}
}
