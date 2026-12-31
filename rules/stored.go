package rules

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"
)

// 객체 저장소를 읽는 규칙. 읽는 정의가 바뀌면 defs/action.go의 ruleReads와 계약의 표를 함께 고침.

func noActiveOverlap(ctx context.Context, c call) (bool, error) {
	cidr, err := c.cidr()
	if err != nil {
		return false, err
	}
	blocks, err := c.Objects(ctx, "IpBlock", map[string]any{"removed_at": nil}, "cidr")
	if err != nil {
		return false, err
	}
	for _, b := range blocks {
		blocked, err := ParseCIDR(b.text("cidr"))
		if err != nil {
			return false, fmt.Errorf("%s: %w", b.ID, err)
		}
		if blocked.Overlaps(cidr) {
			return false, nil
		}
	}
	return true, nil
}

func prOfRun(ctx context.Context, c call) (bool, error) {
	pr, err := c.text("pr")
	if err != nil {
		return false, err
	}
	on, err := c.target(ctx, "run_on", c.Run)
	return on == pr, err
}

func headSHACurrent(ctx context.Context, c call) (bool, error) {
	args, err := c.texts("pr", "sha")
	if err != nil {
		return false, err
	}
	pr, err := c.one(ctx, "PullRequest", args[0], "head_sha")
	return pr.text("head_sha") == args[1], err
}

// 경로 목록을 아직 읽지 못한 PR이면 거부함.
func attachmentPathsChanged(ctx context.Context, c call) (bool, error) {
	id, err := c.text("pr")
	if err != nil {
		return false, err
	}
	data, err := c.attachment()
	if err != nil {
		return false, err
	}
	var comments []struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(data, &comments) != nil || comments == nil {
		return false, nil
	}
	pr, err := c.one(ctx, "PullRequest", id, "changed_paths")
	if err != nil {
		return false, err
	}
	changed, ok := pr.Properties["changed_paths"].([]any)
	for _, comment := range comments {
		ok = ok && slices.Contains(changed, any(comment.Path))
	}
	return ok, nil
}

// 링크 proposed_in 대신 속성을 봄. BotRun은 실행이 끝난 뒤에 생기고 그 전에는 링크가 보이지 않음.
func oncePerRun(ctx context.Context, c call) (bool, error) {
	pr, err := c.text("pr")
	if err != nil {
		return false, err
	}
	if c.Run == "" { // 실행이 아닌 사람의 제안
		return false, nil
	}
	proposals, err := c.Objects(ctx, "Proposal", map[string]any{"run": c.Run, "target_ref": pr})
	return !slices.ContainsFunc(proposals, func(p Object) bool { return p.ID != c.Proposal }), err
}

// Issue에는 중복 키가 없어 같은 키의 제안과 그 실행이 만든 이슈를 봄.
func noOpenDuplicate(ctx context.Context, c call) (bool, error) {
	key, err := c.text("param")
	if err != nil {
		return false, err
	}
	same, err := c.Objects(ctx, "Proposal", map[string]any{"params": map[string]any{c.args["param"].(string): key}}, "status", "expires_at")
	if err != nil {
		return false, err
	}
	for _, p := range same {
		if p.ID == c.Proposal {
			continue
		}
		open, err := c.waitingOrOpen(ctx, p)
		if err != nil || open {
			return false, err
		}
	}
	return true, nil
}

// waitingOrOpen은 제안이 결과를 기다리거나 그 제안으로 만든 이슈가 열려 있는지 봄. 이슈를 찾지 못하면 열린 것으로 봄.
func (c call) waitingOrOpen(ctx context.Context, p Object) (bool, error) {
	status := p.text("status")
	if expires, ok := p.Properties["expires_at"].(time.Time); status == "approved" || status == "pending" && (!ok || expires.After(c.Now)) {
		return true, nil
	}
	runs, err := c.Objects(ctx, "Execution", map[string]any{"proposal": p.ID}, "external_ref")
	if err != nil {
		return false, err
	}
	for _, run := range runs {
		ref := run.text("external_ref")
		if ref == "" { // 실패한 실행은 만든 것이 없을 수 있음
			if status == "failed" {
				continue
			}
			return true, nil
		}
		issues, err := c.Objects(ctx, "Issue", map[string]any{"key": ref}, "status_category")
		if err != nil {
			return false, err
		}
		if len(issues) == 0 || slices.ContainsFunc(issues, func(i Object) bool { return i.text("status_category") != "done" }) {
			return true, nil
		}
	}
	return false, nil
}

func evidenceNotMarked(ctx context.Context, c call) (bool, error) {
	id, err := c.text("param")
	if err != nil {
		return false, err
	}
	typ := c.TypeOf(id)
	if typ == "" {
		return false, nil
	}
	evidence, err := c.one(ctx, typ, id, "markings")
	if err != nil {
		return false, err
	}
	markings, ok := evidence.Properties["markings"].([]any)
	for _, m := range c.words("markings") {
		ok = ok && !slices.Contains(markings, any(m))
	}
	return ok, nil
}

// CheckRun에는 커밋만 있고 이미지 digest가 없어 같은 digest에서 통과했는지 알 수 없음. 견줄 속성을 정할 때까지 늘 거부함.
func checkRunPassed(context.Context, call) (bool, error) { return false, nil }

// deploys는 서비스를 그 환경에 내보내 성공한 배포임.
func (c call) deploys(ctx context.Context, service, env string, props ...string) ([]Object, error) {
	ids, err := c.LinkSources(ctx, "deploy_of", service)
	if err != nil {
		return nil, err
	}
	var deploys []Object
	for _, id := range ids {
		found, err := c.Objects(ctx, "Deploy", map[string]any{"id": id, "env": env, "result": "success"}, append(props, "image_digest")...)
		if err != nil {
			return nil, err
		}
		deploys = append(deploys, found...)
	}
	return deploys, nil
}

// sameDigest는 배포 도구가 앞에 붙이는 sha256:을 떼고 견줌. 파라미터의 sha에는 접두어가 없음.
func sameDigest(deploy Object, digest string) bool {
	return strings.TrimPrefix(deploy.text("image_digest"), "sha256:") == digest
}

// 되돌리지 않은 배포 가운데 가장 늦게 끝난 것을 떠 있는 것으로 봄.
func digestRunning(ctx context.Context, c call) (bool, error) {
	args, err := c.texts("service", "env", "digest")
	if err != nil {
		return false, err
	}
	deploys, err := c.deploys(ctx, args[0], args[1], "finished_at", "rolled_back_at")
	if err != nil {
		return false, err
	}
	var last time.Time
	running := false
	for _, d := range deploys {
		finished, ok := d.Properties["finished_at"].(time.Time)
		if !ok || d.Properties["rolled_back_at"] != nil || finished.Before(last) {
			continue
		}
		running = sameDigest(d, args[2]) && (running || finished.After(last))
		last = finished
	}
	return running, nil
}

func digestDeployedBefore(ctx context.Context, c call) (bool, error) {
	args, err := c.texts("service", "env", "digest")
	if err != nil {
		return false, err
	}
	deploys, err := c.deploys(ctx, args[0], args[1])
	return slices.ContainsFunc(deploys, func(d Object) bool { return sameDigest(d, args[2]) }), err
}

// serviceOf는 알림이 울린 서비스임. 이어진 서비스가 없으면 빈 글자.
func (c call) serviceOf(ctx context.Context, alert string) (string, error) {
	on, err := c.target(ctx, "alert_on", alert)
	if err != nil || c.TypeOf(on) != "Endpoint" {
		return on, err
	}
	return c.target(ctx, "endpoint_of", on)
}

// openIncident는 열린 장애 가운데 등급이 severities에 들고 알림 하나라도 related인 것이 있는지 봄.
// severities가 없으면 등급을 보지 않음. 등급이 빈 장애는 해당하는 것으로 봄.
func (c call) openIncident(ctx context.Context, severities []string, related func(alert string) (bool, error)) (bool, error) {
	props := []string{}
	if len(severities) > 0 {
		props = append(props, "severity")
	}
	incidents, err := c.Objects(ctx, "Incident", map[string]any{"resolved_at": nil}, props...)
	if err != nil {
		return false, err
	}
	for _, i := range incidents {
		if severity := i.text("severity"); severity != "" && !slices.Contains(severities, severity) {
			continue
		}
		alerts, err := c.LinkTargets(ctx, "incident_from", i.ID)
		if err != nil {
			return false, err
		}
		for _, alert := range alerts {
			if yes, err := related(alert); err != nil || yes {
				return yes, err
			}
		}
	}
	return false, nil
}

func noOpenIncident(ctx context.Context, c call) (bool, error) {
	service, err := c.text("service")
	if err != nil {
		return false, err
	}
	open, err := c.openIncident(ctx, c.words("severities"), func(alert string) (bool, error) {
		on, err := c.serviceOf(ctx, alert)
		return on == service, err
	})
	return !open && err == nil, err
}

// matcher는 <라벨>=<값>을 나눔. 값은 첫 = 뒤의 전부임. bot-guard의 mute_alert 핸들러와 같은 것만 받음.
func matcher(s string) (label, value string, ok bool) {
	label, value, ok = strings.Cut(s, "=")
	if !ok || value == "" || value[0] == '~' || label == "" || len(label) > 128 || label[0] >= '0' && label[0] <= '9' {
		return "", "", false
	}
	for _, c := range []byte(label) {
		if (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && c != '_' {
			return "", "", false
		}
	}
	return label, value, true
}

// alertname이 대상 알림의 규칙과 같은 등호 매처가 있으면 다른 규칙에는 맞지 않음.
func matchersSingleAlert(ctx context.Context, c call) (bool, error) {
	id, err := c.text("alert")
	if err != nil {
		return false, err
	}
	name, _ := c.args["matchers"].(string)
	matchers, ok := c.Params[name].([]string)
	if !ok {
		return false, fmt.Errorf("인자 matchers의 파라미터 %q에 목록이 없음", name)
	}
	labels := map[string]string{}
	for _, m := range matchers {
		label, value, ok := matcher(m)
		if _, twice := labels[label]; !ok || twice {
			return false, nil
		}
		labels[label] = value
	}
	alert, err := c.one(ctx, "Alert", id, "rule")
	return labels["alertname"] != "" && labels["alertname"] == alert.text("rule"), err
}

// 호출 알림은 severity가 page인 것임. 서비스를 모르거나 등급이 비어 있으면 tier 1로 봄.
func sloAlertHasIncident(ctx context.Context, c call) (bool, error) {
	id, err := c.text("alert")
	if err != nil {
		return false, err
	}
	alert, err := c.one(ctx, "Alert", id, "severity")
	if err != nil {
		return false, err
	}
	if severity := alert.text("severity"); severity != "" && severity != "page" {
		return true, nil
	}
	service, err := c.serviceOf(ctx, id)
	if err != nil {
		return false, err
	}
	if service != "" {
		s, err := c.one(ctx, "Service", service, "tier")
		if err != nil {
			return false, err
		}
		if tier, ok := s.Properties["tier"].(int64); ok && tier != 1 {
			return true, nil
		}
	}
	return c.openIncident(ctx, nil, func(other string) (bool, error) {
		if other == id || service == "" {
			return other == id, nil
		}
		on, err := c.serviceOf(ctx, other)
		return on == service, err
	})
}

// teamOf는 알림이 울린 서비스의 저장소를 소유한 팀임. 찾지 못하면 빈 글자.
func (c call) teamOf(ctx context.Context, alert string) (string, error) {
	id, err := c.serviceOf(ctx, alert)
	for _, link := range []string{"service_in_repo", "repo_owned_by"} {
		if err != nil || id == "" {
			return "", err
		}
		id, err = c.target(ctx, link, id)
	}
	return id, err
}

// 소유 팀을 모르는 알림이면 거부함.
func activeMutesMax(ctx context.Context, c call) (bool, error) {
	alert, err := c.text("alert")
	if err != nil {
		return false, err
	}
	team, err := c.teamOf(ctx, alert)
	if err != nil || team == "" {
		return false, err
	}
	mutes, err := c.Objects(ctx, "Mute", map[string]any{"until": After(c.Now)})
	if err != nil {
		return false, err
	}
	count := 1 // 이번 것
	for _, m := range mutes {
		muted, err := c.target(ctx, "mute_of", m.ID)
		if err != nil {
			return false, err
		}
		if muted == "" {
			continue
		}
		owner, err := c.teamOf(ctx, muted)
		if err != nil {
			return false, err
		}
		if owner == team {
			count++
		}
	}
	return count <= c.number("max"), nil
}

// mute_of는 N:1이라 대상이 둘 이상이면 어느 알림의 음소거인지 정할 수 없어 거부함.
func muteOfAlert(ctx context.Context, c call) (bool, error) {
	args, err := c.texts("mute", "alert")
	if err != nil {
		return false, err
	}
	muted, err := c.target(ctx, "mute_of", args[0])
	return muted == args[1], err
}

// 리뷰를 올린 실행마다 제안의 대상이 pr이어야 함. 같은 ID의 리뷰가 다른 PR에도 있으면 어느 것이 철회될지 정할 수 없어 거부함.
func reviewOfPR(ctx context.Context, c call) (bool, error) {
	args, err := c.texts("review_id", "pr")
	if err != nil {
		return false, err
	}
	executions, err := c.Objects(ctx, "Execution", map[string]any{"external_ref": args[0]})
	if err != nil {
		return false, err
	}
	posted := false
	for _, e := range executions {
		proposal, err := c.target(ctx, "execution_of", e.ID)
		if err != nil || proposal == "" {
			return false, err
		}
		// 철회한 실행도 external_ref에 같은 리뷰를 적을 수 있어 다른 액션의 제안은 건너뜀
		posts, err := c.Objects(ctx, "Proposal", map[string]any{"id": proposal, "action_type": "post_review_comment"})
		if err != nil {
			return false, err
		}
		if len(posts) == 0 {
			continue
		}
		target, err := c.target(ctx, "proposal_targets", proposal)
		if err != nil || target != args[1] {
			return false, err
		}
		posted = true
	}
	return posted, nil
}
