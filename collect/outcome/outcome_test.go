package outcome

import (
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"
)

// 기록하는 kind는 bot-record가 변환할 때 읽는 문서의 표와 같아야 함.
func TestKindsMatchDoc(t *testing.T) {
	data, err := os.ReadFile("../../docs/design/outcomes.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(data), "\n### 기록하는 것\n")
	section, _, _ = strings.Cut(section, "\n### ")
	documented := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z0-9_]+)` \\|").FindAllStringSubmatch(section, -1) {
		documented[m[1]] = true
	}
	written := map[string]bool{}
	for _, r := range rules {
		written[r.kind] = true
	}
	if !maps.Equal(documented, written) {
		t.Errorf("문서의 kind %v, 기록하는 kind %v", documented, written)
	}
}
