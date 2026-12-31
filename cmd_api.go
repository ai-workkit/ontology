package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ai-workkit/bot-approval/reqauth"

	"ontology/cond"
	"ontology/defs"
)

const (
	apiCaller  = "ontology-ui" // 자유 질의를 받는 호출자는 이것뿐이다
	apiTimeout = 40 * time.Second
	apiLimit   = 10_000 // API가 한 질의에 돌려주는 객체의 상한. 넘으면 API가 오류로 답하므로 쪽을 넘기지 않는다
)

//go:embed types links
var definitionFiles embed.FS

// commonProperties는 정의가 모든 유형에 더하는 속성이다. API가 properties에 넣지 않는다.
var commonProperties = []string{"id", "source_system", "source_version", "observed_at", "deleted_at", "markings"}

// apiStore는 온톨로지의 질의 API(docs/design/query.md)를 저널처럼 읽는다.
type apiStore struct {
	url, subject, zone string
	key                reqauth.Key
	client             *http.Client
	schema             Schema
	now                time.Time
}

// openAPI는 -api로 읽을 곳이다. 저널에만 있는 명령과 플래그를 거부한다.
func openAPI(global *flag.FlagSet, address string, now time.Time) (*apiStore, error) {
	if command := global.Arg(0); command != "list" && command != "count" {
		return nil, errors.New("-api는 list와 count에만 씁니다")
	}
	var others []string
	global.Visit(func(f *flag.Flag) {
		if slices.Contains([]string{"s", "d", "C", "sum", "stat"}, f.Name) {
			others = append(others, "-"+f.Name)
		}
	})
	if len(others) > 0 {
		return nil, fmt.Errorf("-api와 함께 쓸 수 없습니다 (%s)", strings.Join(others, ", "))
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("-api에는 사용자 정보와 질의가 없는 절대 URL을 적습니다")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback) {
		return nil, errors.New("-api의 주소는 https여야 합니다. http는 루프백만 됩니다")
	}
	subject := os.Getenv("ONTOLOGY_SUBJECT")
	if !strings.HasPrefix(subject, "person:") {
		return nil, errors.New("ONTOLOGY_SUBJECT에 묻는 사람을 person:<ID>로 적습니다")
	}
	data, err := os.ReadFile(os.Getenv("ONTOLOGY_API_KEY_FILE"))
	if err != nil {
		return nil, fmt.Errorf("ONTOLOGY_API_KEY_FILE: %w", err)
	}
	key, err := reqauth.ParseKey(string(data))
	if err != nil {
		return nil, fmt.Errorf("ONTOLOGY_API_KEY_FILE: %w", err)
	}
	zone, err := localZone()
	if err != nil {
		return nil, err
	}
	schema, err := apiSchema()
	if err != nil {
		return nil, err
	}
	return &apiStore{
		url: strings.TrimSuffix(address, "/") + "/v1/query", subject: subject, zone: zone, key: key, schema: schema, now: now,
		client: &http.Client{
			Timeout: apiTimeout,
			// 따라가면 서명한 요청이 다른 주소로 간다
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// localZone은 이 기계의 시간대의 IANA 이름이다. API는 이름만 받는다.
func localZone() (string, error) {
	if name := time.Local.String(); name != "Local" {
		return name, nil
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(target, "zoneinfo/"); ok {
			return name, nil
		}
	}
	return "", errors.New("이 기계의 시간대 이름을 알 수 없습니다. TZ=Asia/Seoul처럼 적습니다")
}

// apiSchema는 빌드할 때의 types/를 저널의 스키마와 같은 모양으로 바꾼 것이다. 속성은 이름 순서다.
func apiSchema() (Schema, error) {
	v, err := defs.NewValidator(definitionSchema)
	if err != nil {
		return Schema{}, err
	}
	set, err := v.LoadSet(definitionFiles)
	if err != nil {
		return Schema{}, err
	}
	schema := Schema{Objects: map[string]Object{}}
	for typ, d := range set.Objects {
		if d.Deprecated {
			continue
		}
		o := Object{Key: "id"}
		for _, name := range slices.Sorted(maps.Keys(d.Properties)) {
			p := d.Properties[name]
			if p.Deprecated || slices.Contains(commonProperties, name) {
				continue
			}
			o.Properties = append(o.Properties, name)
			switch {
			case p.List:
			case p.Type == "timestamp":
				o.Times = append(o.Times, name)
			case p.Type == "int" || p.Type == "float":
				o.Numbers = append(o.Numbers, name)
			}
		}
		schema.Objects[typ] = o
	}
	return schema, nil
}

// apiQuery는 POST /v1/query의 본문이다.
type apiQuery struct {
	Subject  string   `json:"subject"`
	Type     string   `json:"type"`
	Where    []string `json:"where"`
	Count    []string `json:"count,omitempty"`
	Limit    int      `json:"limit,omitzero"`
	TimeZone string   `json:"time_zone"`
}

func (a *apiStore) ask(q apiQuery, answer any) error {
	q.Subject, q.TimeZone = a.subject, a.zone
	if q.Where == nil {
		q.Where = []string{}
	}
	body, err := json.Marshal(q)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, a.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	reqauth.Sign(r, body, apiCaller, a.key, time.Now())
	response, err := a.client.Do(r)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }() // 읽기 오류는 json이 돌려준다
	if response.StatusCode == http.StatusOK {
		if err := json.UnmarshalRead(response.Body, answer); err != nil {
			return fmt.Errorf("질의 API의 응답을 읽을 수 없습니다: %w", err)
		}
		return nil
	}
	var refused struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	if err := json.UnmarshalRead(response.Body, &refused); err != nil {
		return fmt.Errorf("질의 API가 %d로 답했습니다", response.StatusCode)
	}
	return fmt.Errorf("질의 API가 %d %s로 답했습니다: %s", response.StatusCode, refused.Code, refused.Reason)
}

func (a *apiStore) object(typ string) (Object, error) {
	return (&Store{schema: a.schema}).object(typ)
}

// List는 저널의 List처럼 조건에 맞는 객체를 key의 순서로 돌려준다.
func (a *apiStore) List(typ string, conditions ...string) ([]Instance, error) {
	o, err := a.object(typ)
	if err != nil {
		return nil, err
	}
	var page struct {
		Objects []struct {
			ID         string                    `json:"id"`
			Properties map[string]jsontext.Value `json:"properties"`
		} `json:"objects"`
		Next string `json:"next"`
	}
	if err := a.ask(apiQuery{Type: typ, Where: conditions, Limit: apiLimit}, &page); err != nil {
		return nil, err
	}
	if page.Next != "" {
		return nil, fmt.Errorf("질의 API가 객체를 %d개보다 적게 나눠 보냈습니다", apiLimit)
	}
	items := make([]Instance, len(page.Objects))
	for i, object := range page.Objects {
		items[i] = Instance{Key: object.ID, Values: make([]string, len(o.Properties))}
		for j, name := range o.Properties {
			value, ok := object.Properties[name]
			if !ok {
				return nil, fmt.Errorf("질의 API의 응답에 %s의 %s가 없습니다. 이 명령과 서버의 정의가 다릅니다", typ, name)
			}
			if items[i].Values[j], err = printed(value, slices.Contains(o.Times, name)); err != nil {
				return nil, fmt.Errorf("%s %s의 %s: %w", typ, object.ID, name, err)
			}
		}
	}
	return items, nil
}

// Measure는 저널의 Count와 같은 결과다. 수는 API가 세고, 0인 묶음과 순서는 Counted가 채운다. stat은 openAPI가 거부해 늘 비어 있다.
func (a *apiStore) Measure(typ, columns, _ string, conditions ...string) (Counted, error) {
	o, err := a.object(typ)
	if err != nil {
		return Counted{}, err
	}
	c, names, err := newCounted(typ, o, columns, a.now)
	if err != nil {
		return Counted{}, err
	}
	var answer struct {
		Counts []struct {
			Values []jsontext.Value `json:"values"`
			Count  int              `json:"count"`
		} `json:"counts"`
	}
	if err := a.ask(apiQuery{Type: typ, Where: conditions, Count: c.Columns}, &answer); err != nil {
		return Counted{}, err
	}
	if c.unit != "" {
		var filters []filter
		for _, condition := range conditions {
			if name, _, _ := cond.Split(condition); name == names[c.at] {
				f, err := a.schema.condition(typ, condition, a.now)
				if err != nil {
					return Counted{}, err
				}
				filters = append(filters, f)
			}
		}
		c.bound(names, filters)
	}
	for _, row := range answer.Counts {
		if len(row.Values) != len(names) {
			return Counted{}, errors.New("질의 API가 물은 열과 다른 수의 값을 보냈습니다")
		}
		t := Tally{Values: make([]string, len(names)), Count: row.Count}
		for i, value := range row.Values {
			grouped := c.unit != "" && i == c.at
			if t.Values[i], err = printed(value, !grouped && slices.Contains(o.Times, names[i])); err != nil {
				return Counted{}, fmt.Errorf("%s의 %s: %w", typ, c.Columns[i], err)
			}
			if !grouped || t.Values[i] == "" {
				continue
			}
			day, err := time.Parse(time.DateOnly, t.Values[i])
			if err != nil {
				return Counted{}, fmt.Errorf("%s의 %s: %w", typ, c.Columns[i], err)
			}
			if c.first.IsZero() || day.Before(c.first) {
				c.first = day
			}
		}
		c.tallies = append(c.tallies, t)
	}
	c.tallies = merge(c.tallies) // API가 나눈 NULL과 빈 글자, 1초 안의 시각은 표에서 같은 값이다
	return c, nil
}

// Ratio는 match를 더한 조건으로 한 번 더 세어 Matches에 넣는다. match의 시각 조건은 0을 채울 구간을 바꾸지 않는다.
func (a *apiStore) Ratio(typ, columns, match string, conditions ...string) (Counted, error) {
	c, err := a.Measure(typ, columns, "", conditions...)
	if err != nil {
		return Counted{}, err
	}
	matched, err := a.Measure(typ, columns, "", slices.Concat(conditions, []string{match})...)
	if err != nil {
		return Counted{}, err
	}
	for _, t := range matched.tallies {
		c.tallies = append(c.tallies, Tally{Values: t.Values, Matches: t.Count})
	}
	c.tallies = merge(c.tallies)
	return c, nil
}

// printed는 JSON 값을 저널의 값이 찍히는 글자로 바꾼다. 없는 값은 빈 글자, 시각은 이 기계의 시간대다. 목록과 객체는 JSON 그대로다.
func printed(v jsontext.Value, isTime bool) (string, error) {
	switch v.Kind() {
	case 'n':
		return "", nil
	case '"':
	default:
		return string(v), nil
	}
	var text string
	if err := json.Unmarshal(v, &text); err != nil || !isTime {
		return text, err
	}
	at, err := time.Parse(time.RFC3339, text)
	return at.Local().Format(time.RFC3339), err
}
