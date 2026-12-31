package thread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"ontology/collect/access"
	"ontology/collect/core"
)

// AccessID는 방의 구성원 목록을 맞추는 예약의 이름.
const AccessID = "sync-channels"

// readFor는 Slack을 읽는 기한. access의 한 번의 시도(25분)보다 짧음.
const readFor = 20 * time.Minute

// Report는 실행 한 번의 결과. Temporal 기록에 남으므로 수만 둠.
type Report struct {
	Channels int // 봇이 들어 있는 방
	Failed   int // 목록을 바꾸지 못한 방. 저장된 목록이 그대로 남음
	Unlinked int // Person과 이어지지 않은 계정. 방마다 세고 봇도 듦
}

// SyncAccess는 봇이 들어 있는 방마다 구성원의 목록을 한 번 맞춤. 방 하나의 실패는 Report에 세고, 방의 목록을 읽지 못하면 오류.
func (s *Source) SyncAccess(ctx context.Context, db core.DB, log *slog.Logger) (Report, error) {
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	channels, err := access.Retry(ctx, func() ([]string, error) { return s.channels(ctx) })
	if err != nil {
		return Report{}, fmt.Errorf("방의 목록: %w", err)
	}
	report := Report{Channels: len(channels)}
	for _, channel := range channels {
		unlinked, err := s.replace(ctx, db, channel)
		if err != nil {
			report.Failed++
			log.Error("방의 구성원 목록을 바꾸지 못함", "channel", channel, "error", err)
		}
		report.Unlinked += unlinked
	}
	log.Info("방의 구성원 목록을 맞춤", "channels", report.Channels, "failed", report.Failed, "unlinked", report.Unlinked)
	if report.Failed > 0 {
		log.Error("경보 channels: 구성원 목록을 맞추지 못한 방이 있음", "failed", report.Failed)
	}
	return report, nil
}

// replace는 방 하나의 목록을 끝까지 읽었을 때만 바꾸고, Person과 이어지지 않은 계정의 수를 돌려줌.
func (s *Source) replace(ctx context.Context, db core.DB, channel string) (unlinked int, err error) {
	var at time.Time // 부르기 전에 잰 시각. 응답이 늦어도 그 사이에 저장된 새 목록을 덮지 않음
	users, err := access.Retry(ctx, func() ([]string, error) {
		if at, err = core.NewStore(db).Now(ctx); err != nil {
			return nil, err
		}
		return s.members(ctx, channel)
	})
	if err != nil {
		return 0, err
	}
	var linked *int
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE ontology_sync_slack"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT save_channel_access($1, $2, $3)", "channel:"+channel, users, at).Scan(&linked)
	})
	if err != nil || linked == nil { // linked가 nil이면 더 늦게 읽은 목록이 이미 있음
		return 0, err
	}
	return len(users) - *linked, nil
}

// channels는 봇이 들어 있는 방 전부. 끝까지 읽지 못하면 nil과 오류.
func (s *Source) channels(ctx context.Context) ([]string, error) {
	var ids []string
	err := s.client.pages(ctx, "users.conversations", url.Values{"types": {"public_channel,private_channel"}}, func(data []byte) error {
		var page struct{ Channels []struct{ ID string } }
		if json.Unmarshal(data, &page) != nil || page.Channels == nil {
			return errBadReply
		}
		for _, c := range page.Channels {
			if !channelShape.MatchString(c.ID) {
				return errBadReply
			}
			ids = append(ids, c.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// members는 방에 들어 있는 계정 전부. 끝까지 읽지 못하면 nil과 오류.
func (s *Source) members(ctx context.Context, channel string) ([]string, error) {
	var users []string
	err := s.client.pages(ctx, "conversations.members", url.Values{"channel": {channel}}, func(data []byte) error {
		var page struct{ Members []string }
		if json.Unmarshal(data, &page) != nil || page.Members == nil {
			return errBadReply
		}
		users = append(users, page.Members...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(users) == 0 { // 봇이 들어 있는 방이라 비어 있을 수 없음
		return nil, errors.New("구성원 목록이 비어 있음")
	}
	return users, nil
}
