package catalog

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const maxName = 255 // 바이트

// ErrFormat은 약속한 형식이 아닌 파일. 일부만 읽지 않고 파일 전체를 거부함.
var ErrFormat = errors.New("catalog.v1 형식이 아님")

// Service는 파일에 적은 서비스 하나. 적지 않은 값은 nil.
type Service struct {
	Name         string  `yaml:"name"` // OTel의 service.name과 같은 이름
	Tier         *int    `yaml:"tier"`
	Runtime      *string `yaml:"runtime"`
	DeployTarget *string `yaml:"deploy_target"`
	SLORef       *string `yaml:"slo_ref"`
}

var lineOf = regexp.MustCompile(`line \d+`)

// Decode는 파일을 읽음. 오류에는 줄 번호나 서비스의 순서만 있고 값은 없음.
func Decode(text string) ([]Service, error) {
	var file struct {
		Version  string     `yaml:"api_version"`
		Services *[]Service `yaml:"services"`
	}
	lines := yaml.NewDecoder(strings.NewReader(text))
	lines.KnownFields(true)
	if err := lines.Decode(&file); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrFormat, strings.Join(lineOf.FindAllString(err.Error(), -1), ", "))
	}
	if err := lines.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: YAML 문서가 둘 이상임", ErrFormat)
	}
	if file.Version != "catalog.v1" {
		return nil, fmt.Errorf("%w: api_version", ErrFormat)
	}
	if file.Services == nil { // 키를 잘못 적은 파일이 서비스를 모두 지우지 않게 함
		return nil, fmt.Errorf("%w: services가 없음", ErrFormat)
	}
	seen := map[string]bool{}
	for i, s := range *file.Services {
		switch {
		case !validName(s.Name):
			return nil, fmt.Errorf("%w: %d번째 서비스의 name", ErrFormat, i+1)
		case seen[s.Name]:
			return nil, fmt.Errorf("%w: %d번째 서비스의 name이 앞에 나옴", ErrFormat, i+1)
		case s.Tier != nil && (*s.Tier < 1 || *s.Tier > 3):
			return nil, fmt.Errorf("%w: %d번째 서비스의 tier가 1에서 3까지가 아님", ErrFormat, i+1)
		}
		seen[s.Name] = true
	}
	return *file.Services, nil
}

func validName(name string) bool {
	return name != "" && len(name) <= maxName && utf8.ValidString(name) && strings.TrimSpace(name) == name && !strings.ContainsFunc(name, unicode.IsControl)
}
