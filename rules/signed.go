package rules

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/netip"
	"slices"
)

// 실행 단계에서도 도는 규칙. 서명된 값, 첨부, 설정, 시계만 읽음. bot-guard의 src/actions/rules.rs와 판정이 같아야 함.

// special은 특수 대역. IPv4와 IPv6 특수 용도 주소, IPv6 주소 공간의 IANA 등록부에서 옮김. bot-guard의 SPECIAL과 같음.
var special = map[string][]netip.Prefix{
	"private":    prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"),
	"loopback":   prefixes("127.0.0.0/8", "::1/128"),
	"link_local": prefixes("169.254.0.0/16", "fe80::/10"),
	"reserved": prefixes("0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.88.99.0/24", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4",
		"::/3", "4000::/2", "8000::/1", // 유니캐스트로 나눠 주는 2000::/3 밖 전부
		"2001::/23", "2002::/16"),
}

func prefixes(list ...string) []netip.Prefix {
	parsed := make([]netip.Prefix, len(list))
	for i, s := range list {
		parsed[i] = netip.MustParsePrefix(s)
	}
	return parsed
}

// ParseCIDR은 <주소>/<길이>이고 호스트 비트가 0인 대역만 받음.
func ParseCIDR(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("IP 대역이 아님: %q", s)
	}
	if p != p.Masked() {
		return netip.Prefix{}, fmt.Errorf("호스트 비트가 0이 아닌 대역임: %q", s)
	}
	return p, nil
}

func (c call) cidr() (netip.Prefix, error) {
	value, err := c.text("param")
	if err != nil {
		return netip.Prefix{}, err
	}
	return ParseCIDR(value)
}

func cidrNotIn(_ context.Context, c call) (bool, error) {
	cidr, err := c.cidr()
	if err != nil {
		return false, err
	}
	for _, name := range c.words("ranges") {
		ranges, ok := special[name]
		if !ok {
			return false, fmt.Errorf("모르는 범위 이름임: %q", name)
		}
		if slices.ContainsFunc(ranges, cidr.Overlaps) {
			return false, nil
		}
	}
	return true, nil
}

func cidrPrefixMin(_ context.Context, c call) (bool, error) {
	cidr, err := c.cidr()
	if err != nil {
		return false, err
	}
	shortest := c.number("v6")
	if cidr.Addr().Is4() {
		shortest = c.number("v4")
	}
	return cidr.Bits() >= shortest, nil
}

// 빈 목록은 보호할 대역을 적는 것을 잊은 설정으로 보고 판정하지 않음.
func cidrDisjoint(_ context.Context, c call) (bool, error) {
	cidr, err := c.cidr()
	if err != nil {
		return false, err
	}
	list, err := c.list()
	if err != nil {
		return false, err
	}
	if len(list) == 0 {
		return false, fmt.Errorf("설정의 대역 목록 %s가 비어 있음", c.configName())
	}
	pass := true
	for _, s := range list {
		p, err := ParseCIDR(s)
		if err != nil {
			return false, fmt.Errorf("설정 %s: %w", c.configName(), err)
		}
		pass = pass && !cidr.Overlaps(p)
	}
	return pass, nil
}

func inConfig(_ context.Context, c call) (bool, error) {
	value, err := c.text("param")
	if err != nil {
		return false, err
	}
	list, err := c.list()
	return slices.Contains(list, value), err
}

// JSON 배열이 아니면 거부함.
func attachmentItemsMax(_ context.Context, c call) (bool, error) {
	data, err := c.attachment()
	if err != nil {
		return false, err
	}
	var items []any
	return json.Unmarshal(data, &items) == nil && items != nil && len(items) <= c.number("max"), nil
}

func outsideWindow(_ context.Context, c call) (bool, error) {
	windows, ok := c.config.Windows[c.configName()]
	if !ok {
		return false, fmt.Errorf("설정에 시간대 %s가 없음", c.configName())
	}
	return !slices.ContainsFunc(windows, func(w Window) bool { return !c.Now.Before(w.Start) && c.Now.Before(w.End) }), nil
}
