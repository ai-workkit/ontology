package doc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"ontology/collect/core"
)

const (
	extractor = "doc_extract" // links/doc_mentions.yaml의 writer
	maxSpans  = 20            // 언급 하나에 남기는 줄 번호의 수
)

// ErrOtherBody는 문서의 본문이 목록을 내보낸 때와 다르다는 오류. 줄 번호가 source_hash의 본문을 가리키지 않게 됨.
var ErrOtherBody = errors.New("본문이 source_hash와 다름")

// target은 문서가 언급할 수 있는 객체 하나.
type target struct{ Kind, ID, Name string }

// writeMentions는 문서마다 언급을 다시 찾아 링크를 맞춤. 돌려주는 값은 링크의 수.
// 문서가 그대로여도 서비스나 저장소가 새로 생길 수 있어 실행할 때마다 모두 다시 찾음.
func writeMentions(ctx context.Context, tx pgx.Tx, store *core.Store, repo Repo, docs []Doc, gone []string, body func(path string) ([]byte, error), observed time.Time) (int, error) {
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE ontology_sync_"+extractor); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, "SELECT kind, id, name FROM mention_targets()")
	if err != nil {
		return 0, err
	}
	targets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return 0, err
	}
	total := 0
	for i, d := range docs {
		text, err := body(strings.TrimPrefix(d.ID, repo.prefix()))
		if err != nil {
			if e, ok := errors.AsType[*fs.PathError](err); ok { // 경로에 문서의 제목이 들어 있어 뺌
				err = e.Err
			}
			return 0, fmt.Errorf("objects[%d]의 본문을 읽지 못함: %w", i, err)
		}
		if sum := sha256.Sum256(text); hex.EncodeToString(sum[:]) != d.SourceHash {
			return 0, fmt.Errorf("objects[%d]: %w", i, ErrOtherBody)
		}
		found := mentions(string(text), targets)
		if _, err := store.WriteLinks(ctx, extractor, d.ID, version, observed, core.LinkSet{Link: "doc_mentions", Ends: found}); err != nil {
			return 0, err
		}
		total += len(found)
	}
	for _, id := range gone {
		if _, err := store.WriteLinks(ctx, extractor, id, version, observed, core.LinkSet{Link: "doc_mentions"}); err != nil {
			return 0, err
		}
	}
	return total, nil
}

// mentions는 본문이 이름을 적은 객체와 그 줄 번호. 본문의 글은 남기지 않음.
func mentions(text string, targets []target) []core.LinkEnd {
	spans := make([][]string, len(targets))
	n := 0
	for line := range strings.Lines(text) {
		n++
		lower := strings.ToLower(line)
		for i, t := range targets {
			if len(spans[i]) < maxSpans && t.in(line, lower) {
				spans[i] = append(spans[i], fmt.Sprintf("L%d", n))
			}
		}
	}
	var ends []core.LinkEnd
	for i, t := range targets {
		if spans[i] != nil {
			ends = append(ends, core.LinkEnd{ID: t.ID, Props: map[string]any{"evidence_span": spans[i]}})
		}
	}
	return ends
}

// in은 한 줄이 t를 언급하는지 봄. 규칙은 docs/design/collector-doc.md 「언급」에 있음.
func (t target) in(line, lower string) bool {
	switch {
	case t.Kind == "Repo": // GitHub은 저장소 이름의 대소문자를 가리지 않음
		return named(lower, strings.ToLower(t.Name), true)
	case t.Kind == "Service" && !strings.ContainsAny(t.Name, "-_"): // web, api처럼 흔한 낱말일 수 있음
		return strings.Contains(line, "`"+t.Name+"`")
	}
	return named(line, t.Name, false)
}

// named는 name이 더 긴 이름의 일부가 아닌 채로 line에 있는지 봄. repo면 GitHub 주소의 앞부분과 저장소 안의 경로가 이어질 수 있음.
func named(line, name string, repo bool) bool {
	for at := 0; ; {
		i := strings.Index(line[at:], name)
		if i < 0 {
			return false
		}
		before, after := line[:at+i], line[at+i+len(name):]
		opens := before == "" || !partOfName(before[len(before)-1]) || repo && (strings.HasSuffix(before, "github.com/") || strings.HasSuffix(before, "github.com:"))
		if opens && closes(after, repo) {
			return true
		}
		at += i + 1
	}
}

func closes(after string, repo bool) bool {
	if repo {
		after = strings.TrimPrefix(after, ".git")
	}
	switch {
	case after == "":
		return true
	case after[0] == '.': // 문장의 끝인지, 이름이 이어지는지
		return len(after) == 1 || !partOfName(after[1])
	case after[0] == '/':
		return repo
	}
	return !partOfName(after[0])
}

func partOfName(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("_-./{}", c) >= 0
}
