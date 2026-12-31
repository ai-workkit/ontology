package mapping

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"ontology/defs"
)

// ErrRecords는 매핑으로 옮길 수 없는 레코드. 일부만 쓰지 않고 전부 거부함.
var ErrRecords = errors.New("매핑과 맞지 않는 레코드")

// Row는 레코드 하나에서 얻은 객체.
type Row struct {
	ID         string
	Properties map[string]any // 매핑의 모든 속성. 레코드에 없거나 null이면 nil
}

// Apply는 레코드를 객체로 옮김. 확정하지 않은 매핑이면 ErrUnconfirmed.
// 오류에는 레코드의 자리와 속성 이름만 있음. 레코드의 값은 적지 않음.
func (m Mapping) Apply(set defs.Set, records []jsontext.Value) ([]Row, error) {
	if err := m.Ready(); err != nil {
		return nil, err
	}
	object := set.Objects[m.Object]
	found, seen := map[string]bool{}, map[string]int{}
	rows := make([]Row, len(records))
	for i, record := range records {
		row := Row{Properties: map[string]any{}}
		for _, name := range slices.Sorted(maps.Keys(m.Fields)) {
			value, there, err := m.Fields[name].read(object.Properties[name], record)
			if err != nil {
				return nil, fmt.Errorf("%w: %d번째 레코드의 %s: %w", ErrRecords, i+1, name, err)
			}
			found[name] = found[name] || there
			if name != "id" {
				row.Properties[name] = value
				continue
			}
			id, _ := value.(string)
			if id == "" {
				return nil, fmt.Errorf("%w: %d번째 레코드의 id가 비어 있음", ErrRecords, i+1)
			}
			row.ID = object.IDPrefix + ":" + id
		}
		if first := seen[row.ID]; first > 0 {
			return nil, fmt.Errorf("%w: %d번째와 %d번째 레코드의 id가 같음", ErrRecords, first, i+1)
		}
		seen[row.ID], rows[i] = i+1, row
	}
	for _, name := range slices.Sorted(maps.Keys(m.Fields)) {
		// 원천의 필드 이름이 바뀌면 모든 객체의 속성이 조용히 비므로 거부함
		if m.Fields[name].From != "" && !found[name] && len(records) > 0 {
			return nil, fmt.Errorf("%w: %s의 from이 어느 레코드에도 없음", ErrRecords, name)
		}
	}
	return rows, nil
}

// read는 레코드에서 속성의 값을 얻음. there는 레코드에 그 자리가 있는지. 값이 null이어도 참임.
func (f Field) read(p defs.Property, record jsontext.Value) (value any, there bool, err error) {
	if f.None {
		return nil, false, nil
	}
	at := record
	for name := range f.From.Tokens() {
		if at.Kind() != '{' {
			return nil, false, nil
		}
		var members map[string]jsontext.Value
		if err := jsonv2.Unmarshal(at, &members); err != nil {
			return nil, false, errors.New("JSON을 읽지 못함")
		}
		if at, there = members[name]; !there {
			return nil, false, nil
		}
	}
	if at.Kind() == 'n' {
		return nil, true, nil
	}
	if f.Values == nil {
		value, err = parse(p, at)
		return value, true, err
	}
	key := string(at)
	if at.Kind() == '"' {
		if err := jsonv2.Unmarshal(at, &key); err != nil {
			return nil, true, errors.New("JSON을 읽지 못함")
		}
	}
	mapped, ok := f.Values[key]
	if !ok {
		return nil, true, errors.New("values에 없는 값")
	}
	value, err = convert(p, mapped)
	return value, true, err
}

// convert는 매핑 파일에 적은 값을 속성의 형식으로 바꿈.
func convert(p defs.Property, v any) (any, error) {
	body, err := jsonv2.Marshal(v)
	if err != nil {
		return nil, errors.New("JSON에 없는 값")
	}
	return parse(p, body)
}

// parse는 JSON 값을 속성의 형식으로 읽음. "1"을 1로 읽는 것처럼 형식을 넘나들지 않음.
func parse(p defs.Property, v jsontext.Value) (any, error) {
	if p.List {
		var items []jsontext.Value
		if v.Kind() != '[' || jsonv2.Unmarshal(v, &items) != nil {
			return nil, errors.New("목록이 아님")
		}
		p.List = false
		switch p.Type {
		case "int":
			return list[int64](p, items)
		case "float":
			return list[float64](p, items)
		case "bool":
			return list[bool](p, items)
		case "timestamp", "date":
			return list[time.Time](p, items)
		case "json":
			return list[json.RawMessage](p, items)
		}
		return list[string](p, items)
	}
	switch p.Type {
	case "int":
		return scalar[int64](p, v)
	case "float":
		return scalar[float64](p, v)
	case "bool":
		return scalar[bool](p, v)
	case "timestamp":
		return scalar[time.Time](p, v)
	case "date":
		text, err := scalar[string](p, v)
		if err != nil {
			return nil, err
		}
		day, err := time.Parse(time.DateOnly, text.(string))
		if err != nil {
			return nil, errors.New("date가 아님")
		}
		return day, nil
	case "json":
		return json.RawMessage(v), nil
	}
	text, err := scalar[string](p, v)
	if err == nil && p.Type == "enum" && !slices.Contains(p.Values, text.(string)) {
		return nil, fmt.Errorf("%s에 없는 값", strings.Join(p.Values, ", "))
	}
	return text, err
}

func scalar[T any](p defs.Property, v jsontext.Value) (any, error) {
	var out T
	if v.Kind() == 'n' || jsonv2.Unmarshal(v, &out) != nil {
		return nil, fmt.Errorf("%s 형식이 아님", p.Type)
	}
	return out, nil
}

func list[T any](p defs.Property, items []jsontext.Value) (any, error) {
	out := make([]T, len(items))
	for i, item := range items {
		value, err := parse(p, item)
		if err != nil {
			return nil, err
		}
		out[i] = value.(T)
	}
	return out, nil
}
