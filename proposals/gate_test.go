package proposals

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
)

func gateKey(t *testing.T) reqauth.Key {
	t.Helper()
	key, err := reqauth.ParseKey(strings.Repeat("0b", 32))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestGate(t *testing.T) {
	const id, good = "p-1", `{"proposal_id":"p-1","card_sha256":"ab","message":{"text":"승인 요청","blocks":[]}}`
	for name, c := range map[string]struct {
		status  int
		body    string
		refusal string
		closed  bool
		fails   bool
	}{
		"새 접수":        {status: 201, body: good},
		"다시 접수":       {status: 200, body: good},
		"내용을 거부":      {status: 422, body: `{"code":"bound_sha_unsupported"}`, refusal: "bound_sha_unsupported"},
		"모르는 액션":      {status: 422, body: `{"code":"unknown_action"}`, refusal: "unknown_action"},
		"기한 지남":       {status: 422, body: `{"code":"expired"}`, closed: true},
		"이미 끝남":       {status: 409, body: `{"code":"proposal_conflict"}`, closed: true},
		"모르는 거부 코드":   {status: 422, body: `{"code":"new_reason"}`, fails: true},
		"제안을 읽지 못함":   {status: 503, body: `{"code":"proposal_unavailable"}`, fails: true},
		"제안이 없다고 함":   {status: 404, body: `{"code":"unknown_proposal"}`, fails: true},
		"서명 거부":       {status: 401, body: `{"code":"unauthorized"}`, fails: true},
		"프록시의 응답":     {status: 502, body: `<html>`, fails: true},
		"다른 주소로 보냄":   {status: 307, fails: true},
		"다른 제안의 카드":   {status: 200, body: strings.Replace(good, "p-1", "p-2", 1), fails: true},
		"카드의 해시가 없음":  {status: 200, body: `{"proposal_id":"p-1","message":{}}`, fails: true},
		"카드가 없음":      {status: 200, body: `{"proposal_id":"p-1","card_sha256":"ab"}`, fails: true},
		"JSON이 아닌 접수": {status: 200, body: `ok`, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			key := gateKey(t)
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				body, _ := io.ReadAll(r.Body)
				caller, err := reqauth.Verify(map[string][]reqauth.Key{"ontology": {key}}, r, body, time.Now())
				if err != nil || caller != "ontology" || r.Method != http.MethodPost || r.URL.Path != "/v1/proposals" || string(body) != `{"proposal_id":"p-1"}` {
					t.Errorf("요청 %s %s %s, 호출자 %q, 오류 %v", r.Method, r.URL, body, caller, err)
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			}))
			defer server.Close()
			gate, err := NewGate(server.URL+"/", key)
			if err != nil {
				t.Fatal(err)
			}
			card, refusal, err := gate.admit(t.Context(), id)
			if refusal != c.refusal || errors.Is(err, ErrClosed) != c.closed || (err != nil) != (c.closed || c.fails) || calls != 1 {
				t.Errorf("거부 %q, 오류 %v, 부른 횟수 %d", refusal, err, calls)
			}
			if accepted := err == nil && refusal == ""; accepted != (card.SHA256 == "ab") {
				t.Errorf("카드 %+v", card)
			}
		})
	}
}

func TestGateAddress(t *testing.T) {
	for address, ok := range map[string]bool{
		"https://gate.example": true, "http://127.0.0.1:8080": true, "http://[::1]:8080": true, "http://localhost:8080": true,
		"http://gate.example": false, "http://10.0.0.1": false, "https://user:pw@gate.example": false, "https://gate.example?a=1": false,
		"gate.example": false, "": false, "ftp://127.0.0.1": false,
	} {
		if _, err := NewGate(address, gateKey(t)); (err == nil) != ok {
			t.Errorf("%q: 오류 %v", address, err)
		}
	}
}
