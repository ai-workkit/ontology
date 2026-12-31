package proposals

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ai-workkit/bot-approval/signature"

	"ontology/defs"
	"ontology/rules"
)

// 승인 문서 v2의 상한. bot-approval의 docs/approval-v2.md에 있음.
const (
	maxReasonBytes   = 4096
	maxIDBytes       = 1024
	maxAttachments   = 8
	maxApproverBytes = 128
	maxEvidence      = 100
	safeInt          = 1<<53 - 1
)

var (
	shaValue       = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	attachmentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	traceParent    = regexp.MustCompile(`^00-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}$`)
)

// Request는 봇이 낸 제안 하나. 앞의 넷은 bot-runtime의 ProposedAction과 같음.
type Request struct {
	Action       string         `json:"action"`
	Params       map[string]any `json:"params"`
	Reason       string         `json:"reason"`
	EvidenceRefs []string       `json:"evidence_refs"`
	Attachments  []Attachment   `json:"attachments"`
}

// Attachment의 바이트는 검사와 해시에만 쓰고 저장하지 않음.
type Attachment struct {
	Name    string `json:"name"`
	Content []byte `json:"content"`
}

// InvalidError는 부르는 쪽이 고쳐야 하는 요청. 제안으로 기록하지 않음.
type InvalidError struct{ Reason string }

func (e *InvalidError) Error() string { return "제안을 받을 수 없음: " + e.Reason }

func invalid(format string, args ...any) error { return &InvalidError{fmt.Sprintf(format, args...)} }

// draft는 정의에 맞는 것을 확인한 제안.
type draft struct {
	action      defs.Action
	params      map[string]any // 규칙이 읽는 모양
	ordered     signature.Params
	target      string
	reason      string
	evidence    []string
	refs        []string // 파라미터와 근거에 적은 객체 ID
	files       map[string][]byte
	attachments []signature.Attachment
}

func newDraft(action defs.Action, set defs.Set, config rules.Config, r Request) (draft, error) {
	d := draft{action: action, params: map[string]any{}, ordered: signature.Params{}, reason: r.Reason, evidence: slices.Clone(r.EvidenceRefs),
		files: map[string][]byte{}, attachments: []signature.Attachment{}}
	if r.Reason == "" || len(r.Reason) > maxReasonBytes || !isText(r.Reason) {
		return draft{}, invalid("reason은 1~%d바이트이고 줄바꿈과 탭 말고는 제어 문자가 없어야 함", maxReasonBytes)
	}
	if len(r.EvidenceRefs) > maxEvidence || repeats(r.EvidenceRefs) {
		return draft{}, invalid("evidence_refs는 겹치지 않게 %d개까지임", maxEvidence)
	}
	for _, id := range r.EvidenceRefs {
		if !isID(id) || set.TypeOf(id) == "" {
			return draft{}, invalid("evidence_refs에 객체 ID가 아닌 값이 있음")
		}
	}
	if len(r.Attachments) > maxAttachments {
		return draft{}, invalid("첨부는 %d개까지임", maxAttachments)
	}
	for _, a := range r.Attachments {
		if _, twice := d.files[a.Name]; twice || !attachmentName.MatchString(a.Name) || len(a.Content) == 0 {
			return draft{}, invalid("첨부의 이름이 틀렸거나 겹치거나 내용이 비어 있음")
		}
		sum := sha256.Sum256(a.Content)
		d.files[a.Name] = a.Content
		d.attachments = append(d.attachments, signature.Attachment{Name: a.Name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(a.Content))})
	}
	used := map[string]bool{}
	for _, p := range action.Parameters {
		given, ok := r.Params[p.Name]
		if !ok {
			if p.Required {
				return draft{}, invalid("파라미터 %s가 없음", p.Name)
			}
			continue
		}
		value, problem := d.value(p, set, config, given)
		if problem != "" {
			return draft{}, invalid("파라미터 %s: %s", p.Name, problem)
		}
		d.params[p.Name] = value
		switch v := value.(type) {
		case string:
			d.ordered = append(d.ordered, signature.StringParam(p.Name, v))
			if p.Type == "object_ref" {
				d.refs = append(d.refs, v)
			}
			if p.Type == "attachment" {
				used[v] = true
			}
		case int64:
			d.ordered = append(d.ordered, signature.IntParam(p.Name, v))
		case []string:
			d.ordered = append(d.ordered, signature.ListParam(p.Name, v...))
		}
	}
	if len(d.params) != len(r.Params) {
		return draft{}, invalid("%s에 없는 파라미터가 있음", action.ID)
	}
	if len(used) != len(d.files) {
		return draft{}, invalid("어느 파라미터도 가리키지 않는 첨부가 있음")
	}
	d.target = d.params[action.Target.Param].(string)
	d.refs = append(d.refs, d.evidence...)
	slices.Sort(d.refs)
	d.refs = slices.Compact(d.refs)
	return d, d.fits()
}

// value는 파라미터 하나의 값을 규칙이 읽는 모양으로 바꿈. 틀리면 이유를 돌려줌.
// 값 규칙은 docs/design/tasks/on-action-schema.md 「파라미터」에 있음.
func (d draft) value(p defs.Parameter, set defs.Set, config rules.Config, given any) (any, string) {
	switch p.Type {
	case "int", "duration":
		lowest := p.Min
		if p.Type == "duration" {
			lowest = 1
		}
		n, ok := given.(float64)
		if !ok || n != math.Trunc(n) || math.Abs(n) > safeInt || int64(n) < lowest || int64(n) > p.Max {
			return nil, fmt.Sprintf("%d 이상 %d 이하의 정수가 아님", lowest, p.Max)
		}
		return int64(n), ""
	case "string_list":
		items, ok := given.([]any)
		if !ok || len(items) == 0 || int64(len(items)) > p.MaxItems {
			return nil, fmt.Sprintf("1~%d개의 문자열 목록이 아님", p.MaxItems)
		}
		list := make([]string, len(items))
		for i, item := range items {
			s, ok := item.(string)
			if !ok || s == "" || int64(len(s)) > p.MaxItemBytes || hasControl(s) {
				return nil, fmt.Sprintf("항목은 1~%d바이트이고 제어 문자가 없어야 함", p.MaxItemBytes)
			}
			if p.ValuesFrom != "" && !slices.Contains(config.Lists[configName(p.ValuesFrom)], s) {
				return nil, "허용 목록에 없는 항목이 있음"
			}
			list[i] = s
		}
		if repeats(list) {
			return nil, "겹친 항목이 있음"
		}
		return list, ""
	}
	s, ok := given.(string)
	if !ok || s == "" {
		return nil, "빈 값이 아닌 문자열이어야 함"
	}
	switch p.Type {
	case "string":
		if int64(len(s)) > p.MaxBytes || hasControl(s) {
			return nil, fmt.Sprintf("%d바이트까지이고 제어 문자가 없어야 함", p.MaxBytes)
		}
	case "markdown":
		if int64(len(s)) > p.MaxBytes || !isText(s) {
			return nil, fmt.Sprintf("%d바이트까지이고 줄바꿈과 탭 말고는 제어 문자가 없어야 함", p.MaxBytes)
		}
	case "enum":
		values := p.Values
		if p.ValuesFrom != "" {
			values = config.Lists[configName(p.ValuesFrom)]
		}
		if !slices.Contains(values, s) {
			return nil, "허용 목록에 없는 값임"
		}
	case "cidr":
		cidr, err := rules.ParseCIDR(s)
		if err != nil || cidr.String() != s { // 표기가 여럿이면 같은 대역의 대상이 달라짐
			return nil, "호스트 비트가 0인 표준 표기의 대역이 아님"
		}
	case "sha":
		if !shaValue.MatchString(s) {
			return nil, "소문자 16진 40자나 64자가 아님"
		}
	case "object_ref":
		if !isID(s) || !slices.Contains(p.ObjectTypes, set.TypeOf(s)) {
			return nil, strings.Join(p.ObjectTypes, ", ") + "의 객체 ID가 아님"
		}
	case "attachment":
		data, ok := d.files[s]
		if !ok || int64(len(data)) > p.MaxBytes {
			return nil, fmt.Sprintf("함께 보낸 %d바이트 이하 첨부의 이름이 아님", p.MaxBytes)
		}
	default:
		return nil, "모르는 타입임: " + p.Type
	}
	return s, ""
}

// fits는 가장 긴 승인자로 채운 승인 문서가 봉투의 상한에 드는지 봄. 넘으면 승인한 뒤에 서명이 실패함.
func (d draft) fits() error {
	filler := strings.Repeat("0", 64)
	payload := signature.Payload{
		ProposalID: strings.Repeat("0", 34), Action: d.action.ID, Target: d.target, Reason: d.reason, BoundSHA: filler,
		ApprovedAt: safeInt, ExpiresAt: safeInt, Nonce: filler[:32], TraceParent: strings.Repeat("0", 55), ActionTypeVersion: d.action.Version,
		Params: d.ordered, Attachments: d.attachments, CardTemplate: signature.CardTemplate, CardSHA256: filler,
	}
	for range max(d.action.Submission.Approvals, 1) {
		payload.Approvers = append(payload.Approvers, strings.Repeat("0", maxApproverBytes))
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	const around = 256 // 판, key_id 64자, 서명 86자와 JSON의 이름
	if size := (len(data)*4+2)/3 + around; size > signature.MaxEnvelopeBytes {
		return invalid("승인 문서가 %d바이트를 넘음. 파라미터나 reason을 줄여야 함", signature.MaxEnvelopeBytes)
	}
	return nil
}

// id는 같은 실행이 같은 내용을 다시 보내면 같은 값임. 승인 문서와 바깥 시스템의 표식에 들어감.
func (d draft) id(bot, trace string) (string, error) {
	data, err := json.Marshal([]any{bot, trace, d.action.ID, d.ordered, d.reason, d.evidence, d.attachments})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "p-" + hex.EncodeToString(sum[:16]), nil
}

func hasControl(s string) bool {
	return !utf8.ValidString(s) || strings.IndexFunc(s, unicode.IsControl) >= 0
}

// isText는 줄바꿈과 탭 말고 제어 문자가 없는 글.
func isText(s string) bool {
	return !hasControl(strings.NewReplacer("\n", "", "\r", "", "\t", "").Replace(s))
}

func isID(s string) bool { return s != "" && len(s) <= maxIDBytes && !hasControl(s) }
