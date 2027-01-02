//go:build integration

package api

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/ai-workkit/bot-approval/signature"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"ontology/actionlog"
	"ontology/authz"
	"ontology/defs"
	"ontology/internal/pgtest"
	"ontology/proposals"
	"ontology/rules"
)

const (
	trace       = "0af7651916cd43dd8448eb211c80319c"
	traceparent = "00-" + trace + "-b7ad6b7169203331-01"
	gateKeyByte = "0b"
)

// gate는 접수할 때 제안을 되읽는 승인 게이트. bot-approval의 internal/proposalapi와 같은 규칙으로 읽음.
type gate struct {
	mu     sync.Mutex
	status int // 0이면 접수함
	code   string
	read   []gateProposal
}

type gateProposal struct {
	ProposalID        *string                  `json:"proposal_id"`
	ActionType        *string                  `json:"action_type"`
	ActionTypeVersion *string                  `json:"action_type_version"`
	Target            *string                  `json:"target"`
	Params            *signature.Params        `json:"params"`
	Attachments       *[]*signature.Attachment `json:"attachments"`
	Reason            *string                  `json:"reason"`
	BoundSHA          *string                  `json:"bound_sha"`
	RequestedBy       *string                  `json:"requested_by"`
	OnBehalfOf        *string                  `json:"on_behalf_of"`
	ExpiresAt         *int64                   `json:"expires_at"`
	TraceParent       *string                  `json:"traceparent"`
	RecordedAt        *int64                   `json:"recorded_at"`
}

type proposalEnv struct {
	env
	gate  *gate
	reads http.Handler
	key   botKey
	send  http.Handler
	// record는 승인과 실행의 기록을 받는 처리기
	record http.Handler
	// versions는 액션마다 지금 정의의 버전
	versions map[string]string
	actions  map[string]defs.Action
	config   rules.Config
	// meters는 기록하는 쪽의 지표
	meters sdkmetric.Reader
}

func TestProposalsPostgres(t *testing.T) {
	pgtest.Deploy(t)
	api, admin := connect(t, "ontology_api"), connect(t, "")
	roles := read(t, "../authz/testdata/roles.json", authz.ReadConfig)
	config := read(t, "../proposals/testdata/config.json", proposals.ReadConfig)
	set := definitions(t)
	schema, err := os.ReadFile("../schema/action_type.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	validator, err := defs.NewValidator(schema)
	if err != nil {
		t.Fatal(err)
	}
	actions, err := validator.LoadActions(os.DirFS(".."), set)
	if err != nil {
		t.Fatal(err)
	}
	key := readBotKey(t)
	for name, test := range map[string]func(proposalEnv){
		"접수":          testProposalAccepted,
		"검증_규칙의_거부":   testProposalRefused,
		"보이지_않는_객체":   testProposalHidden,
		"상한":          testProposalLimits,
		"겹친_요청":       testProposalConcurrent,
		"게이트의_거부":     testProposalGateRefusal,
		"게이트의_장애":     testProposalGateDown,
		"리뷰의_커밋":      testProposalBoundSHA,
		"승인_뒤의_실행":    testProposalAfterApproval,
		"읽을_수_없는_상태":  testProposalReadable,
		"정의에_없는_제안자":  testProposalProposer,
		"예약_실행":       testProposalSchedule,
		"못_쓰는_접속":     testProposalUnprotected,
		"승인의_기록":      testRecordDecisions,
		"거절의_기록":      testRecordRejection,
		"거절의_이유":      testRecordRefusal,
		"거절_이유_세기":    testCountRefusals,
		"제안의_상태":      testProposalStatus,
		"제안을_기록한_때":   testProposalRecordedAt,
		"서명_직전_확인":    testSignCheck,
		"서명_직전의_커밋":   testSignCheckCommit,
		"서명_직전의_신선도":  testSignCheckStale,
		"확인할_수_없는_서명": testSignCheckUnavailable,
		"실행의_기록":      testRecordExecution,
		"실패한_실행":      testRecordFailure,
		"편집_고치기":      testRecordUpdate,
		"편집_음소거":      testRecordMute,
		"받지_않는_실행":    testRecordRefused,
		"편집이_실패한_실행":  testRecordEditFails,
		"정의가_바뀐_실행":   testRecordActionChanged,
		"리뷰의_기록":      testReviewOrigin,
		"바뀐_근거":       testEvidenceChanged,
		"볼_수_없는_근거":   testEvidenceHidden,
		"큰_근거":        testEvidenceSize,
		"지난_제안":       testPastDecisions,
		"못_보는_지난_제안":  testPastHidden,
		"처리_중인_엔드포인트": testEndpointInProgress,
		"기록의_링크":      testRecordLinks,
		"볼_수_없는_링크":   testLinksHidden,
	} {
		t.Run(name, func(t *testing.T) {
			e := proposalEnv{env: env{t, api, admin, authz.NewDecider(api, roles)}, gate: &gate{}, key: key, actions: actions, config: config}
			// 액션 기록은 지울 수 없게 막혀 있어 트리거를 끄고 비움
			e.exec(`DO $$ DECLARE t regclass; BEGIN
				FOR t IN SELECT oid FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'p') AND NOT relispartition
					AND (relname ~ '^(obj|link)_' OR relname IN ('repo_access', 'proposal_event', 'action_ref', 'action_log'))
				LOOP EXECUTE format('TRUNCATE %s', t); END LOOP;
				UPDATE action_log_head SET seq = 0, hash = decode(repeat('00', 32), 'hex'); END $$`)
			e.person("person:1")
			e.exec("UPDATE obj_person SET slack_user_id = 'U1' WHERE id = 'person:1'")
			e.object("alert", "alert:1", "{}", `{"rule": "LoginFailures", "severity": "ticket"}`)

			mux := http.NewServeMux()
			log := slog.New(slog.NewTextHandler(t.Output(), nil))
			mux.Handle("GET /v1/proposals/{id}", Proposal(api, e.decider, set, queryKeys(t), log))
			mux.Handle("GET /v1/proposals/{id}/status", ProposalStatus(api, recordKeys(t), log))
			mux.Handle("GET /v1/proposals/{id}/sign-check", SignCheck(proposals.NewSignChecker(api, set, actions, config), queryKeys(t), log))
			e.reads = mux
			server := httptest.NewServer(http.HandlerFunc(e.admit))
			t.Cleanup(server.Close)
			client, err := proposals.NewGate(server.URL, testKey(t, gateKeyByte))
			if err != nil {
				t.Fatal(err)
			}
			bots, err := authz.NewBots(e.decider, key.public, []string{"slack:T1"})
			if err != nil {
				t.Fatal(err)
			}
			submitter, err := proposals.NewSubmitter(bots, api, set, actions, config, client)
			if err != nil {
				t.Fatal(err)
			}
			e.send = SubmitProposal(submitter, log)
			records := http.NewServeMux()
			reader := sdkmetric.NewManualReader()
			recorder, err := proposals.NewRecorder(api, set, actions, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
			if err != nil {
				t.Fatal(err)
			}
			e.meters = reader
			records.Handle("POST /v1/proposals/{id}/decisions", Decide(recorder, recordKeys(t), log))
			records.Handle("POST /v1/proposals/{id}/executions", Execute(recorder, recordKeys(t), log))
			e.record = records
			e.versions = map[string]string{}
			for id, action := range actions {
				e.versions[id] = action.Version
			}
			test(e)
			e.verifyLog()
		})
	}
}

// botKey는 RFC에 실린 시험 키.
type botKey struct {
	kid     string
	public  []byte
	private *ecdsa.PrivateKey
}

func readBotKey(t *testing.T) botKey {
	t.Helper()
	var vectors struct {
		Keys []struct {
			KID        string `json:"kid"`
			PublicKey  string `json:"public_key"`
			PrivateKey string `json:"private_key"`
		} `json:"keys"`
	}
	data, err := os.ReadFile("../authz/testdata/wltoken.vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	der, err := base64.StdEncoding.DecodeString(vectors.Keys[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		t.Fatal(err)
	}
	return botKey{vectors.Keys[0].KID, []byte(vectors.Keys[0].PublicKey), private.(*ecdsa.PrivateKey)}
}

// token은 person:1이 ops-board에 요청한 실행의 토큰. claims는 바꿀 값이고 nil은 그 claim을 뺌.
func (k botKey) token(t *testing.T, claims map[string]any) string {
	t.Helper()
	now := time.Now()
	all := jwt.MapClaims{"iss": "bot-runtime", "aud": []string{"ontology"}, "sub": "bot:ops-board", "iat": now.Unix(), "exp": now.Unix() + 120,
		"jti": "EXAMPLEEXAMPLEEXAMPLEEXAMP", "bot_version": "0123456789abcdef", "trace_id": trace, "trigger": "human",
		"on_behalf_of": "slack:T1/U1", "act_chain": []string{"slack:T1/U1", "bot:ops-board"}, "owner": "ops", "data_scope": "internal"}
	maps.Copy(all, claims)
	maps.DeleteFunc(all, func(_ string, v any) bool { return v == nil })
	token := jwt.NewWithClaims(jwt.SigningMethodES256, all)
	token.Header["typ"], token.Header["kid"] = "wltoken.v1+jwt", k.kid
	signed, err := token.SignedString(k.private)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func read[T any](t *testing.T, path string, parse func(io.Reader) (T, error)) T {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	value, err := parse(f)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func (e proposalEnv) admit(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	caller, err := reqauth.Verify(map[string][]reqauth.Key{"ontology": {testKey(e.T, gateKeyByte)}}, r, body, time.Now())
	var ask struct {
		ProposalID string `json:"proposal_id"`
	}
	if err != nil || caller != "ontology" || json.Unmarshal(body, &ask) != nil {
		e.Errorf("게이트가 받은 요청 %s, 호출자 %q, 오류 %v", body, caller, err)
	}
	e.gate.mu.Lock()
	defer e.gate.mu.Unlock()
	if e.gate.status != 0 {
		reply(w, e.gate.status, map[string]string{"code": e.gate.code})
		return
	}
	status, data := e.get(ask.ProposalID)
	var p gateProposal
	if err := json.Unmarshal([]byte(data), &p); status != 200 || err != nil {
		e.Errorf("게이트가 읽은 제안 %d %s: %v", status, data, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if p.ProposalID == nil || *p.ProposalID != ask.ProposalID || p.ActionType == nil || p.ActionTypeVersion == nil || p.Target == nil || p.Params == nil || p.Attachments == nil ||
		p.Reason == nil || p.BoundSHA == nil || p.RequestedBy == nil || p.OnBehalfOf == nil || p.ExpiresAt == nil || p.TraceParent == nil || p.RecordedAt == nil {
		e.Errorf("빠진 필드나 null이 있음: %s", data)
	}
	e.gate.read = append(e.gate.read, p)
	reply(w, http.StatusCreated, map[string]any{"proposal_id": ask.ProposalID, "card_sha256": strings.Repeat("a", 64), "message": map[string]any{"text": "승인 요청"}})
}

func (e proposalEnv) get(id string) (int, string) {
	r := httptest.NewRequest(http.MethodGet, "/v1/proposals/"+id, nil)
	reqauth.Sign(r, nil, proposalReader, testKey(e.T, "0d"), time.Now())
	w := httptest.NewRecorder()
	e.reads.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

type proposalAnswer struct {
	status     int
	ProposalID string         `json:"proposal_id"`
	Status     string         `json:"status"`
	ExpiresAt  int64          `json:"expires_at"`
	Card       string         `json:"card_sha256"`
	Message    map[string]any `json:"message"`
	Code       string         `json:"code"`
	Refusal    string         `json:"refusal"`
	Reason     string         `json:"reason"`
}

// propose는 person:1이 ops-board에 요청한 실행의 제안. claims는 토큰에서 바꿀 값.
func (e proposalEnv) propose(request map[string]any, claims map[string]any) proposalAnswer {
	e.Helper()
	token := map[string]any{"scope": "propose", "actions": []string{"block_ip", "create_issue", "post_review_comment", "close_issue"}}
	maps.Copy(token, claims)
	signed := e.key.token(e.T, token)
	body, err := json.Marshal(request)
	if err != nil {
		e.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/proposals", bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+signed)
	r.Header.Set("traceparent", traceparent)
	w := httptest.NewRecorder()
	e.send.ServeHTTP(w, r)
	a := proposalAnswer{status: w.Code}
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		e.Fatalf("응답 %d %s: %v", w.Code, w.Body, err)
	}
	return a
}

// block은 cidr의 차단 제안. change의 nil은 그 필드를 뺌.
func block(cidr string, change map[string]any) map[string]any {
	request := map[string]any{"action": "block_ip", "reason": "로그인 실패 " + cidr, "evidence_refs": []string{"alert:1"},
		"params": map[string]any{"cidr": cidr, "ttl": 3600, "gateway": "edge", "evidence": "alert:1"}}
	maps.Copy(request, change)
	return request
}

func (e proposalEnv) one(sql string, args ...any) string {
	e.Helper()
	var value string
	if err := e.admin.QueryRow(e.Context(), sql, args...).Scan(&value); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
	return value
}

func (e proposalEnv) count(sql string, want string, args ...any) {
	e.Helper()
	if got := e.one("SELECT count(*)::text FROM "+sql, args...); got != want {
		e.Errorf("%s: %s, 기대값 %s", sql, got, want)
	}
}

func (e proposalEnv) want(what string, a proposalAnswer, status int, refusal string) {
	e.Helper()
	if a.status != status || a.Refusal != refusal {
		e.Errorf("%s: 응답 %+v, 기대값 %d %q", what, a, status, refusal)
	}
}

// verifyLog는 기록이 모두 연쇄에 있고 상태가 사건과 맞는지 봄.
func (e proposalEnv) verifyLog() {
	e.Helper()
	conn, err := e.admin.Acquire(e.Context())
	if err != nil {
		e.Fatal(err)
	}
	defer conn.Release()
	report, err := actionlog.Verify(e.Context(), conn.Conn(), actionlog.Point{}, nil, true)
	if err != nil || len(report.Breaks) > 0 {
		e.Errorf("연쇄의 어긋남 %+v, 오류 %v", report.Breaks, err)
	}
}

func testProposalAccepted(e proposalEnv) {
	e.repo("repo:closed", "private", "person:1")
	e.object("finding", "finding:1", "{repo:closed,security}", `{}`)
	e.exec("UPDATE obj_alert SET markings = '{team:sec}' WHERE id = 'alert:1'")
	e.object("team", "team:sec", "{}", `{}`)
	e.link("member_of", "person:1", "team:sec")
	request := block("203.0.113.0/24", nil)
	first := e.propose(request, nil)
	if first.status != 200 || first.Status != "pending" || first.Card != strings.Repeat("a", 64) || first.Message["text"] != "승인 요청" {
		e.Fatalf("응답 %+v", first)
	}
	if left := first.ExpiresAt - time.Now().Unix(); left < 1790 || left > 1800 {
		e.Errorf("기한이 %d초 뒤", left)
	}
	p := e.gate.read[0]
	params, err := json.Marshal(p.Params)
	if want := `{"cidr":"203.0.113.0/24","ttl":3600,"gateway":"edge","evidence":"alert:1"}`; err != nil || string(params) != want {
		e.Errorf("승인자가 볼 params %s, 오류 %v", params, err)
	}
	if got, want := []any{*p.ActionType, len(*p.ActionTypeVersion), *p.Target, len(*p.Attachments), *p.Reason, *p.BoundSHA, *p.RequestedBy, *p.OnBehalfOf, *p.ExpiresAt, *p.TraceParent},
		[]any{"block_ip", 16, "203.0.113.0/24", 0, "로그인 실패 203.0.113.0/24", "", "bot:ops-board", "person:1", first.ExpiresAt, traceparent}; !slices.Equal(got, want) {
		e.Errorf("제안 %v, 기대값 %v", got, want)
	}
	if got, want := e.one("SELECT concat_ws(' ', status, run, markings, evidence_refs) FROM obj_proposal WHERE id = $1", "proposal:"+first.ProposalID),
		"pending bot_run:"+trace+" {team:sec} {alert:1}"; got != want {
		e.Errorf("기록 %q, 기대값 %q", got, want)
	}
	if got, want := e.one("SELECT string_agg(to_id, ' ') FROM link_proposed_in WHERE from_id = $1", "proposal:"+first.ProposalID), "bot_run:"+trace; got != want {
		e.Errorf("proposed_in %q", got)
	}
	e.count("link_proposal_targets", "0") // 아직 없는 IpBlock

	again := e.propose(request, nil)
	if again.status != 200 || again.ProposalID != first.ProposalID || again.ExpiresAt != first.ExpiresAt || again.Card != first.Card {
		e.Errorf("다시 보낸 응답 %+v", again)
	}
	e.count("obj_proposal", "1")
}

func testProposalRefused(e proposalEnv) {
	e.object("ip_block", "ip_block:1", "{security}", `{"cidr": "203.0.113.0/24", "expires_at": "2126-12-20T00:00:00Z"}`)
	request := block("203.0.113.0/24", nil)
	a := e.propose(request, nil) // 요청자는 security 표지를 못 보지만 규칙은 봄
	e.want("겹치는 차단", a, 422, "validation:no_active_overlap")
	if a.Code != "proposal_refused" || a.Reason != "이미 차단 중인 대역과 겹침" {
		e.Errorf("응답 %+v", a)
	}
	if got := e.one("SELECT concat_ws(' ', p.status, v.status, v.refusal, v.actor) FROM obj_proposal p JOIN proposal_event v ON v.proposal = p.id WHERE p.id = $1", "proposal:"+a.ProposalID); got !=
		"refused refused validation:no_active_overlap svc:ontology" {
		e.Errorf("기록 %q", got)
	}
	again := e.propose(request, nil)
	e.want("다시 보낸 제안", again, 422, "validation:no_active_overlap")
	if again.ProposalID != a.ProposalID {
		e.Errorf("다른 제안 %s", again.ProposalID)
	}
	e.want("사설 대역", e.propose(block("10.0.0.0/24", nil), nil), 422, "validation:public_only")
	e.want("차단 금지 목록", e.propose(block("198.51.100.0/25", nil), nil), 422, "validation:not_allowlisted")
	e.count("proposal_event", "3")
	if len(e.gate.read) != 0 {
		e.Errorf("거부한 제안을 접수시킴: %d개", len(e.gate.read))
	}
	if status, body := e.get(a.ProposalID); status != 404 {
		e.Errorf("거부한 제안을 돌려줌: %d %s", status, body)
	}
}

func testProposalHidden(e proposalEnv) {
	e.repo("repo:closed", "private")
	e.object("pull_request", "pr:closed#1", "{repo:closed}", `{}`)
	e.object("alert", "alert:gone", "{}", `{"deleted_at": "2026-12-20T00:00:00Z"}`)
	e.object("alert", "alert:secret", "{security}", `{}`)
	for name, request := range map[string]map[string]any{
		"볼 수 없는 근거":   block("203.0.113.0/24", map[string]any{"evidence_refs": []string{"pr:closed#1"}}),
		"없는 근거":       block("203.0.113.0/24", map[string]any{"evidence_refs": []string{"alert:nothing"}}),
		"지운 근거":       block("203.0.113.0/24", map[string]any{"evidence_refs": []string{"alert:gone"}}),
		"볼 수 없는 파라미터": block("203.0.113.0/24", map[string]any{"params": map[string]any{"cidr": "203.0.113.0/24", "ttl": 3600, "gateway": "edge", "evidence": "alert:secret"}}),
	} {
		if a := e.propose(request, nil); a.status != 400 || !strings.HasPrefix(a.Reason, "없거나 볼 수 없는 객체가 있음") {
			e.Errorf("%s: 응답 %+v", name, a)
		}
	}
	e.count("obj_proposal", "0")
}

func testProposalLimits(e proposalEnv) {
	first := e.propose(block("203.0.113.0/24", nil), nil)
	e.want("첫 제안", first, 200, "")
	other := func(reason string) map[string]any { return block("203.0.113.0/24", map[string]any{"reason": reason}) }
	e.want("같은 대상의 둘째 제안", e.propose(other("둘째"), nil), 422, "limit:per_target_open_proposals")
	e.want("다른 대상", e.propose(block("203.0.113.0/25", nil), nil), 200, "")
	e.exec("ALTER TABLE obj_proposal DISABLE TRIGGER USER")
	e.exec("UPDATE obj_proposal SET expires_at = now() - interval '1 second' WHERE id = $1", "proposal:"+first.ProposalID)
	e.want("앞 제안의 기한이 지남", e.propose(other("셋째"), nil), 200, "")
	e.exec("DELETE FROM obj_proposal")
	e.exec("DELETE FROM proposal_event")
	e.exec(`INSERT INTO obj_proposal (id, source_system, source_version, observed_at, markings, action_type, target_ref, status, expires_at)
		SELECT 'proposal:old' || i, 'action', '1', now() - i * interval '1 second', '{}', 'block_ip', 'x' || i, 'executed', now() FROM generate_series(1, 49) i`)
	e.exec(`INSERT INTO obj_proposal (id, source_system, source_version, observed_at, markings, action_type, target_ref, status, expires_at) VALUES
		('proposal:yesterday', 'action', '1', now() - interval '25 hours', '{}', 'block_ip', 'y', 'executed', now()),
		('proposal:refused', 'action', '1', now(), '{}', 'block_ip', 'y', 'refused', now()),
		('proposal:other', 'action', '1', now(), '{}', 'create_issue', 'y', 'executed', now())`)
	e.want("하루의 50번째", e.propose(other("넷째"), nil), 200, "")
	e.want("하루의 51번째", e.propose(block("203.0.112.0/24", nil), nil), 422, "limit:per_day")
	e.exec("ALTER TABLE obj_proposal ENABLE TRIGGER USER")
	// 손으로 넣은 기록은 연쇄에 없음
	e.exec("TRUNCATE obj_proposal, obj_proposal_history, proposal_event, action_ref, action_log")
	e.exec("UPDATE action_log_head SET seq = 0, hash = decode(repeat('00', 32), 'hex')")
}

// 서로를 못 본 채 상한을 함께 통과하면 안 됨.
func testProposalConcurrent(e proposalEnv) {
	const n = 5
	answers := make([]proposalAnswer, n)
	var wait sync.WaitGroup
	for i := range n {
		wait.Go(func() {
			answers[i] = e.propose(block("203.0.113.0/24", map[string]any{"reason": fmt.Sprintf("이유 %d", i)}), nil)
		})
	}
	wait.Wait()
	accepted := 0
	for _, a := range answers {
		if a.status == 200 {
			accepted++
		} else {
			e.want("늦은 제안", a, 422, "limit:per_target_open_proposals")
		}
	}
	if accepted != 1 {
		e.Errorf("%d개를 접수함", accepted)
	}
	same := make([]proposalAnswer, n)
	for i := range n {
		wait.Go(func() { same[i] = e.propose(block("203.0.112.0/24", nil), nil) })
	}
	wait.Wait()
	for _, a := range same {
		if a.status != 200 || a.ProposalID != same[0].ProposalID {
			e.Errorf("같은 내용의 응답 %+v", a)
		}
	}
	e.count("obj_proposal WHERE target_ref = '203.0.112.0/24'", "1")
}

func testProposalGateRefusal(e proposalEnv) {
	e.gate.status, e.gate.code = 422, "unknown_action"
	a := e.propose(block("203.0.113.0/24", nil), nil)
	e.want("게이트의 거부", a, 422, "gate:unknown_action")
	e.gate.status = 0
	e.want("다시 보낸 제안", e.propose(block("203.0.113.0/24", nil), nil), 422, "gate:unknown_action")
	if got := e.one("SELECT status FROM obj_proposal WHERE id = $1", "proposal:"+a.ProposalID); got != "refused" {
		e.Errorf("상태 %q", got)
	}
}

func testProposalGateDown(e proposalEnv) {
	e.gate.status, e.gate.code = 503, "store_unavailable"
	if a := e.propose(block("203.0.113.0/24", nil), nil); a.status != 503 || a.Code != "proposal_unavailable" {
		e.Errorf("응답 %+v", a)
	}
	e.count("obj_proposal WHERE status = 'pending'", "1")
	e.gate.status = 0
	e.want("다시 보낸 제안", e.propose(block("203.0.113.0/24", nil), nil), 200, "")
	e.gate.status, e.gate.code = 409, "proposal_conflict"
	if a := e.propose(block("203.0.113.0/24", nil), nil); a.status != 409 || a.Code != "proposal_closed" {
		e.Errorf("게이트에서 끝난 제안의 응답 %+v", a)
	}
	e.count("obj_proposal WHERE status = 'pending'", "1") // 승인됐을 수 있어 거부로 적지 않음
	e.count("proposal_event", "0")
}

func testProposalBoundSHA(e proposalEnv) {
	head := strings.Repeat("a", 40)
	e.repo("repo:1", "public")
	e.object("pull_request", "pr:1#2", "{}", fmt.Sprintf(`{"head_sha": %q, "changed_paths": ["a.go"]}`, head))
	e.link("pr_in", "pr:1#2", "repo:1")
	e.object("bot_run", "bot_run:"+trace, "{}", `{}`)
	e.link("run_on", "bot_run:"+trace, "pr:1#2")
	comments := []map[string]string{{"name": "c.json", "content": base64.StdEncoding.EncodeToString([]byte(`[{"path": "a.go", "line": 1, "body": "b"}]`))}}
	a := e.propose(map[string]any{"action": "post_review_comment", "reason": "리뷰", "attachments": comments,
		"params": map[string]any{"pr": "pr:1#2", "head_sha": head, "comments": "c.json", "summary": "요약"}},
		map[string]any{"sub": "bot:review-bot", "act_chain": []string{"slack:T1/U1", "bot:review-bot"}})
	e.want("리뷰", a, 200, "")
	if len(e.gate.read) != 1 {
		e.Fatal("게이트가 읽지 않음")
	}
	p := e.gate.read[0]
	if *p.BoundSHA != head || len(*p.Attachments) != 1 || (*p.Attachments)[0].Name != "c.json" || len((*p.Attachments)[0].SHA256) != 64 || (*p.Attachments)[0].Size != 42 {
		e.Errorf("묶은 커밋 %q, 첨부 %+v", *p.BoundSHA, (*p.Attachments)[0])
	}
	if got := e.one("SELECT to_id FROM link_proposal_targets WHERE from_id = $1", "proposal:"+a.ProposalID); got != "pr:1#2" {
		e.Errorf("proposal_targets %q", got)
	}
}

func testProposalAfterApproval(e proposalEnv) {
	first := e.propose(block("203.0.113.0/24", nil), nil)
	after := map[string]any{"approval_id": first.ProposalID}
	next := block("203.0.112.0/24", nil)
	if a := e.propose(next, after); a.status != 403 {
		e.Errorf("승인되지 않은 제안의 실행: 응답 %+v", a)
	}
	e.exec("INSERT INTO proposal_event (id, proposal, status, actor, occurred_at) VALUES ('proposal_event:1', $1, 'approved', 'svc:approval', now())", "proposal:"+first.ProposalID)
	if a := e.propose(next, map[string]any{"approval_id": "p-other"}); a.status != 403 {
		e.Errorf("모르는 제안의 실행: 응답 %+v", a)
	}
	e.want("승인된 제안의 실행", e.propose(next, after), 200, "")
	if a := e.propose(block("203.0.113.0/24", nil), nil); a.status != 200 || a.Status != "approved" || a.Card != "" {
		e.Errorf("승인된 뒤 다시 보낸 제안 %+v", a)
	}
	if status, body := e.get(first.ProposalID); status != 200 {
		e.Errorf("승인된 제안 %d %s", status, body)
	}
}

func testProposalReadable(e proposalEnv) {
	first := e.propose(block("203.0.113.0/24", nil), nil)
	if status, body := e.get("p-nothing"); status != 404 || body != `{"code":"unknown_proposal"}` {
		e.Errorf("없는 제안 %d %s", status, body)
	}
	e.exec("INSERT INTO proposal_event (id, proposal, status, actor, occurred_at) VALUES ('proposal_event:1', $1, 'rejected', 'svc:approval', now())", "proposal:"+first.ProposalID)
	if status, body := e.get(first.ProposalID); status != 404 {
		e.Errorf("거절된 제안 %d %s", status, body)
	}
}

func testProposalProposer(e proposalEnv) {
	other := map[string]any{"sub": "bot:review-bot", "act_chain": []string{"slack:T1/U1", "bot:review-bot"}}
	if a := e.propose(block("203.0.113.0/24", nil), other); a.status != 403 {
		e.Errorf("proposers에 없는 봇 %+v", a)
	}
	if a := e.propose(block("203.0.113.0/24", nil), map[string]any{"actions": []string{"create_issue"}}); a.status != 403 {
		e.Errorf("토큰에 없는 액션 %+v", a)
	}
	if a := e.propose(block("203.0.113.0/24", nil), map[string]any{"on_behalf_of": "slack:T1/U9", "act_chain": []string{"slack:T1/U9", "bot:ops-board"}}); a.status != 403 {
		e.Errorf("모르는 요청자 %+v", a)
	}
	if a := e.propose(block("203.0.113.0/24", nil), map[string]any{"trace_id": strings.Repeat("a", 32)}); a.status != 400 {
		e.Errorf("다른 실행의 traceparent %+v", a)
	}
	if a := e.propose(map[string]any{"action": "close_issue", "reason": "r", "params": map[string]any{"issue": "issue:1"}}, nil); a.status != 403 {
		e.Errorf("사람만 제안하는 액션 %+v", a)
	}
	e.count("obj_proposal", "0")
}

func testProposalSchedule(e proposalEnv) {
	e.object("team", "team:ops", "{}", `{}`)
	a := e.propose(block("203.0.113.0/24", nil), map[string]any{"trigger": "schedule", "on_behalf_of": nil, "act_chain": []string{"bot:ops-board"}})
	e.want("예약 실행", a, 200, "")
	if got := *e.gate.read[0].OnBehalfOf; got != "" {
		e.Errorf("요청자 %q", got)
	}
}

func testProposalUnprotected(e proposalEnv) {
	if _, err := proposals.Read(e.Context(), e.admin, "p-1"); err == nil || !strings.Contains(err.Error(), authz.ErrUnprotected.Error()) {
		e.Errorf("행 보안이 없는 접속: 오류 %v", err)
	}
	var row string
	if err := e.api.QueryRow(e.Context(), "SELECT id FROM obj_proposal").Scan(&row); err != pgx.ErrNoRows {
		e.Errorf("주체 없이 읽음: %q, %v", row, err)
	}
}
