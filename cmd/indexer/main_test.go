package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun_Config(t *testing.T) {
	for _, c := range []struct {
		args          []string
		search, wants string
		code          int
	}{
		{[]string{"rebuild"}, "http://127.0.0.1:1", "indexer reindex", 2},
		{[]string{"reindex", "now"}, "http://127.0.0.1:1", "indexer reindex", 2},
		{nil, "", "OPENSEARCH_URL", 1},
		{nil, "http://127.0.0.1:1", "ONTOLOGY_DATABASE_URL", 1},
		{[]string{"reindex"}, "http://127.0.0.1:1", "ONTOLOGY_DATABASE_URL", 1},
	} {
		t.Setenv("OPENSEARCH_URL", c.search)
		t.Setenv("ONTOLOGY_DATABASE_URL", "")
		var stderr bytes.Buffer
		if code := run(t.Context(), c.args, &stderr); code != c.code || !strings.Contains(stderr.String(), c.wants) {
			t.Errorf("%q: 종료 코드 %d, %s", c.args, code, stderr.String())
		}
	}
}
