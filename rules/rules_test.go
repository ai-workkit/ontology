package rules

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"testing"

	"ontology/defs"
)

type link struct {
	Link string `json:"link"`
	From string `json:"from"`
	To   string `json:"to"`
}

type links []link

func (ls links) LinkTargets(_ context.Context, name, from string) ([]string, error) {
	var to []string
	for _, l := range ls {
		if l.Link == name && l.From == from {
			to = append(to, l.To)
		}
	}
	return to, nil
}

func (links) Objects(context.Context, string, map[string]any, ...string) ([]Object, error) {
	return nil, nil
}

type object struct {
	Type       string         `json:"type"`
	ID         string         `json:"id"`
	Properties map[string]any `json:"properties"`
}

// world는 객체까지 있는 저장소.
type world struct {
	links
	objects []object
}

func (w world) Objects(_ context.Context, typ string, where map[string]any, props ...string) ([]Object, error) {
	var found []Object
	for _, o := range w.objects {
		value := func(name string) any {
			if name == "id" {
				return o.ID
			}
			return o.Properties[name]
		}
		if o.Type != typ || slices.ContainsFunc(slices.Collect(maps.Keys(where)), func(name string) bool { return value(name) != where[name] }) {
			continue
		}
		read := Object{ID: o.ID, Properties: map[string]any{}}
		for _, name := range props {
			read.Properties[name] = value(name)
		}
		found = append(found, read)
	}
	return found, nil
}

type brokenStore struct{ err error }

func (b brokenStore) LinkTargets(context.Context, string, string) ([]string, error) {
	return nil, b.err
}

func (b brokenStore) Objects(context.Context, string, map[string]any, ...string) ([]Object, error) {
	return nil, b.err
}

type vector struct {
	Name    string         `json:"name"`
	Rule    string         `json:"rule"`
	Args    map[string]any `json:"args"`
	Params  map[string]any `json:"params"`
	Objects []object       `json:"objects"`
	Links   links          `json:"links"`
	Pass    *bool          `json:"pass"`
}

func readVectors(t *testing.T) []vector {
	t.Helper()
	f, err := os.Open("../testdata/rules/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var vectors []vector
	if err := dec.Decode(&vectors); err != nil {
		t.Fatal(err)
	}
	return vectors
}

func TestVectors(t *testing.T) {
	for _, v := range readVectors(t) {
		t.Run(v.Rule+"/"+v.Name, func(t *testing.T) {
			if v.Pass == nil {
				t.Fatal("pass가 없음")
			}
			check := defs.Check{ID: "id_of_check", Rule: defs.Rule{Name: v.Rule, Args: v.Args}}
			err := Run(t.Context(), world{v.Links, v.Objects}, check, v.Params)
			if *v.Pass {
				if err != nil {
					t.Errorf("오류 %v, 원함 통과", err)
				}
				return
			}
			wantRefusal(t, err, "validation:id_of_check")
		})
	}
}

// 구현한 규칙마다 통과와 거부 사례가 하나 이상 있어야 두 언어의 판정을 비교할 수 있음.
func TestVectorsCoverRules(t *testing.T) {
	vectors := readVectors(t)
	for name := range funcs {
		if !slices.Contains(defs.RuleNames(), name) {
			t.Errorf("%s: 등록되지 않은 규칙임", name)
		}
		for _, pass := range []bool{true, false} {
			if !slices.ContainsFunc(vectors, func(v vector) bool { return v.Rule == name && v.Pass != nil && *v.Pass == pass }) {
				t.Errorf("%s: pass=%t 사례가 없음", name, pass)
			}
		}
	}
}

func wantRefusal(t *testing.T, err error, code string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || r.Code != code {
		t.Errorf("오류 %v, 원함 거부 %s", err, code)
	}
}

func newValidator(t *testing.T, schema string) *defs.Validator {
	t.Helper()
	data, err := os.ReadFile("../schema/" + schema)
	if err != nil {
		t.Fatal(err)
	}
	v, err := defs.NewValidator(data)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func checksOf(t *testing.T, action string) []defs.Check {
	t.Helper()
	root := os.DirFS("..")
	set, err := newValidator(t, "ontology.v1.json").LoadSet(root)
	if err != nil {
		t.Fatal(err)
	}
	actions, err := newValidator(t, "action_type.v1.json").LoadActions(root, set)
	if err != nil {
		t.Fatal(err)
	}
	return actions[action].Validation
}

// runStage는 checks에서 stage에 도는 것을 차례로 실행함.
func runStage(t *testing.T, stage string, store Store, checks []defs.Check, params map[string]any) error {
	t.Helper()
	for _, c := range checks {
		if slices.Contains(c.Stages, stage) {
			if err := Run(t.Context(), store, c, params); err != nil {
				return err
			}
		}
	}
	return nil
}

// 승인 팀은 alert로 정하므로 소속이 다른 음소거가 통과하면 다른 팀의 음소거가 해제됨.
func TestUnmuteAlertRefusesForeignMute(t *testing.T) {
	const mute, alert = "mute:1", "alert:a"
	params := map[string]any{"mute": mute, "alert": alert}
	checks := checksOf(t, "unmute_alert")
	run := func(stage string, store Store) error { return runStage(t, stage, store, checks, params) }
	for _, stage := range []string{"propose", "sign"} {
		t.Run(stage, func(t *testing.T) {
			if err := run(stage, links{{"mute_of", mute, alert}}); err != nil {
				t.Errorf("대상 알림의 음소거: 오류 %v, 원함 통과", err)
			}
			t.Run("링크 없음", func(t *testing.T) {
				wantRefusal(t, run(stage, links{}), "validation:mute_of_alert")
			})
			t.Run("다른 알림", func(t *testing.T) {
				wantRefusal(t, run(stage, links{{"mute_of", mute, "alert:b"}}), "validation:mute_of_alert")
			})
		})
	}
}

// 승인 팀은 pr로 정하므로 다른 PR의 리뷰가 통과하면 승인 권한이 없는 저장소의 리뷰가 철회됨.
func TestDismissReviewRefusesForeignReview(t *testing.T) {
	const pr, other = "pr:a#1", "pr:b#2"
	params := map[string]any{"pr": pr, "review_id": "4400"}
	checks := checksOf(t, "dismiss_review_comment")
	posted := func(target string) Store {
		return world{
			links{{"execution_of", "execution:1", "proposal:1"}, {"proposal_targets", "proposal:1", target}},
			[]object{
				{"Execution", "execution:1", map[string]any{"external_ref": "4400"}},
				{"Proposal", "proposal:1", map[string]any{"action_type": "post_review_comment"}},
			},
		}
	}
	for _, stage := range []string{"propose", "sign"} {
		t.Run(stage, func(t *testing.T) {
			if err := runStage(t, stage, posted(pr), checks, params); err != nil {
				t.Errorf("대상 PR의 리뷰: 오류 %v, 원함 통과", err)
			}
			t.Run("다른 PR", func(t *testing.T) {
				wantRefusal(t, runStage(t, stage, posted(other), checks, params), "validation:review_of_pr")
			})
			t.Run("실행 기록 없음", func(t *testing.T) {
				wantRefusal(t, runStage(t, stage, links{}, checks, params), "validation:review_of_pr")
			})
		})
	}
}

// 판정하지 못한 경우는 통과도 거부도 아닌 오류임.
func TestRunUndecided(t *testing.T) {
	down := errors.New("저장소 연결 실패")
	stored := links{{"mute_of", "mute:1", "alert:a"}}
	args := map[string]any{"mute": "mute", "alert": "alert"}
	params := map[string]any{"mute": "mute:1", "alert": "alert:a"}
	for name, tc := range map[string]struct {
		store  Store
		rule   string
		params map[string]any
		cause  error
	}{
		"저장소 오류":        {brokenStore{down}, "mute_of_alert", params, down},
		"구현 없는 규칙":      {stored, "no_such_rule", params, nil},
		"mute 값 없음":     {links{{"mute_of", "", "alert:a"}}, "mute_of_alert", map[string]any{"alert": "alert:a"}, nil},
		"alert 값 없음":    {links{{"mute_of", "mute:1", ""}}, "mute_of_alert", map[string]any{"mute": "mute:1"}, nil},
		"mute가 문자열이 아님": {links{{"mute_of", "", "alert:a"}}, "mute_of_alert", map[string]any{"mute": 1, "alert": "alert:a"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			err := Run(t.Context(), tc.store, defs.Check{ID: "mute_of_alert", Rule: defs.Rule{Name: tc.rule, Args: args}}, tc.params)
			var r *Refusal
			if err == nil || errors.As(err, &r) {
				t.Fatalf("오류 %v, 원함 판정하지 못한 오류", err)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("오류 %v에 원인 %v가 없음", err, tc.cause)
			}
		})
	}
}
