package proposals

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"ontology/defs"
	"ontology/rules"
)

const configVersion = "action_config.v1"

// 목록의 상한은 bot-guard의 exec.lists와 같음.
const (
	maxListItems = 1024
	maxItemBytes = 1024
)

// ReadConfig는 정의의 config.<이름>에 쓸 값을 읽음. bot-guard의 exec.lists, exec.windows와 같은 값을 적어야 함.
func ReadConfig(r io.Reader) (rules.Config, error) {
	var file struct {
		APIVersion string              `json:"api_version"`
		Lists      map[string][]string `json:"lists"`
		Windows    map[string][]struct {
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"windows"`
	}
	if err := json.UnmarshalRead(r, &file, json.RejectUnknownMembers(true)); err != nil {
		return rules.Config{}, fmt.Errorf("액션 설정을 읽지 못함: %w", err)
	}
	if file.APIVersion != configVersion {
		return rules.Config{}, fmt.Errorf("액션 설정의 api_version이 %s가 아님: %q", configVersion, file.APIVersion)
	}
	for _, name := range slices.Sorted(maps.Keys(file.Lists)) {
		list := file.Lists[name]
		bad := func(item string) bool { return item == "" || len(item) > maxItemBytes || hasControl(item) }
		if len(list) > maxListItems || slices.ContainsFunc(list, bad) || repeats(list) {
			return rules.Config{}, fmt.Errorf("액션 설정의 lists.%s에 빈 값, 긴 값, 제어 문자, 겹친 값이 있거나 %d개를 넘음", name, maxListItems)
		}
	}
	config := rules.Config{Lists: file.Lists, Windows: map[string][]rules.Window{}}
	for _, name := range slices.Sorted(maps.Keys(file.Windows)) {
		config.Windows[name] = []rules.Window{}
		for _, w := range file.Windows[name] {
			if !w.Start.Before(w.End) {
				return rules.Config{}, fmt.Errorf("액션 설정의 windows.%s에 끝이 시작보다 늦지 않은 시간대가 있음", name)
			}
			// bot-guard는 초 단위로 판정하므로 초 아래를 받으면 두 판정이 갈림.
			if w.Start.Nanosecond() != 0 || w.End.Nanosecond() != 0 {
				return rules.Config{}, fmt.Errorf("액션 설정의 windows.%s에 초 아래가 있는 시각이 있음. 초 단위로 적어야 함", name)
			}
			config.Windows[name] = append(config.Windows[name], rules.Window{Start: w.Start, End: w.End})
		}
	}
	return config, nil
}

func repeats(list []string) bool {
	sorted := slices.Sorted(slices.Values(list))
	return len(slices.Compact(sorted)) != len(list)
}

// checkActions는 정의가 쓰는 설정값이 모두 있는지 봄. 빠진 값은 제안이 올 때가 아니라 시작할 때 드러남.
func checkActions(actions map[string]defs.Action, config rules.Config) error {
	var errs []error
	for _, id := range slices.Sorted(maps.Keys(actions)) {
		a := actions[id]
		if len(a.Audit.SensitiveParams) > 0 {
			errs = append(errs, fmt.Errorf("%s: sensitive_params의 값은 해시만 남겨야 하는데 승인 게이트가 원래 값을 읽어 지원하지 않음", id))
		}
		for _, p := range a.Parameters {
			if p.ValuesFrom != "" && config.Lists[configName(p.ValuesFrom)] == nil {
				errs = append(errs, fmt.Errorf("%s: 액션 설정에 lists.%s가 없음", id, configName(p.ValuesFrom)))
			}
		}
		for _, check := range a.Validation {
			ref, ok := check.Rule.Args["config"].(string)
			if !ok {
				continue
			}
			name := configName(ref)
			switch {
			case check.Rule.Name == "outside_window":
				if config.Windows[name] == nil {
					errs = append(errs, fmt.Errorf("%s: 액션 설정에 windows.%s가 없음", id, name))
				}
			case config.Lists[name] == nil:
				errs = append(errs, fmt.Errorf("%s: 액션 설정에 lists.%s가 없음", id, name))
			case check.Rule.Name == "cidr_disjoint":
				if len(config.Lists[name]) == 0 {
					errs = append(errs, fmt.Errorf("%s: lists.%s가 비어 있음. 보호할 대역을 적어야 함", id, name))
				}
				for _, item := range config.Lists[name] {
					if _, err := rules.ParseCIDR(item); err != nil {
						errs = append(errs, fmt.Errorf("lists.%s: %w", name, err))
					}
				}
			}
		}
	}
	return errors.Join(errs...)
}

func configName(ref string) string { return strings.TrimPrefix(ref, "config.") }
