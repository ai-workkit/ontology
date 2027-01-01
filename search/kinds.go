package search

import (
	"fmt"
	"strings"

	"ontology/defs"
)

// kind는 유형 하나에서 색인하는 속성.
type kind struct {
	title string
	words []string // 글 하나
	lists []string // 글의 목록
}

// kinds는 색인하는 유형. DB의 트리거(attach_search)와 같아야 함. 넣지 않는 유형과 이유는 docs/design/search.md
var kinds = map[string]kind{
	"Alert":       {title: "rule"},
	"Bot":         {title: "bot_id"},
	"Doc":         {title: "title"},
	"Endpoint":    {title: "route", words: []string{"service", "method"}},
	"Incident":    {title: "title"},
	"Issue":       {title: "title", words: []string{"key"}, lists: []string{"labels"}},
	"PullRequest": {title: "title", lists: []string{"labels"}},
	"Repo":        {title: "full_name", lists: []string{"topics"}},
	"Service":     {title: "name"},
	"Team":        {title: "name", words: []string{"slug"}},
	"Unit":        {title: "name"},
}

// byTable은 객체 표의 이름에서 유형을 찾음.
var byTable = func() map[string]string {
	tables := map[string]string{}
	for name := range kinds {
		tables[table(name)] = name
	}
	return tables
}()

func table(name string) string { return "obj_" + defs.TableName(name) }

const (
	byIDs = "id = ANY ($1)"
	after = "id > $1 ORDER BY id LIMIT $2"
)

// read는 where(byIDs나 after)에 맞는, 지워지지 않은 객체를 읽는 SQL.
func (k kind) read(name, where string) string {
	keywords := "'{}'::text[]"
	if len(k.words) > 0 {
		keywords = "ARRAY[" + strings.Join(k.words, ", ") + "]"
	}
	for _, list := range k.lists {
		keywords += " || " + list
	}
	return fmt.Sprintf("SELECT id, coalesce(%s, ''), array_remove(%s, NULL), markings FROM %s WHERE deleted_at IS NULL AND %s", k.title, keywords, table(name), where)
}
