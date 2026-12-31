//go:build integration

package api

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"time"
)

// recorded_at은 하루 수 API가 세는 날과 같은 날이고, 제안의 상태가 바뀌어도 그대로임.
func testProposalRecordedAt(e proposalEnv) {
	read := func(id string) int64 {
		e.Helper()
		code, body := e.get(id)
		var p struct {
			RecordedAt int64 `json:"recorded_at"`
		}
		if err := json.Unmarshal([]byte(body), &p); code != http.StatusOK || err != nil {
			e.Fatalf("응답 %d %s: %v", code, body, err)
		}
		return p.RecordedAt
	}
	day := time.Now().UTC().AddDate(0, 0, -2).Truncate(24 * time.Hour)
	counted := func() string {
		e.Helper()
		return e.one("SELECT coalesce(sum(count), 0)::text FROM daily_counts($1::text::date) WHERE kind = 'proposal'", day.Format(time.DateOnly))
	}

	before := time.Now().Unix()
	if got := read(e.propose(block("203.0.113.1/32", nil), nil).ProposalID); got < before || got > time.Now().Unix() {
		e.Errorf("방금 기록한 제안의 recorded_at %d", got)
	}

	// 이력의 시각(지금)과 다른 날로 옮겨 어느 값을 주는지 봄
	for i, test := range []struct{ at, want time.Time }{
		{day, day},
		{day.Add(24*time.Hour - time.Microsecond), day.Add(24*time.Hour - time.Second)}, // 초로 내려도 그날임
	} {
		number := string(rune('2' + i))
		id := e.propose(block("203.0.113."+number+"/32", nil), nil).ProposalID
		recorded := e.one("SELECT observed_at::text FROM obj_proposal WHERE id = 'proposal:' || $1", id)
		e.equal("옮기기 전에 센 수", counted(), "0")
		e.exec("UPDATE obj_proposal SET observed_at = $2 WHERE id = 'proposal:' || $1", id, test.at)
		e.equal("옮긴 뒤에 센 수", counted(), "1")
		if got := read(id); got != test.want.Unix() {
			e.Errorf("%s에 기록한 제안의 recorded_at %d, 기대값 %d", test.at, got, test.want.Unix())
		}

		e.decide(id, `200 {"status":"approved"}`, map[string]any{"kind": "signed", "at": finished - 10})
		if got := read(id); got != test.want.Unix() {
			e.Errorf("승인된 뒤의 recorded_at %d, 기대값 %d", got, test.want.Unix())
		}
		e.execute(id, "guard", `200 {"status":"executed"}`, ran(map[string]any{"nonce": strings.Repeat("0"+number, 16), "external_ref": "edge/" + number}))
		e.equal("실행된 뒤에 센 수", counted(), "1")
		// 기록한 때도 액션 기록의 연쇄에 들어 있어 되돌림
		e.exec("UPDATE obj_proposal SET observed_at = $2::text::timestamptz WHERE id = 'proposal:' || $1", id, recorded)
	}

	if _, err := e.api.Exec(e.Context(), "UPDATE obj_proposal SET observed_at = now()"); err == nil || !strings.Contains(err.Error(), "permission denied") {
		e.Errorf("API의 역할이 기록한 때를 고침: %v", err)
	}
}
