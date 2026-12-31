package ops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ai-workkit/ops-board/alert"

	"ontology/collect/core"
)

// OpsBoard는 ops-board의 알림 저장소(SQLite 파일)의 어댑터. 읽기만 함.
// 알림마다 객체가 둘임. <지문>은 그 알림의 마지막 발생, <지문>/<발생 번호>는 발생 하나.
type OpsBoard struct {
	path     string
	security matcher
}

// NewOpsBoard의 security는 security 표지를 붙일 알림의 매처(라벨=값). 라벨은 ops-board의 alert.Labels.
func NewOpsBoard(path, security string) (*OpsBoard, error) {
	m, err := parseMatcher(security)
	if err != nil {
		return nil, err
	}
	return &OpsBoard{path, m}, nil
}

// OpsBoardAlerts는 ops-board 알림의 재대조. 이벤트가 없어 이벤트 수집기에는 넣지 않음.
func OpsBoardAlerts(tool Tool) *Source {
	return &Source{name: "alert", system: "ops-board", kind: "Alert", prefix: "alert:", open: "resolved_at", window: recent, tool: tool}
}

func (*OpsBoard) Changed(core.Event) ([]string, error) { return nil, nil }

// Get은 저장소에 없는 알림을 core.ErrGone으로 답하지 않음. ops-board는 발생을 지우지 않으므로 다른 파일을 읽은 것임.
func (b *OpsBoard) Get(ctx context.Context, key string) (core.Snapshot, error) {
	all, err := b.List(ctx, time.Time{})
	if err != nil {
		return core.Snapshot{}, err
	}
	snap, ok := all[key]
	if !ok {
		return core.Snapshot{}, errors.New("ops-board의 알림 저장소에 없음. 저장소가 바뀌었는지 확인해야 함")
	}
	return snap, nil
}

func (b *OpsBoard) List(ctx context.Context, since time.Time) (_ map[string]core.Snapshot, err error) {
	store, err := alert.OpenReadOnly(ctx, b.path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	occurrences, err := store.Occurrences(ctx, since, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		return nil, err
	}
	votes, err := store.Votes(ctx)
	if err != nil {
		return nil, err
	}
	reactions := map[string]map[string]int{} // 표를 낸 사람은 옮기지 않음
	for _, v := range votes {
		key := occurrenceKey(v.Fingerprint, v.Number)
		if reactions[key] == nil {
			reactions[key] = map[string]int{alert.VoteNeeded: 0, alert.VoteNotNeeded: 0}
		}
		reactions[key][v.Value]++
	}
	all := make(map[string]core.Snapshot, 2*len(occurrences))
	for _, o := range occurrences { // 울린 순서라 지문의 자리에는 마지막 발생이 남음
		key := occurrenceKey(o.Fingerprint, o.Number)
		snap := b.snapshot(o, reactions[key])
		all[key], all[o.Fingerprint] = snap, snap
	}
	return all, nil
}

func occurrenceKey(fingerprint string, number int) string {
	return fmt.Sprintf("%s/%d", fingerprint, number)
}

func (b *OpsBoard) snapshot(o alert.Occurrence, reactions map[string]int) core.Snapshot {
	snap := Alert{Fingerprint: o.Fingerprint, Rule: o.RuleID, Severity: string(o.Severity), FiredAt: o.FiredAt, Service: o.Service,
		Markings: b.security.markings(alert.Labels(o))}.Snapshot()
	snap.System = "ops-board"
	snap.Version = slices.MaxFunc([]time.Time{o.FiredAt, o.EscalatedAt, o.ResolvedAt}, time.Time.Compare)
	if !o.ResolvedAt.IsZero() {
		snap.Properties["resolved_at"] = o.ResolvedAt
	}
	snap.Properties["reactions"], snap.Properties["noise_votes"] = nil, reactions[alert.VoteNotNeeded]
	if reactions != nil {
		snap.Properties["reactions"] = reactions
	}
	return snap
}
