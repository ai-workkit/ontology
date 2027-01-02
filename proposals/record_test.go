package proposals

import (
	"errors"
	"strings"
	"testing"
)

func TestDecisionCheck(t *testing.T) {
	for name, c := range map[string]struct {
		d  Decision
		ok bool
	}{
		"승인":          {Decision{Kind: "approval", Actor: "person:1", Role: "security-approver", At: 1}, true},
		"정책 승인":       {Decision{Kind: "approval", Actor: "policy:post_review_comment@0123456789abcdef", At: 1}, true},
		"거절":          {Decision{Kind: "rejected", Actor: "person:1", Role: "member", At: 1}, true},
		"이유가 있는 거절":   {Decision{Kind: "rejected", Actor: "person:1", Role: "member", Refusal: "wrong_target", At: 1}, true},
		"모르는 이유의 거절":  {Decision{Kind: "rejected", Actor: "person:1", Role: "member", Refusal: "sign_failed", At: 1}, false},
		"글로 적은 거절 이유": {Decision{Kind: "rejected", Actor: "person:1", Role: "member", Refusal: "대상이 틀림", At: 1}, false},
		"역할 없는 거절":    {Decision{Kind: "rejected", Actor: "person:1", Refusal: "other", At: 1}, false},
		"이유가 있는 승인":   {Decision{Kind: "approval", Actor: "person:1", Role: "member", Refusal: "other", At: 1}, false},
		"서명":          {Decision{Kind: "signed", At: 1}, true},
		"실패":          {Decision{Kind: "failed", Refusal: "sign_failed", At: 1}, true},
		"역할 없는 승인":    {Decision{Kind: "approval", Actor: "person:1", At: 1}, false},
		"봇의 승인":       {Decision{Kind: "approval", Actor: "bot:a", Role: "member", At: 1}, false},
		"승인자가 없음":     {Decision{Kind: "approval", Role: "member", At: 1}, false},
		"긴 승인자":       {Decision{Kind: "approval", Actor: "person:" + strings.Repeat("1", 128), Role: "member", At: 1}, false},
		"줄바꿈이 있는 승인자": {Decision{Kind: "approval", Actor: "person:1\n", Role: "member", At: 1}, false},
		"정책의 거절":      {Decision{Kind: "rejected", Actor: "policy:a@b", At: 1}, false},
		"이유 없는 실패":    {Decision{Kind: "failed", At: 1}, false},
		"글로 적은 이유":    {Decision{Kind: "failed", Refusal: "서명 실패", At: 1}, false},
		"승인자가 있는 서명":  {Decision{Kind: "signed", Actor: "person:1", At: 1}, false},
		"때가 없음":       {Decision{Kind: "signed"}, false},
		"모르는 종류":      {Decision{Kind: "executed", At: 1}, false},
	} {
		invalid := (*InvalidError)(nil)
		if err := c.d.check(); (err == nil) != c.ok || err != nil && !errors.As(err, &invalid) {
			t.Errorf("%s: 오류 %v", name, err)
		}
	}
}

func TestExecutionCheck(t *testing.T) {
	good := Execution{Nonce: strings.Repeat("0a", 16), KeyID: "approval-2026", ExecutorVersion: "0.1.0", StartedAt: 1, FinishedAt: 1, Result: "succeeded", Reason: "readback_ok", ExternalRef: "silence:1"}
	for name, c := range map[string]struct {
		change func(*Execution)
		ok     bool
	}{
		"성공":              {func(*Execution) {}, true},
		"실패":              {func(e *Execution) { e.Result, e.Reason, e.ExternalRef = "failed", "readback_absent", "" }, true},
		"대문자 nonce":       {func(e *Execution) { e.Nonce = strings.ToUpper(e.Nonce) }, false},
		"키의 이름이 없음":       {func(e *Execution) { e.KeyID = "" }, false},
		"실행기의 판이 없음":      {func(e *Execution) { e.ExecutorVersion = "" }, false},
		"끝이 시작보다 이름":      {func(e *Execution) { e.StartedAt = 2 }, false},
		"시작이 없음":          {func(e *Execution) { e.StartedAt = 0 }, false},
		"확정하지 못함":         {func(e *Execution) { e.Result = "unknown" }, false},
		"이유 없는 실패":        {func(e *Execution) { e.Result, e.Reason = "failed", "" }, false},
		"이유 없는 성공":        {func(e *Execution) { e.Reason = "" }, false},
		"사람이 확정한 성공":      {func(e *Execution) { e.Reason = "human" }, true},
		"확인했다는 실패":        {func(e *Execution) { e.Result = "failed" }, false},
		"긴 키 이름":          {func(e *Execution) { e.KeyID = strings.Repeat("k", 65) }, false},
		"글로 적은 이유":        {func(e *Execution) { e.Result, e.Reason = "failed", "게이트웨이 오류" }, false},
		"가장 긴 결과 ID":      {func(e *Execution) { e.ExternalRef = strings.Repeat("a", 2048) }, true},
		"긴 결과 ID":         {func(e *Execution) { e.ExternalRef = strings.Repeat("a", 2049) }, false},
		"제어 문자가 있는 결과 ID": {func(e *Execution) { e.ExternalRef = "a\x1b" }, false},
	} {
		e := good
		c.change(&e)
		invalid := (*InvalidError)(nil)
		if err := e.check(); (err == nil) != c.ok || err != nil && !errors.As(err, &invalid) {
			t.Errorf("%s: 오류 %v", name, err)
		}
	}
}
