package proposals

import (
	"encoding/json/v2"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/signature"

	"ontology/defs"
	"ontology/rules"
)

func definitions(t *testing.T) (defs.Set, map[string]defs.Action) {
	t.Helper()
	validator := func(name string) *defs.Validator {
		schema, err := os.ReadFile("../schema/" + name)
		if err != nil {
			t.Fatal(err)
		}
		v, err := defs.NewValidator(schema)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	set, err := validator("ontology.v1.json").LoadSet(os.DirFS(".."))
	if err != nil {
		t.Fatal(err)
	}
	actions, err := validator("action_type.v1.json").LoadActions(os.DirFS(".."), set)
	if err != nil {
		t.Fatal(err)
	}
	return set, actions
}

func testConfig(t *testing.T) rules.Config {
	t.Helper()
	f, err := os.Open("testdata/config.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	config, err := ReadConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func TestDraft(t *testing.T) {
	set, actions := definitions(t)
	config := testConfig(t)
	blockIP := map[string]any{"cidr": "203.0.113.0/24", "ttl": 3600.0, "gateway": "edge", "evidence": "alert:1"}
	issue := map[string]any{"tracker": "github", "container": "acme/api", "title": "느린 엔드포인트", "body": "body.md", "labels": []any{"slow", "p1"},
		"dedupe_key": "slow:/pay", "evidence": "alert:1"}
	body := []Attachment{{"body.md", []byte("본문")}}
	review := map[string]any{"pr": "pr:1#2", "head_sha": strings.Repeat("a", 40), "comments": "c.json", "summary": "첫 줄\n\t둘째 줄"}
	comments := []Attachment{{"c.json", []byte("[]")}}
	for name, c := range map[string]struct {
		action      string
		params      map[string]any
		change      map[string]any // nil인 값은 뺌
		attachments []Attachment
		reason      string
		evidence    []string
		want        string // 빈 글자면 통과
	}{
		"맞음":              {action: "block_ip", params: blockIP},
		"선택 파라미터가 없음":     {action: "create_issue", params: issue, change: map[string]any{"labels": nil}, attachments: body},
		"첨부":              {action: "post_review_comment", params: review, attachments: comments},
		"필수가 없음":          {action: "block_ip", params: blockIP, change: map[string]any{"cidr": nil}, want: "cidr"},
		"모르는 파라미터":        {action: "block_ip", params: blockIP, change: map[string]any{"force": true}, want: "없는 파라미터"},
		"호스트 비트":          {action: "block_ip", params: blockIP, change: map[string]any{"cidr": "203.0.113.1/24"}, want: "cidr"},
		"다른 표기의 같은 대역":    {action: "block_ip", params: blockIP, change: map[string]any{"cidr": "2001:DB8::/48"}, want: "cidr"},
		"0초":              {action: "block_ip", params: blockIP, change: map[string]any{"ttl": 0.0}, want: "ttl"},
		"가장 긴 기간":         {action: "block_ip", params: blockIP, change: map[string]any{"ttl": 86400.0}},
		"긴 기간":            {action: "block_ip", params: blockIP, change: map[string]any{"ttl": 86401.0}, want: "ttl"},
		"소수":              {action: "block_ip", params: blockIP, change: map[string]any{"ttl": 1.5}, want: "ttl"},
		"글자인 정수":          {action: "block_ip", params: blockIP, change: map[string]any{"ttl": "3600"}, want: "ttl"},
		"설정에 없는 값":        {action: "block_ip", params: blockIP, change: map[string]any{"gateway": "lab"}, want: "gateway"},
		"다른 유형의 객체":       {action: "block_ip", params: blockIP, change: map[string]any{"evidence": "repo:1"}, want: "evidence"},
		"객체 ID가 아님":       {action: "block_ip", params: blockIP, change: map[string]any{"evidence": "1"}, want: "evidence"},
		"정의에 없는 값":        {action: "create_issue", params: issue, change: map[string]any{"tracker": "gitlab"}, attachments: body, want: "tracker"},
		"긴 글자":            {action: "create_issue", params: issue, change: map[string]any{"title": strings.Repeat("a", 481)}, attachments: body, want: "title"},
		"줄바꿈이 있는 글자":      {action: "create_issue", params: issue, change: map[string]any{"title": "a\nb"}, attachments: body, want: "title"},
		"빈 글자":            {action: "create_issue", params: issue, change: map[string]any{"title": ""}, attachments: body, want: "title"},
		"빈 목록":            {action: "create_issue", params: issue, change: map[string]any{"labels": []any{}}, attachments: body, want: "labels"},
		"겹친 항목":           {action: "create_issue", params: issue, change: map[string]any{"labels": []any{"p1", "p1"}}, attachments: body, want: "labels"},
		"허용하지 않은 항목":      {action: "create_issue", params: issue, change: map[string]any{"labels": []any{"p0"}}, attachments: body, want: "labels"},
		"글자가 아닌 항목":       {action: "create_issue", params: issue, change: map[string]any{"labels": []any{1.0}}, attachments: body, want: "labels"},
		"함께 보내지 않은 첨부":    {action: "create_issue", params: issue, want: "body"},
		"큰 첨부":            {action: "create_issue", params: issue, attachments: []Attachment{{"body.md", make([]byte, 65537)}}, want: "body"},
		"빈 첨부":            {action: "create_issue", params: issue, attachments: []Attachment{{"body.md", nil}}, want: "첨부"},
		"첨부의 이름이 경로":      {action: "create_issue", params: issue, attachments: []Attachment{{"../body.md", []byte("a")}}, want: "첨부"},
		"겹친 첨부":           {action: "create_issue", params: issue, attachments: slices.Concat(body, body), want: "첨부"},
		"가리키지 않는 첨부":      {action: "create_issue", params: issue, attachments: slices.Concat(body, comments), want: "첨부"},
		"많은 첨부":           {action: "create_issue", params: issue, attachments: make([]Attachment, 9), want: "8개"},
		"대문자 커밋":          {action: "post_review_comment", params: review, change: map[string]any{"head_sha": strings.Repeat("A", 40)}, attachments: comments, want: "head_sha"},
		"제어 문자가 있는 글":     {action: "post_review_comment", params: review, change: map[string]any{"summary": "a\x00"}, attachments: comments, want: "summary"},
		"긴 글":             {action: "post_review_comment", params: review, change: map[string]any{"summary": strings.Repeat("a", 8193)}, attachments: comments, want: "summary"},
		"승인 문서보다 큼":       {action: "post_review_comment", params: review, change: map[string]any{"summary": strings.Repeat("a", 8192)}, reason: strings.Repeat("\"", 2000), attachments: comments, want: "승인 문서"},
		"이유가 없음":          {action: "block_ip", params: blockIP, reason: "-", want: "reason"},
		"긴 이유":            {action: "block_ip", params: blockIP, reason: strings.Repeat("a", 4097), want: "reason"},
		"줄바꿈이 있는 이유":      {action: "block_ip", params: blockIP, reason: "첫 줄\n둘째 줄"},
		"제어 문자가 있는 이유":    {action: "block_ip", params: blockIP, reason: "\x1b[2J", want: "reason"},
		"근거가 객체 ID가 아님":   {action: "block_ip", params: blockIP, evidence: []string{"https://example.com"}, want: "evidence_refs"},
		"겹친 근거":           {action: "block_ip", params: blockIP, evidence: []string{"alert:1", "alert:1"}, want: "evidence_refs"},
		"유형 이름만 있는 근거의 끝": {action: "block_ip", params: blockIP, evidence: []string{"alert:" + strings.Repeat("a", 1024)}, want: "evidence_refs"},
	} {
		t.Run(name, func(t *testing.T) {
			params := maps.Clone(c.params)
			maps.Copy(params, c.change)
			maps.DeleteFunc(params, func(_ string, v any) bool { return v == nil })
			reason := c.reason
			switch reason {
			case "":
				reason = "로그인 실패"
			case "-":
				reason = ""
			}
			_, err := newDraft(actions[c.action], set, config, Request{c.action, params, reason, c.evidence, c.attachments})
			invalid := (*InvalidError)(nil)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("오류 %v", err)
			case c.want != "" && (!errors.As(err, &invalid) || !strings.Contains(invalid.Reason, c.want)):
				t.Errorf("오류 %v, 원함 %q", err, c.want)
			}
		})
	}
}

// 통과한 제안은 가장 긴 승인자와 키 이름으로도 서명할 수 있어야 함.
func TestDraftFitsEnvelope(t *testing.T) {
	set, actions := definitions(t)
	config := testConfig(t)
	signer, err := signature.New(signature.Config{KeyID: strings.Repeat("k", 64), Seed: make([]byte, signature.SeedSize), MaxTTL: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	largest := 0
	for size := 1; size <= 4096; size++ {
		d, err := newDraft(actions["post_review_comment"], set, config, Request{Reason: strings.Repeat("a", size), Attachments: []Attachment{{"c.json", []byte("[]")}},
			Params: map[string]any{"pr": "pr:1#2", "head_sha": strings.Repeat("a", 40), "comments": "c.json", "summary": strings.Repeat("a\n", 3000)}})
		if err != nil {
			break
		}
		largest = size
		if _, err := signer.Sign(signature.Payload{
			ProposalID: "p-" + strings.Repeat("0", 32), Action: d.action.ID, Target: d.target, Reason: d.reason, BoundSHA: strings.Repeat("0", 64),
			Approvers: []string{strings.Repeat("a", 128)}, ApprovedAt: 1_800_000_000, ExpiresAt: 1_800_001_800, Nonce: strings.Repeat("0", 32),
			TraceParent:       "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
			ActionTypeVersion: d.action.Version, Params: d.ordered, Attachments: d.attachments, CardTemplate: signature.CardTemplate, CardSHA256: strings.Repeat("0", 64),
		}); err != nil {
			t.Fatalf("이유가 %d바이트인 제안에 서명하지 못함: %v", size, err)
		}
	}
	if largest < 1 || largest == 4096 {
		t.Errorf("상한에 닿지 않음: %d", largest)
	}
}

func TestDraftOrderAndID(t *testing.T) {
	set, actions := definitions(t)
	request := func() Request {
		return Request{Action: "block_ip", Reason: "로그인 실패", EvidenceRefs: []string{"incident:1"},
			Params: map[string]any{"evidence": "alert:1", "gateway": "edge", "ttl": 3600.0, "cidr": "203.0.113.0/24"}}
	}
	id := func(bot, trace string, change func(*Request)) string {
		t.Helper()
		r := request()
		change(&r)
		d, err := newDraft(actions["block_ip"], set, testConfig(t), r)
		if err != nil {
			t.Fatal(err)
		}
		id, err := d.id(bot, trace)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	d, err := newDraft(actions["block_ip"], set, testConfig(t), request())
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(d.ordered)
	if want := `{"cidr":"203.0.113.0/24","ttl":3600,"gateway":"edge","evidence":"alert:1"}`; err != nil || string(data) != want {
		t.Errorf("params %s, 오류 %v", data, err)
	}
	if d.target != "203.0.113.0/24" || !slices.Equal(d.refs, []string{"alert:1", "incident:1"}) {
		t.Errorf("대상 %q, 객체 %q", d.target, d.refs)
	}
	same := func(*Request) {}
	first := id("bot:a", "1", same)
	if id("bot:a", "1", same) != first || len(first) != 34 {
		t.Errorf("같은 요청의 ID가 다르거나 모양이 틀림: %s", first)
	}
	seen := map[string]bool{first: true}
	for i, other := range []string{
		id("bot:b", "1", same), id("bot:a", "2", same),
		id("bot:a", "1", func(r *Request) { r.Reason = "다른 이유" }),
		id("bot:a", "1", func(r *Request) { r.EvidenceRefs = nil }),
		id("bot:a", "1", func(r *Request) { r.Params["ttl"] = 60.0 }),
	} {
		if seen[other] {
			t.Errorf("%d번째가 앞의 ID와 같음", i)
		}
		seen[other] = true
	}
}

func TestConfig(t *testing.T) {
	_, actions := definitions(t)
	good := testConfig(t)
	if err := checkActions(actions, good); err != nil {
		t.Errorf("맞는 설정: %v", err)
	}
	for name, content := range map[string]string{
		"모르는 필드":    `{"api_version": "action_config.v1", "list": {}}`,
		"다른 판":      `{"api_version": "action_config.v2"}`,
		"빈 값":       `{"api_version": "action_config.v1", "lists": {"a": [""]}}`,
		"겹친 값":      `{"api_version": "action_config.v1", "lists": {"a": ["x", "x"]}}`,
		"끝이 앞선 시간대": `{"api_version": "action_config.v1", "windows": {"a": [{"start": "2026-12-02T00:00:00Z", "end": "2026-12-01T00:00:00Z"}]}}`,
		"끝이 없는 시간대": `{"api_version": "action_config.v1", "windows": {"a": [{"start": "2026-12-02T00:00:00Z"}]}}`,
		"시작에 초 아래":  `{"api_version": "action_config.v1", "windows": {"a": [{"start": "2026-12-01T00:00:00.5Z", "end": "2026-12-02T00:00:00Z"}]}}`,
		"끝에 초 아래":   `{"api_version": "action_config.v1", "windows": {"a": [{"start": "2026-12-01T00:00:00Z", "end": "2026-12-02T00:00:00.000000001Z"}]}}`,
	} {
		if _, err := ReadConfig(strings.NewReader(content)); err == nil {
			t.Errorf("%s: 오류가 없음", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(good.Lists)) {
		config := rules.Config{Lists: maps.Clone(good.Lists), Windows: good.Windows}
		delete(config.Lists, name)
		if err := checkActions(actions, config); err == nil || !strings.Contains(err.Error(), "lists."+name) {
			t.Errorf("%s가 없는 설정: 오류 %v", name, err)
		}
	}
	if err := checkActions(actions, rules.Config{Lists: good.Lists}); err == nil || !strings.Contains(err.Error(), "windows.deploy_freeze") {
		t.Errorf("시간대가 없는 설정: 오류 %v", err)
	}
	for _, list := range [][]string{{}, {"198.51.100.1/24"}} {
		config := rules.Config{Lists: maps.Clone(good.Lists), Windows: good.Windows}
		config.Lists["never_block"] = list
		if err := checkActions(actions, config); err == nil || !strings.Contains(err.Error(), "never_block") {
			t.Errorf("never_block %q: 오류 %v", list, err)
		}
	}
	secret := maps.Clone(actions)
	a := secret["block_ip"]
	a.Audit.SensitiveParams = []string{"cidr"}
	secret["block_ip"] = a
	if err := checkActions(secret, good); err == nil || !strings.Contains(err.Error(), "sensitive_params") {
		t.Errorf("해시만 남길 파라미터: 오류 %v", err)
	}
}
