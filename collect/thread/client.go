package thread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"ontology/collect/core"
)

const (
	apiURL   = "https://slack.com/api/"
	maxReply = 16 << 20 // 글 200개가 든 응답보다 큼
)

var errBadReply = errors.New("응답이 정한 모양이 아님")

// slackError는 ok가 false인 응답의 error. 정한 이름뿐이라 글이 섞이지 않음.
type slackError string

func (e slackError) Error() string { return "Slack 오류 " + string(e) }

// client는 봇 토큰으로 Slack의 읽기 메서드를 부름.
type client struct {
	base      string
	tokenFile string
	http      *http.Client
}

func (c *client) token() (string, error) {
	data, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return "", fmt.Errorf("토큰 파일: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if !strings.HasPrefix(token, "xoxb-") {
		return "", errors.New("토큰 파일에 봇 토큰(xoxb-)이 없음")
	}
	return token, nil
}

// pages는 마지막 쪽까지 읽어 쪽마다 visit에 넘김. 끝까지 읽지 못하면 오류.
func (c *client) pages(ctx context.Context, method string, query url.Values, visit func([]byte) error) error {
	query = maps.Clone(query)
	query.Set("limit", "200")
	for {
		data, err := c.call(ctx, method, query)
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		if err := visit(data); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		var page struct {
			HasMore  bool `json:"has_more"`
			Metadata struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if json.Unmarshal(data, &page) != nil || page.HasMore && page.Metadata.Next == "" || page.Metadata.Next != "" && page.Metadata.Next == query.Get("cursor") {
			return fmt.Errorf("%s: %w", method, errBadReply)
		}
		if page.Metadata.Next == "" {
			return nil
		}
		query.Set("cursor", page.Metadata.Next)
	}
}

func (c *client) call(ctx context.Context, method string, query url.Values) ([]byte, error) {
	token, err := c.token()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+method+"?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "ontology-collector")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("HTTP %d", resp.StatusCode)
		if resp.StatusCode == http.StatusTooManyRequests {
			seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
			return nil, &core.RetryAfterError{Wait: time.Duration(max(seconds, 1)) * time.Second, Err: err}
		}
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	if err != nil {
		return nil, err
	}
	var reply struct {
		OK    bool
		Error string
	}
	if json.Unmarshal(data, &reply) != nil || !reply.OK && reply.Error == "" {
		return nil, errBadReply
	}
	if !reply.OK {
		return nil, slackError(reply.Error)
	}
	return data, nil
}
