package thread

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"ontology/collect/core"
	"ontology/defs"
)

const (
	secret = "비밀 계약 이야기" // 가짜 Slack의 모든 글에 듦. 어디에도 남으면 안 됨
	root   = "1800000000.000100"
	room   = "C0ROOM"
	token  = "xoxb-test"
)

// fakeSlack은 봇이 읽는 메서드 셋을 흉내 냄. 쪽은 항목 두 개.
type fakeSlack struct {
	*testing.T
	threads map[string][]map[string]any // <방>/<첫 글의 시각>
	members map[string][]string
	fail    map[string]func(w http.ResponseWriter, cursor string) bool // 메서드마다 정한 응답. 참이면 답한 것
	calls   []string
}

func newSlack(t *testing.T) (*fakeSlack, *Source) {
	t.Helper()
	f := &fakeSlack{T: t, threads: map[string][]map[string]any{}, members: map[string][]string{}, fail: map[string]func(http.ResponseWriter, string) bool{}}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := New("T1", file)
	if err != nil {
		t.Fatal(err)
	}
	s.client.base = server.URL + "/"
	return f, s
}

func (f *fakeSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method, q := strings.TrimPrefix(r.URL.Path, "/"), r.URL.Query()
	f.calls = append(f.calls, method)
	if len(f.calls) > 200 { // 끝나지 않는 쪽 넘김을 테스트의 기한까지 기다리지 않음
		f.Errorf("%s를 너무 많이 부름", method)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+token || strings.Contains(r.URL.String(), token) {
		f.Errorf("요청 %s %s, 인증 %q", r.Method, r.URL, r.Header.Get("Authorization"))
	}
	if answer := f.fail[method]; answer != nil && answer(w, q.Get("cursor")) {
		return
	}
	switch method {
	case "conversations.replies":
		posts, ok := f.threads[q.Get("channel")+"/"+q.Get("ts")]
		if !ok {
			send(w, map[string]any{"ok": false, "error": "thread_not_found"})
			return
		}
		page(w, "messages", posts[1:], q.Get("cursor"), posts[0]) // 쪽마다 첫 글이 다시 옴
	case "users.conversations":
		if q.Get("types") != "public_channel,private_channel" {
			f.Errorf("방의 종류 %q", q.Get("types"))
		}
		var rooms []map[string]any
		for _, id := range slices.Sorted(maps.Keys(f.members)) {
			rooms = append(rooms, map[string]any{"id": id, "name": secret})
		}
		page(w, "channels", rooms, q.Get("cursor"))
	case "conversations.members":
		page(w, "members", f.members[q.Get("channel")], q.Get("cursor"))
	default:
		f.Errorf("모르는 메서드 %s", method)
	}
}

func send(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func page[T any](w http.ResponseWriter, name string, items []T, cursor string, always ...T) {
	at, _ := strconv.Atoi(cursor)
	end := min(at+2, len(items))
	next := ""
	if end < len(items) {
		next = strconv.Itoa(end)
	}
	send(w, map[string]any{"ok": true, name: append(append([]T{}, always...), items[at:end]...), "has_more": next != "", "response_metadata": map[string]any{"next_cursor": next}})
}

func post(ts, user string) map[string]any {
	return map[string]any{"type": "message", "ts": ts, "user": user, "text": secret, "thread_ts": root}
}

func bot(ts string) map[string]any {
	p := post(ts, "U0BOT")
	p["bot_id"] = "B1"
	return p
}

func event(change map[string]any) core.Event {
	message := map[string]any{"type": "message", "channel": room, "channel_type": "channel", "ts": root, "user": "U1", "text": secret}
	maps.Copy(message, change)
	body, _ := json.Marshal(map[string]any{"type": "event_callback", "team_id": "T1", "event": message})
	return core.Event{Source: "slack", Tenant: "T1", Type: "message", Body: body}
}

func TestRefs(t *testing.T) {
	_, s := newSlack(t)
	const reply = "1800000100.000200"
	other := event(nil)
	other.Tenant = "T2"
	github := event(nil)
	github.Source = "github"
	for name, c := range map[string]struct {
		event core.Event
		want  string
	}{
		"첫 글":           {event(nil), root},
		"비공개 방":         {event(map[string]any{"channel_type": "group"}), root},
		"답":             {event(map[string]any{"ts": reply, "thread_ts": root}), root},
		"방에도 보낸 답":      {event(map[string]any{"ts": reply, "thread_ts": root, "subtype": "thread_broadcast"}), root},
		"파일을 붙인 글":      {event(map[string]any{"subtype": "file_share"}), root},
		"봇의 답":          {event(map[string]any{"ts": reply, "thread_ts": root, "bot_id": "B1"}), root},
		"봇의 첫 글":        {event(map[string]any{"bot_id": "B1"}), ""},
		"옛 봇의 첫 글":      {event(map[string]any{"subtype": "bot_message"}), ""},
		"답을 지움":         {event(map[string]any{"ts": "1800000200.000300", "subtype": "message_deleted", "deleted_ts": reply, "previous_message": map[string]any{"thread_ts": root, "text": secret}}), root},
		"답이 없는 첫 글을 지움": {event(map[string]any{"ts": "1800000200.000300", "subtype": "message_deleted", "deleted_ts": root}), root},
		"고침":            {event(map[string]any{"subtype": "message_changed"}), ""},
		"들어옴":           {event(map[string]any{"subtype": "channel_join"}), ""},
		"1:1 대화":        {event(map[string]any{"channel": "D1", "channel_type": "im"}), ""},
		"여럿의 대화":        {event(map[string]any{"channel": "G1", "channel_type": "mpim"}), ""},
		"다른 이벤트":        {event(map[string]any{"type": "reaction_added"}), ""},
		"다른 워크스페이스":     {other, ""},
		"다른 출처":         {github, ""},
	} {
		var want []core.Ref
		if c.want != "" {
			want = []core.Ref{{Type: "Thread", ID: "thread:" + room + "/" + c.want}}
		}
		if got, err := s.Refs(c.event); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v, %v. 기대값 %v", name, got, err, want)
		}
	}
	for name, e := range map[string]core.Event{
		"깨진 본문":  {Source: "slack", Tenant: "T1", Body: json.RawMessage(`{"event": "` + secret + `"}`)},
		"방의 모양":  event(map[string]any{"channel": secret}),
		"시각의 모양": event(map[string]any{"ts": secret}),
	} {
		if got, err := s.Refs(e); err == nil || got != nil || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

func TestFetch(t *testing.T) {
	f, s := newSlack(t)
	ref := core.Ref{Type: "Thread", ID: "thread:" + room + "/" + root}
	at := func(ts string) time.Time { return timeOf(ts) }
	if got := at(root); !got.Equal(time.Unix(1800000000, 100000)) {
		t.Fatalf("시각 %v", got)
	}
	const r1, r2, r3, r4 = "1800000100.000000", "1800000200.000000", "1800000300.000000", "1800000400.000000"
	for name, c := range map[string]struct {
		posts    []map[string]any
		last     string
		answered bool
		bots     int
	}{
		"답이 없음":       {[]map[string]any{post(root, "U1")}, root, false, 0},
		"쓴 사람만 이어 씀":  {[]map[string]any{post(root, "U1"), post(r1, "U1")}, r1, false, 0},
		"봇만 답함":       {[]map[string]any{post(root, "U1"), bot(r1), bot(r2)}, r2, false, 2},
		"둘째 쪽에서 답함":   {[]map[string]any{post(root, "U1"), post(r1, "U1"), bot(r2), post(r3, "U2"), bot(r4)}, r4, true, 2},
		"봇의 글에 사람이 답": {[]map[string]any{bot(root), post(r1, "U1")}, r1, true, 0},
	} {
		f.threads[room+"/"+root] = c.posts
		got, err := s.Fetch(t.Context(), ref)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := map[string]any{"channel_id": room, "thread_ts": root, "started_at": at(root), "last_at": at(c.last), "answered": c.answered, "bot_replies": c.bots}
		if !maps.Equal(got.Properties, want) || !slices.Equal(got.Markings, []string{"channel:" + room}) || got.System != "slack" || !got.Version.Equal(at(root)) || len(got.Links) != 0 {
			t.Errorf("%s: %+v\n기대값 %v", name, got, want)
		}
		if text := fmt.Sprintf("%+v", got); strings.Contains(text, secret) || strings.Contains(text, "U1") {
			t.Errorf("%s: 글이나 쓴 사람이 남음 %s", name, text)
		}
	}
}

func TestFetch_Refused(t *testing.T) {
	f, s := newSlack(t)
	f.threads[room+"/"+root] = []map[string]any{post(root, "U1"), post("1800000100.000000", "U1"), post("1800000200.000000", "U1"), post("1800000300.000000", "U2")}
	ref := core.Ref{Type: "Thread", ID: "thread:" + room + "/" + root}
	fails := func(code string) func(http.ResponseWriter, string) bool {
		return func(w http.ResponseWriter, _ string) bool {
			send(w, map[string]any{"ok": false, "error": code})
			return true
		}
	}
	raw := func(status int, body string) func(http.ResponseWriter, string) bool {
		return func(w http.ResponseWriter, _ string) bool {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return true
		}
	}
	onSecond := func(answer func(http.ResponseWriter, string) bool) func(http.ResponseWriter, string) bool {
		return func(w http.ResponseWriter, cursor string) bool { return cursor != "" && answer(w, cursor) }
	}
	for name, c := range map[string]struct {
		answer        func(http.ResponseWriter, string) bool
		gone, invalid bool
		wait          time.Duration
	}{
		"지워진 스레드":      {answer: fails("thread_not_found"), gone: true},
		"봇이 방에 없음":     {answer: fails("not_in_channel"), invalid: true},
		"모르는 방":        {answer: fails("channel_not_found"), invalid: true},
		"토큰이 회수됨":      {answer: fails("token_revoked")},
		"속도 제한":        {answer: raw(429, secret), wait: 7 * time.Second},
		"서버 오류":        {answer: raw(503, secret)},
		"깨진 응답":        {answer: raw(200, secret)},
		"이유 없는 실패":     {answer: raw(200, `{"ok":false}`)},
		"첫 글이 없음":      {answer: raw(200, `{"ok":true,"messages":[]}`)},
		"다른 글이 먼저":     {answer: raw(200, `{"ok":true,"messages":[{"ts":"1800000100.000000"}]}`)},
		"모양이 다른 시각":    {answer: raw(200, `{"ok":true,"messages":[{"ts":"`+secret+`"}]}`)},
		"다음 쪽을 알 수 없음": {answer: raw(200, `{"ok":true,"messages":[{"ts":"`+root+`"}],"has_more":true}`)},
		"둘째 쪽의 오류":     {answer: onSecond(raw(503, secret))},
		"같은 쪽이 되풀이됨":   {answer: onSecond(raw(200, `{"ok":true,"messages":[{"ts":"`+root+`"}],"response_metadata":{"next_cursor":"2"}}`))},
	} {
		f.fail["conversations.replies"] = c.answer
		got, err := s.Fetch(t.Context(), ref)
		var later *core.RetryAfterError
		wait := time.Duration(0)
		if errors.As(err, &later) {
			wait = later.Wait
		}
		if err == nil || got.Properties != nil || errors.Is(err, core.ErrGone) != c.gone || errors.Is(err, core.ErrInvalid) != c.invalid || wait != c.wait {
			t.Errorf("%s: %+v, %v", name, got, err)
		} else if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), token) {
			t.Errorf("%s: 오류에 글이나 토큰이 있음 %v", name, err)
		}
	}
	calls := len(f.calls)
	for _, id := range []string{"thread:D1/" + root, "thread:" + room, "thread:" + room + "/1", "doc:1"} {
		if _, err := s.Fetch(t.Context(), core.Ref{Type: "Thread", ID: id}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if len(f.calls) != calls {
		t.Error("틀린 ID로 Slack을 부름")
	}
}

func TestNew_RejectsBadSetup(t *testing.T) {
	file := func(text string) string {
		name := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	for name, c := range map[string][2]string{
		"워크스페이스가 없음": {"", file(token)},
		"방의 ID":      {"C1", file(token)},
		"파일이 없음":     {"T1", filepath.Join(t.TempDir(), "none")},
		"사용자의 토큰":    {"T1", file("xoxp-user-secret")},
		"빈 파일":       {"T1", file("")},
	} {
		if s, err := New(c[0], c[1]); err == nil || s != nil || strings.Contains(err.Error(), "user-secret") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// 수집기는 정의가 맡긴 속성을 빠짐없이 쓰고 다른 것은 쓰지 않음.
func TestSnapshot_MatchesDefinitions(t *testing.T) {
	schema, err := os.ReadFile("../../schema/ontology.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := defs.NewValidator(schema)
	if err != nil {
		t.Fatal(err)
	}
	set, err := v.LoadSet(os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	f, s := newSlack(t)
	f.threads[room+"/"+root] = []map[string]any{post(root, "U1")}
	snap, err := s.Fetch(t.Context(), core.Ref{Type: "Thread", ID: "thread:" + room + "/" + root})
	if err != nil {
		t.Fatal(err)
	}
	common := []string{"id", "source_system", "source_version", "observed_at", "deleted_at", "markings"}
	var props []string
	for name, p := range set.Objects["Thread"].Properties {
		if p.Writer == defs.Writer("source:"+s.Name()) && !slices.Contains(common, name) {
			props = append(props, name)
		}
	}
	slices.Sort(props)
	written := slices.Sorted(maps.Keys(snap.Properties))
	if missing := slices.DeleteFunc(slices.Clone(props), func(p string) bool { return slices.Contains(written, p) }); !slices.Equal(missing, []string{"resolved"}) || len(written) != len(props)-1 {
		t.Errorf("쓰는 속성 %v, 정의 %v", written, props) // resolved는 채울 출처가 아직 없음
	}
}
