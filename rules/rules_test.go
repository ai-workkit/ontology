package rules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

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

func (ls links) LinkSources(_ context.Context, name, to string) ([]string, error) {
	var from []string
	for _, l := range ls {
		if l.Link == name && l.To == to {
			from = append(from, l.From)
		}
	}
	return from, nil
}

func (links) TypeOf(string) string { return "" }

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
	set     defs.Set
	objects []object
}

func (w world) TypeOf(id string) string { return w.set.TypeOf(id) }

func (w world) Objects(_ context.Context, typ string, where map[string]any, props ...string) ([]Object, error) {
	if _, ok := w.set.Objects[typ]; !ok {
		return nil, fmt.Errorf("정의에 없는 유형임: %q", typ)
	}
	var found []Object
	for _, o := range w.objects {
		if o.Type != typ {
			continue
		}
		read := Object{ID: o.ID, Properties: map[string]any{}}
		value := func(name string) (any, error) { return w.value(o, name) }
		matches := true
		for name, wanted := range where {
			v, err := value(name)
			if err != nil {
				return nil, err
			}
			matches = matches && match(v, wanted)
		}
		for _, name := range props {
			v, err := value(name)
			if err != nil {
				return nil, err
			}
			read.Properties[name] = v
		}
		if matches {
			found = append(found, read)
		}
	}
	return found, nil
}

// value는 정의의 형식에 맞춘 값. 정의에 없는 속성은 오류임.
func (w world) value(o object, name string) (any, error) {
	p, ok := w.set.Objects[o.Type].Properties[name]
	if !ok {
		return nil, fmt.Errorf("%s에 없는 속성임: %s", o.Type, name)
	}
	v := o.Properties[name]
	switch {
	case name == "id":
		return o.ID, nil
	case v == nil:
		return nil, nil
	case p.Type == "timestamp":
		return time.Parse(time.RFC3339, v.(string))
	case p.Type == "int":
		return int64(v.(float64)), nil
	}
	return v, nil
}

func match(v, wanted any) bool {
	switch wanted := wanted.(type) {
	case After:
		at, ok := v.(time.Time)
		return ok && at.After(time.Time(wanted))
	case map[string]any:
		whole, ok := v.(map[string]any)
		for key, part := range wanted {
			ok = ok && whole[key] == part
		}
		return ok
	}
	return v == wanted
}

type brokenStore struct{ err error }

func (b brokenStore) LinkTargets(context.Context, string, string) ([]string, error) {
	return nil, b.err
}

func (b brokenStore) Objects(context.Context, string, map[string]any, ...string) ([]Object, error) {
	return nil, b.err
}

func (b brokenStore) LinkSources(context.Context, string, string) ([]string, error) {
	return nil, b.err
}

func (brokenStore) TypeOf(string) string { return "" }

type vector struct {
	Name        string            `json:"name"`
	Rule        string            `json:"rule"`
	Args        map[string]any    `json:"args"`
	Params      map[string]any    `json:"params"`
	Run         string            `json:"run"`
	Proposal    string            `json:"proposal"`
	Now         time.Time         `json:"now"`
	Config      vectorConfig      `json:"config"`
	Attachments map[string]string `json:"attachments"`
	Objects     []object          `json:"objects"`
	Links       links             `json:"links"`
	Pass        *bool             `json:"pass"`
}

type vectorConfig struct {
	Lists   map[string][]string `json:"lists"`
	Windows map[string][]struct {
		Start time.Time `json:"start"`
		End   time.Time `json:"end"`
	} `json:"windows"`
}

func (v vector) run(ctx context.Context, store Store) error {
	args := map[string]any{}
	for name, value := range v.Args {
		if n, ok := value.(float64); ok { // 정의를 읽으면 int임
			value = int(n)
		}
		args[name] = value
	}
	in := Input{Params: map[string]any{}, Attachments: map[string][]byte{}, Run: v.Run, Proposal: v.Proposal, Now: v.Now}
	for name, value := range v.Params {
		if list, ok := value.([]any); ok {
			words := make([]string, len(list))
			for i, word := range list {
				words[i] = word.(string)
			}
			value = words
		}
		in.Params[name] = value
	}
	for name, data := range v.Attachments {
		in.Attachments[name] = []byte(data)
	}
	config := Config{Lists: v.Config.Lists, Windows: map[string][]Window{}}
	for name, windows := range v.Config.Windows {
		config.Windows[name] = []Window{}
		for _, w := range windows {
			config.Windows[name] = append(config.Windows[name], Window{w.Start, w.End})
		}
	}
	return Run(ctx, store, config, defs.Check{ID: "id_of_check", Rule: defs.Rule{Name: v.Rule, Args: args}}, in)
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
	set := definitions(t)
	for _, v := range readVectors(t) {
		t.Run(v.Rule+"/"+v.Name, func(t *testing.T) {
			if v.Pass == nil {
				t.Fatal("pass가 없음")
			}
			err := v.run(t.Context(), world{v.Links, set, v.Objects})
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

// alwaysRefused는 통과할 수 없는 규칙. 견줄 속성이 정해지면 여기서 뺌.
var alwaysRefused = []string{"check_run_passed"}

func TestEveryRuleImplemented(t *testing.T) {
	if names := slices.Sorted(maps.Keys(funcs)); !slices.Equal(names, defs.RuleNames()) {
		t.Errorf("구현한 규칙 %q, 등록된 규칙 %q", names, defs.RuleNames())
	}
}

// recorder는 규칙이 읽은 정의를 모음. 공통 속성은 규칙마다의 표에 적지 않으므로 뺌.
type recorder struct {
	world
	reads map[string]bool
}

func (r recorder) saw(ids ...string) {
	for _, id := range ids {
		r.reads[r.TypeOf(id)] = true
	}
}

func (r recorder) Objects(ctx context.Context, typ string, where map[string]any, props ...string) ([]Object, error) {
	r.reads[typ] = true
	for _, name := range slices.AppendSeq(slices.Clone(props), maps.Keys(where)) {
		if name != "id" && name != "markings" {
			r.reads[typ+"."+name] = true
		}
	}
	return r.world.Objects(ctx, typ, where, props...)
}

func (r recorder) LinkTargets(ctx context.Context, link, from string) ([]string, error) {
	to, err := r.world.LinkTargets(ctx, link, from)
	r.reads[link] = true
	r.saw(append(to, from)...)
	return to, err
}

func (r recorder) LinkSources(ctx context.Context, link, to string) ([]string, error) {
	from, err := r.world.LinkSources(ctx, link, to)
	r.reads[link] = true
	r.saw(append(from, to)...)
	return from, err
}

// 표에 없는 정의를 읽으면 deprecated가 돼도 액션이 거부되지 않고, 읽지 않는 정의가 표에 있으면 멀쩡한 액션이 거부됨.
func TestRuleReads(t *testing.T) {
	set := definitions(t)
	reads := map[string]map[string]bool{}
	for _, v := range readVectors(t) {
		r := recorder{world{v.Links, set, v.Objects}, map[string]bool{}}
		var refused *Refusal
		if err := v.run(t.Context(), r); err != nil && !errors.As(err, &refused) {
			t.Fatalf("%s/%s: %v", v.Rule, v.Name, err)
		}
		delete(r.reads, "")
		for _, value := range v.Params { // 파라미터의 유형은 정의의 object_types로 따로 검사함
			if id, ok := value.(string); ok {
				delete(r.reads, set.TypeOf(id))
			}
		}
		if reads[v.Rule] == nil {
			reads[v.Rule] = map[string]bool{}
		}
		maps.Copy(reads[v.Rule], r.reads)
	}
	for _, name := range defs.RuleNames() {
		want := defs.RuleReads(name)
		slices.Sort(want)
		if got := slices.Sorted(maps.Keys(reads[name])); !slices.Equal(got, want) {
			t.Errorf("%s가 읽은 정의 %q, defs의 ruleReads %q", name, got, want)
		}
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
			if pass && slices.Contains(alwaysRefused, name) {
				continue
			}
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

func definitions(t *testing.T) defs.Set {
	t.Helper()
	set, err := newValidator(t, "ontology.v1.json").LoadSet(os.DirFS(".."))
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func checksOf(t *testing.T, action string) []defs.Check {
	t.Helper()
	actions, err := newValidator(t, "action_type.v1.json").LoadActions(os.DirFS(".."), definitions(t))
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
			if err := Run(t.Context(), store, Config{}, c, Input{Params: params}); err != nil {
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
	checks, set := checksOf(t, "dismiss_review_comment"), definitions(t)
	posted := func(target string) Store {
		return world{
			links{{"execution_of", "execution:1", "proposal:1"}, {"proposal_targets", "proposal:1", target}},
			set,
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
			err := Run(t.Context(), tc.store, Config{}, defs.Check{ID: "mute_of_alert", Rule: defs.Rule{Name: tc.rule, Args: args}}, Input{Params: tc.params})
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

// 설정이 빠졌거나 읽은 값이 깨졌으면 거부 코드를 남기지 않음. 고친 뒤 다시 판정할 수 있어야 함.
func TestRunUndecidedInput(t *testing.T) {
	set := definitions(t)
	cidr := func(rule string, args map[string]any) vector {
		args["param"] = "cidr"
		return vector{Rule: rule, Args: args, Params: map[string]any{"cidr": "198.51.100.0/24"}}
	}
	with := func(v vector, change func(*vector)) vector {
		change(&v)
		return v
	}
	neverBlock := func() vector { return cidr("cidr_disjoint", map[string]any{"config": "config.never_block"}) }
	list := func(items ...string) func(*vector) {
		return func(v *vector) { v.Config.Lists = map[string][]string{"never_block": items} }
	}
	for name, v := range map[string]vector{
		"설정에 없는 목록":    neverBlock(),
		"빈 차단 금지 목록":   with(neverBlock(), list()),
		"목록에 대역이 아닌 값": with(neverBlock(), list("203.0.113.0/24", "example-org")),
		"목록에 호스트 비트":   with(neverBlock(), list("203.0.113.1/24")),
		"겹친 뒤에 깨진 값":   with(neverBlock(), list("198.51.100.0/24", "example-org")),
		"설정에 없는 시간대":   {Rule: "outside_window", Args: map[string]any{"config": "config.deploy_freeze"}},
		"모르는 범위":       cidr("cidr_not_in", map[string]any{"ranges": []any{"public"}}),
		"대역이 아닌 파라미터":  with(cidr("cidr_prefix_min", map[string]any{"v4": 24.0, "v6": 48.0}), func(v *vector) { v.Params["cidr"] = "198.51.100.7" }),
		"없는 첨부":        {Rule: "attachment_items_max", Args: map[string]any{"param": "comments", "max": 2.0}, Params: map[string]any{"comments": "comments.json"}},
		"저장된 대역이 깨짐":   with(cidr("no_active_overlap", map[string]any{}), func(v *vector) { v.Objects = []object{{"IpBlock", "ip_block:1", nil}} }),
	} {
		t.Run(name, func(t *testing.T) {
			err := v.run(t.Context(), world{v.Links, set, v.Objects})
			var r *Refusal
			if err == nil || errors.As(err, &r) {
				t.Errorf("오류 %v, 원함 판정하지 못한 오류", err)
			}
		})
	}
}

// 어느 읽기가 실패해도 통과하거나 거부로 남으면 안 됨.
func TestEveryReadFailureUndecided(t *testing.T) {
	set, down := definitions(t), errors.New("저장소 연결 실패")
	for _, v := range readVectors(t) {
		for n := 1; ; n++ {
			store := &failing{world: world{v.Links, set, v.Objects}, left: n, err: down}
			err := v.run(t.Context(), store)
			if store.left > 0 { // n번째 읽기가 없음
				break
			}
			if !errors.Is(err, down) {
				t.Errorf("%s/%s: %d번째 읽기가 실패했는데 %v", v.Rule, v.Name, n, err)
			}
		}
	}
}

// failing은 left번째 읽기에서 실패함.
type failing struct {
	world
	left int
	err  error
}

func (f *failing) fail() error {
	if f.left--; f.left == 0 {
		return f.err
	}
	return nil
}

func (f *failing) Objects(ctx context.Context, typ string, where map[string]any, props ...string) ([]Object, error) {
	if err := f.fail(); err != nil {
		return nil, err
	}
	return f.world.Objects(ctx, typ, where, props...)
}

func (f *failing) LinkTargets(ctx context.Context, link, from string) ([]string, error) {
	if err := f.fail(); err != nil {
		return nil, err
	}
	return f.world.LinkTargets(ctx, link, from)
}

func (f *failing) LinkSources(ctx context.Context, link, to string) ([]string, error) {
	if err := f.fail(); err != nil {
		return nil, err
	}
	return f.world.LinkSources(ctx, link, to)
}
