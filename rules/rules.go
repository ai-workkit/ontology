// Package rules는 액션 정의의 validation 규칙을 제안·서명 단계에서 판정함.
// 규칙의 이름과 뜻은 docs/design/tasks/on-action-schema.md의 「등록된 규칙 함수」를 따름.
package rules

import (
	"context"
	"fmt"

	"ontology/defs"
)

// Store는 규칙이 읽는 객체 저장소임.
type Store interface {
	// LinkTargets는 객체 from에서 나가는 link가 가리키는 객체 ID를 모두 돌려줌. 링크가 없으면 빈 목록.
	LinkTargets(ctx context.Context, link, from string) ([]string, error)
	// Objects는 유형 typ에서 where의 속성이 모두 그 값인 객체. 정의의 속성 이름이나 id를 적음. props는 함께 읽을 속성.
	Objects(ctx context.Context, typ string, where map[string]any, props ...string) ([]Object, error)
}

// Object는 저장소에서 읽은 객체. Properties에는 읽어 달라고 한 속성만 있고 값이 없으면 nil임.
type Object struct {
	ID         string
	Properties map[string]any
}

// Refusal은 규칙이 입력을 거부했다는 뜻임. 저장소 오류처럼 판정하지 못한 경우와 구분함.
type Refusal struct {
	Code    string // validation:<검증 id>
	Message string
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Message }

type ruleFunc func(ctx context.Context, store Store, args, params map[string]any) (bool, error)

// defs.RuleNames 가운데 구현한 규칙. 나머지는 이슈 #31에서 더함.
var funcs = map[string]ruleFunc{
	"mute_of_alert": muteOfAlert,
	"review_of_pr":  reviewOfPR,
}

// Run은 검증 하나를 실행함. nil이면 통과, *Refusal이면 거부, 그 밖의 오류면 판정하지 못한 것임.
// params는 승인 문서의 params와 같은 모양임.
func Run(ctx context.Context, store Store, check defs.Check, params map[string]any) error {
	rule, ok := funcs[check.Rule.Name]
	if !ok {
		return fmt.Errorf("%s: 구현되지 않은 규칙 함수임: %s", check.ID, check.Rule.Name)
	}
	pass, err := rule(ctx, store, check.Rule.Args, params)
	if err != nil {
		return fmt.Errorf("%s: %w", check.ID, err)
	}
	if !pass {
		return &Refusal{Code: "validation:" + check.ID, Message: check.Message}
	}
	return nil
}

// text는 규칙 인자 arg가 가리키는 파라미터의 글자 값임. 빈 값은 판정하지 못한 것으로 봄.
func text(args, params map[string]any, arg string) (string, error) {
	name, _ := args[arg].(string)
	value, _ := params[name].(string)
	if value == "" {
		return "", fmt.Errorf("인자 %s의 파라미터 %q에 값이 없음", arg, name)
	}
	return value, nil
}

// mute_of는 N:1이라 대상이 둘 이상이면 어느 알림의 음소거인지 정할 수 없어 거부함.
func muteOfAlert(ctx context.Context, store Store, args, params map[string]any) (bool, error) {
	mute, err := text(args, params, "mute")
	if err != nil {
		return false, err
	}
	alert, err := text(args, params, "alert")
	if err != nil {
		return false, err
	}
	targets, err := store.LinkTargets(ctx, "mute_of", mute)
	if err != nil {
		return false, err
	}
	return len(targets) == 1 && targets[0] == alert, nil
}

// 리뷰를 올린 실행마다 제안의 대상이 pr이어야 함. 같은 ID의 리뷰가 다른 PR에도 있으면 어느 것이 철회될지 정할 수 없어 거부함.
func reviewOfPR(ctx context.Context, store Store, args, params map[string]any) (bool, error) {
	review, err := text(args, params, "review_id")
	if err != nil {
		return false, err
	}
	pr, err := text(args, params, "pr")
	if err != nil {
		return false, err
	}
	executions, err := store.Objects(ctx, "Execution", map[string]any{"external_ref": review})
	if err != nil {
		return false, err
	}
	posted := false
	for _, e := range executions {
		proposals, err := store.LinkTargets(ctx, "execution_of", e.ID)
		if err != nil {
			return false, err
		}
		if len(proposals) != 1 {
			return false, nil
		}
		// 철회한 실행도 external_ref에 같은 리뷰를 적을 수 있어 다른 액션의 제안은 건너뜀
		posts, err := store.Objects(ctx, "Proposal", map[string]any{"id": proposals[0], "action_type": "post_review_comment"})
		if err != nil {
			return false, err
		}
		if len(posts) == 0 {
			continue
		}
		targets, err := store.LinkTargets(ctx, "proposal_targets", proposals[0])
		if err != nil {
			return false, err
		}
		if len(targets) != 1 || targets[0] != pr {
			return false, nil
		}
		posted = true
	}
	return posted, nil
}
