package mapping

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
)

// Verdict는 속성 하나를 정답과 대조한 결과.
type Verdict string

const (
	Right     Verdict = "맞음"
	Wrong     Verdict = "틀림"
	Undecided Verdict = "미정"
)

// Score는 정답과 속성마다 대조한 결과. 키는 id와 속성 이름.
type Score map[string]Verdict

// Compare는 draft를 사람이 만든 정답과 속성마다 대조함. from과 values가 모두 같아야 맞음임.
func Compare(draft, answer Mapping) (Score, error) {
	if draft.Object != answer.Object {
		return nil, fmt.Errorf("유형이 다름: %s, %s", draft.Object, answer.Object)
	}
	if err := answer.decided(); err != nil {
		return nil, errors.New("정답에 미정인 속성이 있음")
	}
	score := Score{}
	for name, want := range answer.Fields {
		switch got := draft.Fields[name]; {
		case got.Undecided:
			score[name] = Undecided
		case reflect.DeepEqual(got, want):
			score[name] = Right
		default:
			score[name] = Wrong
		}
	}
	return score, nil
}

func (s Score) count(v Verdict) (n int) {
	for _, got := range s {
		if got == v {
			n++
		}
	}
	return n
}

// Lines는 속성마다 한 줄과 마지막의 정확도. 미정은 맞은 것으로 세지 않고 정한 속성의 정확도에서는 뺌.
func (s Score) Lines() []string {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(s)) {
		lines = append(lines, string(s[name])+" "+name)
	}
	right, wrong, open := s.count(Right), s.count(Wrong), s.count(Undecided)
	return append(lines,
		"정확도 "+ratio(right, len(s)),
		"정한 속성의 정확도 "+ratio(right, right+wrong),
		fmt.Sprintf("미정 %d개", open))
}

func ratio(n, of int) string {
	if of == 0 {
		return "0/0"
	}
	return fmt.Sprintf("%d/%d (%.1f%%)", n, of, 100*float64(n)/float64(of))
}
