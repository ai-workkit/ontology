// Package thread는 Slack 스레드를 Thread 객체로 읽는 수집기. 글의 내용과 쓴 사람은 남기지 않음.
// 규칙은 docs/design/collect-slack.md에 있음.
package thread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"ontology/collect/core"
)

var (
	teamShape    = regexp.MustCompile(`^T[A-Z0-9]{1,31}$`)
	channelShape = regexp.MustCompile(`^[CG][A-Z0-9]{1,31}$`) // D로 시작하는 1:1 대화는 받지 않음
	tsShape      = regexp.MustCompile(`^([0-9]{10})\.([0-9]{6})$`)
	idShape      = regexp.MustCompile(`^thread:([CG][A-Z0-9]{1,31})/([0-9]{10}\.[0-9]{6})$`)
)

// Source는 core.Source의 구현. 워크스페이스 하나의 방만 다룸.
type Source struct {
	team   string
	client *client
}

// New의 team은 워크스페이스 ID. tokenFile은 봇 토큰 파일이고 부를 때마다 읽음.
func New(team, tokenFile string) (*Source, error) {
	if !teamShape.MatchString(team) {
		return nil, fmt.Errorf("워크스페이스 ID %q가 T로 시작하는 ID가 아님", team)
	}
	c := &client{base: apiURL, tokenFile: tokenFile, http: &http.Client{Timeout: 25 * time.Second}}
	if _, err := c.token(); err != nil {
		return nil, err
	}
	return &Source{team, c}, nil
}

func (s *Source) Name() string { return "slack" }

// message는 이벤트에서 읽는 자리. 글과 쓴 사람은 읽지 않음.
type message struct {
	Type        string
	Subtype     string
	Channel     string
	ChannelType string `json:"channel_type"`
	TS          string
	ThreadTS    string `json:"thread_ts"`
	BotID       string `json:"bot_id"`
	DeletedTS   string `json:"deleted_ts"`
	Previous    struct {
		ThreadTS string `json:"thread_ts"`
	} `json:"previous_message"`
}

// Refs는 방에 올라온 글이 속한 스레드. 답이 없는 첫 글도 스레드로 봄.
func (s *Source) Refs(e core.Event) ([]core.Ref, error) {
	if e.Source != "slack" || e.Tenant != s.team {
		return nil, nil
	}
	var body struct{ Event message }
	if json.Unmarshal(e.Body, &body) != nil {
		return nil, errors.New("이벤트를 읽지 못함")
	}
	m := body.Event
	if m.Type != "message" || m.ChannelType != "channel" && m.ChannelType != "group" {
		return nil, nil
	}
	ts := m.TS
	switch m.Subtype {
	case "", "file_share", "me_message", "thread_broadcast", "bot_message":
		if m.ThreadTS == "" && (m.BotID != "" || m.Subtype == "bot_message") {
			return nil, nil // 봇이 방에 올린 글. 사람이 답하면 그때 스레드가 됨
		}
		if m.ThreadTS != "" {
			ts = m.ThreadTS
		}
	case "message_deleted":
		if ts = m.DeletedTS; m.Previous.ThreadTS != "" {
			ts = m.Previous.ThreadTS
		}
	default:
		return nil, nil
	}
	ref := core.Ref{Type: "Thread", ID: "thread:" + m.Channel + "/" + ts}
	if !idShape.MatchString(ref.ID) {
		return nil, errors.New("이벤트의 방이나 시각이 정한 모양이 아님")
	}
	return []core.Ref{ref}, nil
}

// Fetch는 스레드를 끝까지 읽어 시각과 답이 있는지만 남김.
func (s *Source) Fetch(ctx context.Context, ref core.Ref) (core.Snapshot, error) {
	id := idShape.FindStringSubmatch(ref.ID)
	if id == nil {
		return core.Snapshot{}, fmt.Errorf("%w: 스레드의 ID가 아님", core.ErrInvalid)
	}
	channel, root := id[1], id[2]
	// user는 처음 쓴 사람과 견주는 데만 씀
	type post struct {
		TS    string
		User  string
		BotID string `json:"bot_id"`
	}
	var first *post
	last, answered := root, false
	var bots []string
	err := s.client.pages(ctx, "conversations.replies", url.Values{"channel": {channel}, "ts": {root}}, func(data []byte) error {
		var page struct{ Messages []post }
		if json.Unmarshal(data, &page) != nil {
			return errBadReply
		}
		for _, p := range page.Messages {
			if !tsShape.MatchString(p.TS) {
				return errBadReply
			}
			if p.TS == root { // 쪽마다 첫 글이 다시 옴
				first = &p
				continue
			}
			if first == nil {
				return errBadReply
			}
			last = max(last, p.TS)
			if p.BotID != "" {
				if !slices.Contains(bots, p.TS) {
					bots = append(bots, p.TS)
				}
			} else if p.User != first.User {
				answered = true
			}
		}
		return nil
	})
	var refused slackError
	if errors.As(err, &refused) {
		switch refused {
		case "thread_not_found", "message_not_found":
			return core.Snapshot{}, fmt.Errorf("%w: %w", core.ErrGone, err)
		case "channel_not_found", "not_in_channel":
			// 봇이 방에서 빠진 것과 다른 워크스페이스의 토큰을 구분할 수 없어 지우지 않음
			return core.Snapshot{}, fmt.Errorf("%w: %w", core.ErrInvalid, err)
		}
	}
	if err != nil {
		return core.Snapshot{}, err
	}
	if first == nil {
		return core.Snapshot{}, errBadReply
	}
	started := timeOf(root)
	return core.Snapshot{
		System: "slack",
		// Slack은 스레드가 바뀐 시각을 주지 않음. 버전을 고정해 나중에 읽은 쪽이 이기게 함. 마지막 글의 시각을 쓰면 그 글을 지운 뒤의 상태가 옛것이 됨
		Version:  started,
		Markings: []string{"channel:" + channel},
		Properties: map[string]any{
			"channel_id": channel, "thread_ts": root, "started_at": started, "last_at": timeOf(last),
			"answered": answered, "bot_replies": len(bots),
		},
	}, nil
}

// timeOf는 tsShape에 맞는 Slack의 시각.
func timeOf(ts string) time.Time {
	seconds, micros, _ := strings.Cut(ts, ".")
	s, _ := strconv.ParseInt(seconds, 10, 64)
	us, _ := strconv.ParseInt(micros, 10, 64)
	return time.Unix(s, us*1000).UTC()
}
