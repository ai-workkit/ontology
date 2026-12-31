package proposals

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"
)

const (
	gateCaller  = "ontology"
	gateTimeout = 10 * time.Second // 게이트가 접수하는 동안 GET /v1/proposals/{id}를 되부름
	maxGateBody = 256 << 10
)

// gateRefusals는 게이트가 제안의 내용만 보고 거부하는 코드. 다시 보내도 같은 답이라 거부로 기록함.
// 나머지는 이미 접수한 제안에도 올 수 있어 기록하지 않음.
var gateRefusals = []string{"invalid_proposal", "unknown_action", "bound_sha_unsupported", "card_too_large"}

// ErrClosed는 승인 게이트가 이 제안의 접수를 이미 끝냈다는 뜻(승인, 거절, 기한 지남).
var ErrClosed = errors.New("승인 게이트에서 이미 끝난 제안")

// Gate는 bot-approval의 POST /v1/proposals를 부름. 형식은 bot-approval의 docs/gate-api.md에 있음.
type Gate struct {
	url  string
	key  reqauth.Key
	http *http.Client
}

// NewGate의 base는 https. 루프백만 http를 받음.
func NewGate(base string, key reqauth.Key) (*Gate, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("승인 게이트의 주소가 사용자 정보와 질의가 없는 절대 URL이 아님")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback) {
		return nil, errors.New("승인 게이트의 주소는 https여야 함. http는 루프백만")
	}
	return &Gate{strings.TrimSuffix(base, "/") + "/v1/proposals", key, &http.Client{
		Timeout: gateTimeout,
		// 따라가면 서명한 요청이 다른 주소로 감
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

type card struct {
	ProposalID string         `json:"proposal_id"`
	SHA256     string         `json:"card_sha256"`
	Message    jsontext.Value `json:"message"` // Slack 메시지 본문
}

// admit은 커밋한 제안을 접수시킴. 게이트가 내용을 거부하면 그 코드를 돌려줌.
func (g *Gate) admit(ctx context.Context, id string) (card, string, error) {
	body, err := json.Marshal(map[string]string{"proposal_id": id})
	if err != nil {
		return card{}, "", err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, g.url, bytes.NewReader(body))
	if err != nil {
		return card{}, "", err
	}
	r.Header.Set("Content-Type", "application/json")
	reqauth.Sign(r, body, gateCaller, g.key, time.Now())
	response, err := g.http.Do(r)
	if err != nil {
		return card{}, "", fmt.Errorf("승인 게이트에 닿지 못함: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxGateBody+1))
	if err != nil {
		return card{}, "", fmt.Errorf("승인 게이트의 응답을 읽지 못함: %w", err)
	}
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusCreated {
		var c card
		if len(data) > maxGateBody || json.Unmarshal(data, &c) != nil || c.ProposalID != id || c.SHA256 == "" || c.Message.Kind() != jsontext.KindBeginObject {
			return card{}, "", errors.New("승인 게이트의 응답이 계약과 다름")
		}
		return c, "", nil
	}
	var refused struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(data, &refused) != nil {
		refused.Code = "" // 프록시의 응답일 수 있음
	}
	switch {
	case response.StatusCode == http.StatusUnprocessableEntity && slices.Contains(gateRefusals, refused.Code):
		return card{}, refused.Code, nil
	case response.StatusCode == http.StatusConflict, response.StatusCode == http.StatusUnprocessableEntity && refused.Code == "expired":
		return card{}, "", ErrClosed
	}
	return card{}, "", fmt.Errorf("승인 게이트의 응답 %d %q", response.StatusCode, refused.Code)
}
