package doc

import (
	"fmt"
	"strings"
	"testing"
)

func TestMentions(t *testing.T) {
	targets := []target{{"Repo", "repo", "Acme/api"}, {"Service", "hyphen", "payment-api"}, {"Service", "word", "web"}, {"Endpoint", "endpoint", "GET /v1/orders"}}
	for line, want := range map[string]string{
		"acme/api": "repo", "ACME/API를 고침": "repo", "https://github.com/acme/api/pull/1": "repo", "git@github.com:acme/api.git": "repo",
		"(acme/api).": "repo", "acme/api.": "repo", "acme/api#12": "repo",
		"acme/api-gateway": "", "acme/api2": "", "acme/api.js": "", "docs/acme/api": "", "xacme/api": "", "notgithub.io/acme/api": "",
		"acme/api-gateway와 acme/api": "repo", // 앞의 더 긴 이름에서 멈추지 않음
		"payment-api가 느림":            "hyphen", "payment-api.": "hyphen", "Payment-Api": "", "payment-api-v2": "", "acme/payment-api": "", "payment-api/main.go": "",
		"`web`을 고침": "word", "web을 고침": "", "`web/main.go`": "",
		"`GET /v1/orders`": "endpoint", "GET /v1/orders?limit=1": "endpoint", "GET /v1/orders/{id}": "", "GET /v1/orders-old": "", "TARGET /v1/orders": "", "/v1/orders": "",
		"": "",
	} {
		var got []string
		for _, end := range mentions(line, targets) {
			got = append(got, end.ID)
		}
		if g := strings.Join(got, " "); g != want {
			t.Errorf("%q: %q, 기대값 %q", line, g, want)
		}
	}
}

func TestMentionSpans(t *testing.T) {
	text := "머리말\n" + strings.Repeat("acme/api와 acme/api\n빈 줄\n", 30)
	ends := mentions(text, []target{{"Repo", "repo:1", "acme/api"}, {"Repo", "repo:2", "acme/web"}})
	if len(ends) != 1 || ends[0].ID != "repo:1" {
		t.Fatalf("언급 %v", ends)
	}
	spans := ends[0].Props["evidence_span"].([]string)
	if len(spans) != maxSpans || fmt.Sprint(spans[:3]) != "[L2 L4 L6]" {
		t.Errorf("줄 번호 %v", spans)
	}
}
