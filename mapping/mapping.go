// Package mapping은 바깥 시스템의 레코드를 온톨로지 객체의 속성에 맞추는 규칙 파일을 읽고 적용함.
// 규칙은 docs/design/mapping.md에 있음.
package mapping

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"ontology/defs"
)

const apiVersion = "mapping.v1"

var (
	// ErrFormat은 형식이나 유형의 정의와 맞지 않는 매핑 파일.
	ErrFormat = errors.New("mapping.v1 형식이 아님")
	// ErrUnconfirmed는 사람이 확정하지 않았거나 확정한 뒤에 바뀐 매핑. 수집에 쓰지 않음.
	ErrUnconfirmed = errors.New("확정되지 않은 매핑")
	// ErrConfirmed는 confirmed가 이미 있는 파일을 다시 확정하려 한 것.
	ErrConfirmed = errors.New("confirmed가 이미 있음. 내용을 다시 확인하고 그 항목을 지운 뒤 확정함")
)

// Mapping은 매핑 파일 하나.
type Mapping struct {
	APIVersion string           `yaml:"api_version" json:"api_version"`
	Object     string           `yaml:"object" json:"object"`     // 정의의 유형 이름. 예: Service
	System     string           `yaml:"system" json:"system"`     // source_system. 예: backstage
	Markings   []string         `yaml:"markings" json:"markings"` // 모든 객체의 표지. 없으면 []로 적음
	Fields     map[string]Field `yaml:"fields" json:"fields"`     // 키는 id와 속성 이름
	Confirmed  *Confirmation    `yaml:"confirmed" json:"-"`
}

// Field는 속성 하나의 값을 얻는 방법. From, None, Undecided 가운데 하나만 적음.
type Field struct {
	From      jsontext.Pointer `yaml:"from" json:"from"`           // 레코드 안의 자리(JSON Pointer)
	Values    map[string]any   `yaml:"values" json:"values"`       // 레코드의 값을 온톨로지의 값으로 바꾸는 표. 없으면 그대로 씀
	None      bool             `yaml:"none" json:"none"`           // 레코드에 없는 속성
	Undecided bool             `yaml:"undecided" json:"undecided"` // 아직 정하지 못한 속성
}

// Confirmation은 확정한 사람과 그때의 내용. 내용이 바뀌면 SHA256이 달라져 다시 확정해야 함.
type Confirmation struct {
	By     string `yaml:"by"`
	SHA256 string `yaml:"sha256"`
}

// Decode는 매핑 파일을 읽고 set의 정의와 맞는지 봄. 확정했는지는 보지 않음.
func Decode(data []byte, set defs.Set) (Mapping, error) {
	var m Mapping
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err := d.Decode(&m); err != nil {
		return Mapping{}, fmt.Errorf("%w: %w", ErrFormat, err)
	}
	if err := d.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return Mapping{}, fmt.Errorf("%w: 파일 하나에는 YAML 문서 하나만 둠", ErrFormat)
	}
	if err := m.check(set); err != nil {
		return Mapping{}, fmt.Errorf("%w: %w", ErrFormat, err)
	}
	return m, nil
}

func (m Mapping) check(set defs.Set) error {
	if m.APIVersion != apiVersion {
		return fmt.Errorf("api_version이 %s가 아님", apiVersion)
	}
	object, ok := set.Objects[m.Object]
	if !ok || object.Deprecated {
		return fmt.Errorf("쓸 수 있는 유형이 아님: %q", m.Object)
	}
	if !strings.HasPrefix(string(object.Common.Writer), "source:") {
		return fmt.Errorf("%s는 수집기가 쓰는 유형이 아님", m.Object)
	}
	if m.System == "" {
		return errors.New("system이 없음")
	}
	if m.Markings == nil {
		return errors.New("markings가 없음. 표지가 없으면 []로 적음")
	}
	targets := Targets(object)
	for _, name := range slices.Sorted(maps.Keys(m.Fields)) {
		if !slices.Contains(targets, name) {
			return fmt.Errorf("fields.%s: %s의 수집기가 쓰는 속성이 아님", name, m.Object)
		}
	}
	for _, name := range targets {
		field, ok := m.Fields[name]
		if !ok {
			return fmt.Errorf("fields.%s가 없음. 정하지 못했으면 undecided: true로 적음", name)
		}
		if err := field.check(object.Properties[name]); err != nil {
			return fmt.Errorf("fields.%s: %w", name, err)
		}
	}
	if m.Fields["id"].None {
		return errors.New("fields.id: none으로 둘 수 없음")
	}
	return nil
}

func (f Field) check(p defs.Property) error {
	chosen := 0
	for _, is := range []bool{f.From != "", f.None, f.Undecided} {
		if is {
			chosen++
		}
	}
	if chosen != 1 {
		return errors.New("from, none, undecided 가운데 하나만 적음")
	}
	if !f.From.IsValid() {
		return errors.New("from이 JSON Pointer가 아님")
	}
	if f.Values != nil && f.From == "" {
		return errors.New("values는 from과 함께 적음")
	}
	for _, key := range slices.Sorted(maps.Keys(f.Values)) {
		if _, err := convert(p, f.Values[key]); err != nil {
			return fmt.Errorf("values의 %q: %w", key, err)
		}
	}
	return nil
}

// Targets는 매핑에 모두 적어야 하는 이름. id와, 공통 속성과 같은 수집기가 쓰는 속성임.
func Targets(o defs.Object) []string {
	names := []string{"id"}
	for _, name := range slices.Sorted(maps.Keys(o.Properties)) {
		p := o.Properties[name]
		if p.Writer == o.Common.Writer && !p.Deprecated && !slices.Contains(common, name) {
			names = append(names, name)
		}
	}
	return names
}

// common은 정의가 모든 유형에 더하는 속성.
var common = []string{"id", "source_system", "source_version", "observed_at", "deleted_at", "markings"}

// Ready는 사람이 확정한 그대로인지 봄. 아니면 ErrUnconfirmed.
func (m Mapping) Ready() error {
	switch {
	case m.Confirmed == nil || m.Confirmed.By == "":
		return fmt.Errorf("%w: confirmed가 없음", ErrUnconfirmed)
	case m.Confirmed.SHA256 != m.digest():
		return fmt.Errorf("%w: 확정한 뒤에 내용이 바뀜", ErrUnconfirmed)
	}
	return m.decided()
}

func (m Mapping) decided() error {
	var open []string
	for _, name := range slices.Sorted(maps.Keys(m.Fields)) {
		if m.Fields[name].Undecided {
			open = append(open, name)
		}
	}
	if len(open) > 0 {
		return fmt.Errorf("%w: 미정인 속성 %s", ErrUnconfirmed, strings.Join(open, ", "))
	}
	return nil
}

// Confirm은 매핑 파일의 끝에 붙일 confirmed 항목. 미정인 속성이 남아 있거나 이미 확정한 파일이면 오류.
func (m Mapping) Confirm(by string) (string, error) {
	if strings.TrimSpace(by) == "" {
		return "", errors.New("확정한 사람의 이름이 비어 있음")
	}
	if m.Confirmed != nil {
		return "", ErrConfirmed
	}
	if err := m.decided(); err != nil {
		return "", err
	}
	entry, err := yaml.Marshal(map[string]Confirmation{"confirmed": {By: by, SHA256: m.digest()}})
	return string(entry), err
}

// digest는 confirmed를 뺀 내용의 해시. 주석과 순서는 들지 않음.
func (m Mapping) digest() string {
	body, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		panic(err) // check가 values를 JSON으로 바꿔 봤으므로 나지 않음
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
