// Package rules는 액션 정의의 validation 규칙을 제안·서명 단계에서 판정함.
// 규칙의 이름과 뜻은 docs/design/tasks/on-action-schema.md의 「등록된 규칙 함수」를 따름.
package rules

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"ontology/defs"
)

// Store는 규칙이 읽는 객체 저장소임. 지워진 객체는 없는 것으로 봄.
// 보이지 않는 객체가 있으면 「없음」을 확인하는 규칙이 잘못 통과하므로 모든 객체를 보는 주체로 읽어야 함.
type Store interface {
	// TypeOf는 객체 ID의 앞부분으로 정한 유형. 모르는 ID면 빈 글자.
	TypeOf(id string) string
	// Objects는 유형 typ에서 where가 모두 맞는 객체. props는 함께 읽을 속성. 둘 다 정의의 속성 이름임.
	// where의 값이 nil이면 빈 속성, After면 그 시각 뒤, map이면 json 속성이 그 키와 값을 가진 것, 나머지는 같은 값.
	Objects(ctx context.Context, typ string, where map[string]any, props ...string) ([]Object, error)
	// LinkTargets는 객체 from에서 나가는 link가 가리키는 객체 ID를 모두 돌려줌. 링크가 없으면 빈 목록.
	LinkTargets(ctx context.Context, link, from string) ([]string, error)
	// LinkSources는 링크 link로 객체 to를 가리키는 객체 ID를 모두 돌려줌.
	LinkSources(ctx context.Context, link, to string) ([]string, error)
}

// After는 이 시각보다 뒤라는 조건임.
type After time.Time

// Object는 저장소에서 읽은 객체. Properties에는 읽어 달라고 한 속성만 있고 값이 없으면 nil임.
// 값은 string, int64, bool, time.Time이고 목록과 json은 []any, map[string]any임.
type Object struct {
	ID         string
	Properties map[string]any
}

func (o Object) text(name string) string {
	s, _ := o.Properties[name].(string)
	return s
}

// Config는 정의의 config.<이름>이 가리키는 값. 이름에서 config.을 뺀 것이 키임.
type Config struct {
	Lists   map[string][]string
	Windows map[string][]Window
}

// Window는 시작은 들고 끝은 들지 않는 시간대임.
type Window struct{ Start, End time.Time }

// Input은 판정할 제안임.
type Input struct {
	Params      map[string]any    // 승인 문서의 params와 같은 모양. 값은 string, int64, []string
	Attachments map[string][]byte // 첨부 이름과 바이트
	Run         string            // 제안한 실행의 BotRun ID
	Proposal    string            // 이미 기록한 제안이면 그 ID. 자기 자신을 중복으로 세지 않는 데 씀
	Now         time.Time
}

// Refusal은 규칙이 입력을 거부했다는 뜻임. 저장소 오류처럼 판정하지 못한 경우와 구분함.
type Refusal struct {
	Code    string // validation:<검증 id>
	Message string
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Message }

// ErrNoAttachment는 규칙이 읽을 첨부의 바이트를 받지 못했다는 뜻임.
var ErrNoAttachment = errors.New("첨부의 바이트가 없음")

// call은 규칙 하나의 실행임.
type call struct {
	Store
	Input
	config Config
	args   map[string]any
}

type ruleFunc func(ctx context.Context, c call) (bool, error)

var funcs = map[string]ruleFunc{
	"cidr_not_in":          cidrNotIn,
	"cidr_prefix_min":      cidrPrefixMin,
	"cidr_disjoint":        cidrDisjoint,
	"in_config":            inConfig,
	"attachment_items_max": attachmentItemsMax,
	"outside_window":       outsideWindow,

	"no_active_overlap":        noActiveOverlap,
	"pr_of_run":                prOfRun,
	"head_sha_current":         headSHACurrent,
	"attachment_paths_changed": attachmentPathsChanged,
	"once_per_run":             oncePerRun,
	"no_open_duplicate":        noOpenDuplicate,
	"evidence_not_marked":      evidenceNotMarked,
	"check_run_passed":         checkRunPassed,
	"digest_running":           digestRunning,
	"digest_deployed_before":   digestDeployedBefore,
	"no_open_incident":         noOpenIncident,
	"matchers_single_alert":    matchersSingleAlert,
	"slo_alert_has_incident":   sloAlertHasIncident,
	"active_mutes_max":         activeMutesMax,
	"mute_of_alert":            muteOfAlert,
	"review_of_pr":             reviewOfPR,
}

// Run은 검증 하나를 실행함. nil이면 통과, *Refusal이면 거부, 그 밖의 오류면 판정하지 못한 것임.
func Run(ctx context.Context, store Store, config Config, check defs.Check, in Input) error {
	rule, ok := funcs[check.Rule.Name]
	if !ok {
		return fmt.Errorf("%s: 구현되지 않은 규칙 함수임: %s", check.ID, check.Rule.Name)
	}
	pass, err := rule(ctx, call{store, in, config, check.Rule.Args})
	if err != nil {
		return fmt.Errorf("%s: %w", check.ID, err)
	}
	if !pass {
		return &Refusal{Code: "validation:" + check.ID, Message: check.Message}
	}
	return nil
}

// text는 규칙 인자 arg가 가리키는 파라미터의 글자 값임. 빈 값은 판정하지 못한 것으로 봄.
func (c call) text(arg string) (string, error) {
	name, _ := c.args[arg].(string)
	value, _ := c.Params[name].(string)
	if value == "" {
		return "", fmt.Errorf("인자 %s의 파라미터 %q에 값이 없음", arg, name)
	}
	return value, nil
}

// texts는 인자 여럿의 값을 적은 순서로 돌려줌.
func (c call) texts(args ...string) ([]string, error) {
	values := make([]string, len(args))
	for i, arg := range args {
		var err error
		if values[i], err = c.text(arg); err != nil {
			return nil, err
		}
	}
	return values, nil
}

// words는 정의에 적은 낱말 목록 인자임.
func (c call) words(arg string) []string {
	list, _ := c.args[arg].([]any)
	words := make([]string, len(list))
	for i, v := range list {
		words[i], _ = v.(string)
	}
	return words
}

func (c call) number(arg string) int {
	n, _ := c.args[arg].(int)
	return n
}

// configName은 config 인자에서 config.을 뺀 이름임.
func (c call) configName() string {
	name, _ := c.args["config"].(string)
	return strings.TrimPrefix(name, "config.")
}

func (c call) list() ([]string, error) {
	list, ok := c.config.Lists[c.configName()]
	if !ok {
		return nil, fmt.Errorf("설정에 목록 %s가 없음", c.configName())
	}
	return list, nil
}

// attachment는 첨부 파라미터 param의 바이트임.
func (c call) attachment() ([]byte, error) {
	name, err := c.text("param")
	if err != nil {
		return nil, err
	}
	data, ok := c.Attachments[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrNoAttachment, name)
	}
	return data, nil
}

// one은 유형 typ에서 ID가 id인 객체임. 없으면 모든 속성이 빈 객체라 값을 견주는 쪽이 거부함.
func (c call) one(ctx context.Context, typ, id string, props ...string) (Object, error) {
	found, err := c.Objects(ctx, typ, map[string]any{"id": id}, props...)
	if err != nil || len(found) == 0 {
		return Object{}, err
	}
	return found[0], nil
}

// target은 N:1 링크가 가리키는 객체 ID임. 하나가 아니면 빈 글자.
func (c call) target(ctx context.Context, link, from string) (string, error) {
	targets, err := c.LinkTargets(ctx, link, from)
	if err != nil || len(targets) != 1 {
		return "", err
	}
	return targets[0], nil
}
