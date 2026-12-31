// Package opensearch는 검색 엔진을 OpenSearch로 구현함. 색인의 이름과 별칭은 docs/design/search.md 「색인」에 있음.
package opensearch

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"ontology/search"
)

// alias는 찾을 때 보는 별칭. 색인의 이름은 <alias>-<시각>이고, 쓸 때는 색인마다 있는 <색인>-write 별칭을 씀.
// 지워진 색인의 이름으로 쓰면 OpenSearch가 설정 없는 색인을 새로 만드므로 별칭에만 씀(require_alias).
const (
	alias  = "ontology-search"
	suffix = "-write"
)

//go:embed index.json
var definition []byte

type Client struct {
	base           *url.URL
	user, password string
	http           *http.Client
}

var _ search.Store = (*Client)(nil)

// New는 OPENSEARCH_URL, OPENSEARCH_USERNAME, OPENSEARCH_PASSWORD를 읽음.
func New() (*Client, error) {
	base, err := url.Parse(os.Getenv("OPENSEARCH_URL"))
	if err != nil {
		return nil, errors.New("OPENSEARCH_URL의 형식이 틀림") // url.Parse의 오류에는 주소에 든 비밀번호가 나옴
	}
	if base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		base.Scheme != "https" && (base.Scheme != "http" || !loopback(base.Hostname())) {
		return nil, errors.New("OPENSEARCH_URL은 https 주소여야 함. http는 이 기계의 주소만 받고, 계정은 주소에 적지 않음")
	}
	c := &Client{base: base, user: os.Getenv("OPENSEARCH_USERNAME"), password: os.Getenv("OPENSEARCH_PASSWORD"),
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if (c.user == "") != (c.password == "") {
		return nil, errors.New("OPENSEARCH_USERNAME과 OPENSEARCH_PASSWORD는 함께 적음")
	}
	return c, nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// failure는 OpenSearch의 오류 답. reason에는 문서의 값이나 찾는 말이 들어올 수 있어 Error에 넣지 않음.
type failure struct {
	status       int
	kind, reason string
}

func (f *failure) Error() string { return fmt.Sprintf("OpenSearch의 답 %d %s", f.status, f.kind) }

// call은 요청 하나를 보내고 답을 out에 읽음. body가 nil이면 본문이 없음.
func (c *Client) call(ctx context.Context, method, path string, body []byte, out any) error {
	r, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.base.String(), "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/x-ndjson") // 줄마다 나뉘지 않은 JSON도 이 형식으로 받음
	}
	if c.user != "" {
		r.SetBasicAuth(c.user, c.password)
	}
	response, err := c.http.Do(r)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("OpenSearch의 답 읽기: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		f := &failure{status: response.StatusCode}
		var detail struct {
			Error struct {
				Type      string `json:"type"`
				Reason    string `json:"reason"`
				RootCause []struct {
					Type string `json:"type"`
				} `json:"root_cause"`
			} `json:"error"`
		}
		if json.Unmarshal(answer, &detail) == nil {
			f.kind, f.reason = detail.Error.Type, detail.Error.Reason
			if len(detail.Error.RootCause) > 0 {
				f.kind = detail.Error.RootCause[0].Type
			}
		}
		return f
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return fmt.Errorf("OpenSearch의 답 읽기: %w", err)
	}
	return nil
}

// indexes는 있는 색인과, 찾기가 그것을 보는지.
func (c *Client) indexes(ctx context.Context) (map[string]bool, error) {
	var found map[string]struct {
		Aliases map[string]jsontext.Value `json:"aliases"`
	}
	err := c.call(ctx, http.MethodGet, "/_alias/"+alias+"*", nil, &found)
	if f, ok := errors.AsType[*failure](err); ok && f.status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("색인의 목록: %w", err)
	}
	all := map[string]bool{}
	for index, i := range found {
		_, all[index] = i.Aliases[alias]
	}
	return all, nil
}

func (c *Client) Apply(ctx context.Context, changes []search.Change) (map[string]error, error) {
	all, err := c.indexes(ctx)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, errors.New("색인이 없음. indexer reindex를 먼저 실행해야 함")
	}
	return c.write(ctx, slices.Sorted(maps.Keys(all)), changes)
}

func (c *Client) Copy(ctx context.Context, index string, changes []search.Change) (map[string]error, error) {
	return c.write(ctx, []string{index}, changes)
}

// document는 색인에 넣는 문서. 지운 객체는 빈 문서로 덮음. 문서를 지우면 버전도 잊어 늦게 온 옛 상태가 되살아남.
type document struct {
	ID       string   `json:"id,omitzero"`
	Kind     string   `json:"kind,omitzero"`
	Title    string   `json:"title,omitzero"`
	Keywords []string `json:"keywords,omitzero"`
	Markings []string `json:"markings,omitzero"`
}

func newDocument(c search.Change) document {
	if c.Document == nil {
		return document{}
	}
	return document{c.ID, c.Document.Kind, c.Document.Title, c.Document.Keywords, c.Document.Markings}
}

// write는 변경을 색인마다 씀. 하나라도 어디까지 썼는지 모르면 오류를 돌려줌.
func (c *Client) write(ctx context.Context, indexes []string, changes []search.Change) (map[string]error, error) {
	type header struct {
		Index       string `json:"_index"`
		ID          string `json:"_id"`
		Version     int64  `json:"version"`
		VersionType string `json:"version_type"`
	}
	var body bytes.Buffer
	for _, change := range changes {
		sum := sha256.Sum256([]byte(change.ID)) // 문서 ID의 상한이 512바이트임
		for _, index := range indexes {
			for _, line := range []any{map[string]header{"index": {index + suffix, hex.EncodeToString(sum[:]), change.Version, "external_gte"}}, newDocument(change)} {
				if err := json.MarshalWrite(&body, line); err != nil {
					return nil, err
				}
				body.WriteByte('\n')
			}
		}
	}
	var answer struct {
		Items []struct {
			Index struct {
				Status int `json:"status"`
				Error  struct {
					Type string `json:"type"`
				} `json:"error"`
			} `json:"index"`
		} `json:"items"`
	}
	if err := c.call(ctx, http.MethodPost, "/_bulk?require_alias=true", body.Bytes(), &answer); err != nil {
		return nil, err
	}
	if len(answer.Items) != len(changes)*len(indexes) {
		return nil, fmt.Errorf("OpenSearch가 문서 %d개에 답 %d개를 줌", len(changes)*len(indexes), len(answer.Items))
	}
	rejected := map[string]error{}
	for i, item := range answer.Items {
		failed := &failure{status: item.Index.Status, kind: item.Index.Error.Type}
		switch item.Index.Status {
		case http.StatusOK, http.StatusCreated, http.StatusConflict: // 409는 더 큰 버전이 이미 있음
		case http.StatusBadRequest:
			rejected[changes[i/len(indexes)].ID] = failed
		default: // 색인이 없어졌거나 밀려 있음. 문서의 잘못이 아님
			return nil, failed
		}
	}
	return rejected, nil
}

// passes는 문서의 표지가 모두 주체가 통과하는 표지인지 봄. 표지마다 조건을 두는 terms_set은 표지가 1,024개를 넘으면 실패함.
const passes = "for (def m : doc['markings']) { if (!params.passed.containsKey(m)) { return false; } } return true;"

func (c *Client) Search(ctx context.Context, q search.Query) ([]search.Hit, error) {
	type m = map[string]any
	passed := map[string]bool{}
	for _, marking := range q.Markings {
		passed[marking] = true
	}
	// 낱말이 모두 있어야 함. 제목과 함께 찾는 말에 나뉘어 있어도 됨
	match := func(field string) m {
		return m{"multi_match": m{"query": q.Text, "type": "cross_fields", "operator": "and", "fields": []string{"title" + field + "^2", "keywords" + field}}}
	}
	filter := []m{{"script": m{"script": m{"source": passes, "params": m{"passed": passed}}}}}
	if len(q.Kinds) > 0 {
		filter = append(filter, m{"terms": m{"kind": q.Kinds}})
	}
	body, err := json.Marshal(m{
		"from": q.Offset, "size": q.Limit, "track_total_hits": false, "_source": []string{"id", "kind"},
		"sort": []any{"_score", m{"id": "asc"}},
		"query": m{"bool": m{"filter": filter,
			// nori는 같은 낱말도 앞뒤 글에 따라 다르게 나눔. 적힌 낱말 그대로는 늘 찾게 함
			"must": m{"dis_max": m{"queries": []m{match(""), match(".word")}}}}},
	})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Hits struct {
			Hits []struct {
				Source struct {
					ID   string `json:"id"`
					Kind string `json:"kind"`
				} `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := c.call(ctx, http.MethodPost, "/"+alias+"/_search?allow_partial_search_results=false", body, &answer); err != nil {
		return nil, err
	}
	hits := make([]search.Hit, len(answer.Hits.Hits))
	for i, h := range answer.Hits.Hits {
		hits[i] = search.Hit{Kind: h.Source.Kind, ID: h.Source.ID}
	}
	return hits, nil
}

func (c *Client) Create(ctx context.Context) (string, error) {
	all, err := c.indexes(ctx)
	if err != nil {
		return "", err
	}
	for index, current := range all {
		if !current {
			if err := c.Discard(ctx, index); err != nil {
				return "", err
			}
		}
	}
	index := alias + "-" + time.Now().UTC().Format("20060102t150405.000")
	var body map[string]jsontext.Value
	if err := json.Unmarshal(definition, &body); err != nil {
		return "", err
	}
	body["aliases"] = jsontext.Value(`{"` + index + suffix + `": {}}`)
	encoded, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	err = c.call(ctx, http.MethodPut, "/"+index, encoded, new(jsontext.Value))
	if f, ok := errors.AsType[*failure](err); ok {
		return "", fmt.Errorf("%w: %s", err, f.reason) // 문서의 값이 들 수 없음. 형태소 분석 플러그인이 없는 것이 여기서 드러남
	}
	return index, err
}

func (c *Client) Promote(ctx context.Context, index string) error {
	all, err := c.indexes(ctx)
	if err != nil {
		return err
	}
	if err := c.call(ctx, http.MethodPost, "/"+index+suffix+"/_refresh", nil, new(jsontext.Value)); err != nil {
		return err
	}
	type target struct {
		Index string `json:"index"`
		Alias string `json:"alias,omitzero"`
	}
	actions := []map[string]target{{"add": {index, alias}}}
	for old, current := range all {
		if current && old != index {
			actions = append(actions, map[string]target{"remove_index": {Index: old}})
		}
	}
	body, err := json.Marshal(map[string]any{"actions": actions})
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodPost, "/_aliases", body, new(jsontext.Value))
}

func (c *Client) Discard(ctx context.Context, index string) error {
	return c.call(ctx, http.MethodDelete, "/"+index, nil, new(jsontext.Value))
}
