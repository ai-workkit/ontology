package search

import (
	"fmt"
	"slices"
	"strings"

	"ontology/defs"
)

// kind는 유형 하나에서 색인하는 속성.
type kind struct {
	title string
	keys  []string // 제목처럼 객체를 가리키는 글. 정확 일치로도 찾음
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
	"Issue":       {title: "title", keys: []string{"key"}, lists: []string{"labels"}},
	"PullRequest": {title: "title", lists: []string{"labels"}},
	"Repo":        {title: "full_name", lists: []string{"topics"}},
	"Service":     {title: "name"},
	"Team":        {title: "name", keys: []string{"slug"}},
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

// texts는 색인하는 글 하나짜리 속성. 제목이 처음임.
func (k kind) texts() []string { return slices.Concat([]string{k.title}, k.keys, k.words) }

// Searchable은 찾을 수 있는 유형인지 봄.
func Searchable(name string) bool {
	_, ok := kinds[name]
	return ok
}

// read는 where(byIDs나 after)에 맞는, 지워지지 않은 객체를 읽는 SQL.
func (k kind) read(name, where string) string {
	keywords := "'{}'::text[]"
	if words := k.texts()[1:]; len(words) > 0 {
		keywords = "ARRAY[" + strings.Join(words, ", ") + "]"
	}
	for _, list := range k.lists {
		keywords += " || " + list
	}
	return fmt.Sprintf("SELECT id, coalesce(%s, ''), array_remove(%s, NULL), markings FROM %s WHERE deleted_at IS NULL AND %s", k.title, keywords, table(name), where)
}

// equal은 ID가 $1이거나 제목과 keys가 대소문자를 무시하고 $1과 같은, 지워지지 않은 객체를 $2개까지 읽는 SQL.
// 열마다 migrations/0038_search_exact.sql의 인덱스가 있어야 함.
func (k kind) equal(name string) string {
	where := "id = $1"
	for _, column := range append([]string{k.title}, k.keys...) {
		where += " OR " + column + " = $1 COLLATE search_text"
	}
	return fmt.Sprintf("SELECT id, coalesce(%s, '') FROM %s WHERE deleted_at IS NULL AND (%s) ORDER BY id LIMIT $2", k.title, table(name), where)
}
