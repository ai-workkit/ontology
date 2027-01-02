package api

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"ontology/authz"
	"ontology/defs"
	"ontology/proposals"
)

// 승인 게이트의 클라이언트가 256KiB를 넘는 응답을 버리므로 근거의 값을 그 안에 들게 줄임.
const (
	maxEvidenceValue  = 1 << 10   // 속성 하나의 값
	maxEvidenceValues = 128 << 10 // 값을 모두 합한 것
)

// 근거의 상태. 없는 객체와 볼 수 없는 객체는 구분하지 않음.
const (
	evidenceSame        = "same"
	evidenceChanged     = "changed"
	evidenceDeleted     = "deleted"
	evidenceUnavailable = "unavailable"
)

// evidence는 제안의 근거 하나. 규칙은 docs/design/proposals.md 「승인자가 보는 근거」.
type evidence struct {
	State      string     `json:"state"`
	Type       string     `json:"type,omitzero"`
	ID         string     `json:"id,omitzero"`
	ObservedAt *time.Time `json:"observed_at,omitzero"`
	Stale      *bool      `json:"stale"`
	Changed    []string   `json:"changed"` // 제안한 뒤 값이 달라진 속성
	Omitted    []string   `json:"omitted"` // 가림 속성과, 커서 값을 뺀 속성
	Now        values     `json:"now,omitzero"`
	Then       values     `json:"then,omitzero"`
}

// values는 속성의 값. 볼 수 없거나 지워졌으면 nil.
type values map[string]jsontext.Value

// viewedBy는 viewer에게 보이는 만큼의 근거와 지난 제안. 근거는 제안에 적은 순서이고 지금 값과 제안한 때의 값을 담음.
func viewedBy(ctx context.Context, subjects Subjects, set defs.Set, viewer string, p proposals.Proposal) ([]evidence, []past, error) {
	found, before := map[string]evidence{}, []past{}
	err := subjects.As(ctx, viewer, func(tx pgx.Tx, s authz.Subject) error {
		if err := limitStatements(ctx, tx); err != nil {
			return err
		}
		ids := map[string][]string{}
		for _, ref := range p.EvidenceRefs {
			ids[set.TypeOf(ref)] = append(ids[set.TypeOf(ref)], ref)
		}
		delete(ids, "") // 제안한 뒤 정의에서 없어진 유형
		for _, name := range slices.Sorted(maps.Keys(ids)) {
			if err := readEvidence(ctx, tx, s, set.Objects[name], ids[name], p.HistoryFrom, found); err != nil {
				return err
			}
		}
		var err error
		before, err = readPast(ctx, tx, s, p)
		return err
	})
	if err != nil && !errors.Is(err, authz.ErrUnknownSubject) {
		return nil, nil, err
	}
	out, left := []evidence{}, maxEvidenceValues
	for _, ref := range p.EvidenceRefs {
		e, ok := found[ref]
		if !ok {
			e = evidence{State: evidenceUnavailable, Changed: []string{}, Omitted: []string{}}
		}
		left = e.compare(left)
		out = append(out, e)
	}
	return out, before, nil
}

// evidenceSQL은 유형 하나의 근거를 읽는 문장. 매개변수는 표지, ID들, 제안한 시각.
// 이력의 시각은 쓴 쪽의 시간대로 적힌 글자라 표의 형식으로 되살린 뒤에 지금 값과 견줌.
func evidenceSQL(o defs.Object, s authz.Subject) string {
	shown, _ := evidenceProperties(o)
	row := func(alias string) string {
		columns := make([]string, len(shown))
		for i, name := range shown {
			columns[i] = alias + "." + ident(name)
		}
		return "to_jsonb((SELECT r FROM (SELECT " + strings.Join(columns, ", ") + ") r))"
	}
	return fmt.Sprintf(`SELECT o.id, o.observed_at, o.deleted_at IS NOT NULL, %[1]s, %[2]s,
		CASE WHEN o.valid_from <= $3 THEN %[2]s ELSE (SELECT %[3]s FROM object_history('obj_%[4]s', o.id, $3) h, jsonb_populate_record(NULL::%[5]s, h.state) t
			WHERE h.valid_from <= $3) END
		FROM %[5]s o WHERE o.id = ANY ($2) AND %[6]s`, stale(o), row("o"), row("t"), defs.TableName(o.Name), table(o), s.Filter("o", 1))
}

// evidenceProperties는 값을 주는 속성과 가림 속성. 공통 속성은 뺌.
func evidenceProperties(o defs.Object) (shown, masked []string) {
	for _, name := range slices.Sorted(maps.Keys(o.Properties)) {
		p := o.Properties[name]
		if _, common := commonProperties[name]; common || p.Deprecated {
			continue
		}
		if len(p.Markings) > 0 {
			masked = append(masked, name)
		} else {
			shown = append(shown, name)
		}
	}
	return shown, masked
}

func readEvidence(ctx context.Context, tx pgx.Tx, s authz.Subject, o defs.Object, ids []string, at time.Time, found map[string]evidence) error {
	rows, err := tx.Query(ctx, evidenceSQL(o, s), s.Markings(), ids, at)
	if err != nil {
		return err
	}
	defer rows.Close()
	_, masked := evidenceProperties(o)
	for rows.Next() {
		e := evidence{Type: o.Name, State: evidenceSame, Changed: []string{}, Omitted: append([]string{}, masked...)}
		var observed time.Time
		var deleted bool
		if err := rows.Scan(&e.ID, &observed, &deleted, &e.Stale, &e.Now, &e.Then); err != nil {
			return err
		}
		observed = observed.UTC()
		e.ObservedAt = &observed
		if deleted {
			e.State, e.Stale, e.Now = evidenceDeleted, nil, nil
		}
		found[e.ID] = e
	}
	return rows.Err()
}

// compare는 달라진 속성을 찾고, 합해서 left를 넘는 값을 뺌. 남은 left를 돌려줌.
func (e *evidence) compare(left int) int {
	all := maps.Clone(e.Now)
	if all == nil {
		all = maps.Clone(e.Then)
	}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		now, then := e.Now[name], e.Then[name]
		if e.Now != nil && !bytes.Equal(now, then) {
			e.State, e.Changed = evidenceChanged, append(e.Changed, name)
		}
		size := len(name) + len(now) + len(then)
		if max(len(now), len(then)) > maxEvidenceValue || size > left {
			delete(e.Now, name)
			delete(e.Then, name)
			e.Omitted = append(e.Omitted, name)
			continue
		}
		left -= size
	}
	slices.Sort(e.Omitted)
	return left
}
