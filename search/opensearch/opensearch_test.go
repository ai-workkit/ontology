package opensearch

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ontology/search"
)

func TestNew(t *testing.T) {
	for _, c := range []struct {
		url, user, password string
		ok                  bool
	}{
		{"https://search.example:9200", "indexer", "secret", true},
		{"https://search.example:9200/", "", "", true},
		{"http://127.0.0.1:9200", "", "", true},
		{"http://localhost:9200", "", "", true},
		{"http://search.example:9200", "indexer", "secret", false},
		{"https://indexer:hunter2@search.example", "", "", false},
		{"https://indexer:hunter2@search.example:x", "", "", false},
		{"https://search.example", "indexer", "", false},
		{"https://search.example", "", "secret", false},
		{"search.example:9200", "", "", false},
		{"", "", "", false},
	} {
		t.Setenv("OPENSEARCH_URL", c.url)
		t.Setenv("OPENSEARCH_USERNAME", c.user)
		t.Setenv("OPENSEARCH_PASSWORD", c.password)
		_, err := New()
		if (err == nil) != c.ok {
			t.Errorf("%q %q: %v", c.url, c.user, err)
		}
		if err != nil && (strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "secret")) {
			t.Errorf("오류에 비밀번호가 나옴: %v", err)
		}
	}
}

// server는 경로마다 정한 답을 주는 가짜 OpenSearch에 접속한 클라이언트.
func server(t *testing.T, handle http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(handle)
	t.Cleanup(s.Close)
	t.Setenv("OPENSEARCH_URL", s.URL)
	t.Setenv("OPENSEARCH_USERNAME", "indexer")
	t.Setenv("OPENSEARCH_PASSWORD", "secret")
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func item(status int, kind string) string {
	return fmt.Sprintf(`{"index":{"status":%d,"error":{"type":%q,"reason":"Preview of field's value: '비밀 제목'"}}}`, status, kind)
}

func TestApply_Answers(t *testing.T) {
	const two = `{"ontology-search-1":{"aliases":{"ontology-search":{},"ontology-search-1-write":{}}},"ontology-search-2":{"aliases":{"ontology-search-2-write":{}}}}`
	for name, c := range map[string]struct {
		aliases, bulk string
		status        int
		rejected      string
		fails         bool
	}{
		"모두 씀":        {two, item(201, "") + "," + item(200, "") + "," + item(200, "") + "," + item(409, "version_conflict_engine_exception"), 200, "", false},
		"한 색인이 거부함":   {two, item(200, "") + "," + item(200, "") + "," + item(200, "") + "," + item(400, "mapper_parsing_exception"), 200, "doc:b", false},
		"밀려 있음":       {two, item(200, "") + "," + item(429, "rejected_execution_exception") + "," + item(200, "") + "," + item(200, ""), 200, "", true},
		"그 사이 지워진 색인": {two, item(200, "") + "," + item(404, "index_not_found_exception") + "," + item(200, "") + "," + item(200, ""), 200, "", true},
		"모자란 답":       {two, item(200, ""), 200, "", true},
		"서버 오류":       {two, item(200, ""), 503, "", true},
		"다른 곳으로 보냄":   {two, item(200, ""), 307, "", true},
		"색인이 없음":      {`{}`, "", 200, "", true},
	} {
		client := server(t, func(w http.ResponseWriter, r *http.Request) {
			if user, password, _ := r.BasicAuth(); user != "indexer" || password != "secret" {
				t.Errorf("%s: 계정 %q", name, user)
			}
			if strings.HasPrefix(r.URL.Path, "/_alias/") {
				_, _ = io.WriteString(w, c.aliases)
				return
			}
			if r.URL.Path != "/_bulk" || r.URL.Query().Get("require_alias") != "true" {
				t.Errorf("%s: 모르는 요청 %s", name, r.URL)
			}
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, `{"errors":true,"items":[`+c.bulk+`]}`)
		})
		rejected, err := client.Apply(t.Context(), []search.Change{{ID: "doc:a", Version: 1, Document: &search.Document{Kind: "Doc", Title: "비밀 제목"}}, {ID: "doc:b", Version: 2}})
		var got string
		for id, reason := range rejected {
			got += id
			if strings.Contains(reason.Error(), "비밀") {
				t.Errorf("%s: 오류에 제목이 나옴: %v", name, reason)
			}
		}
		if (err != nil) != c.fails || got != c.rejected {
			t.Errorf("%s: 거부 %q, %v", name, got, err)
		}
	}
}

func TestSearch_HidesText(t *testing.T) {
	client := server(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"type":"query_shard_exception","reason":"failed to create query: 비밀 제목"}}`)
	})
	if _, err := client.Search(context.Background(), search.Query{Text: "비밀 제목", Limit: 1}); err == nil || strings.Contains(err.Error(), "비밀") || !strings.Contains(err.Error(), "query_shard_exception") {
		t.Errorf("찾기의 오류 %v", err)
	}
}
