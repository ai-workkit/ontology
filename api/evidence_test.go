package api

import (
	"strings"
	"testing"

	"ontology/authz"
)

func TestPastFilters(t *testing.T) {
	subject := authz.Subject{}
	for _, alias := range []string{"p", "x", "o"} {
		if sql := pastSQL(subject); !strings.Contains(sql, " AND "+subject.Filter(alias, 1)) {
			t.Errorf("%s에 표지의 거름이 없음: %s", alias, sql)
		}
	}
}

// 정책과 Subject.Filter가 같은 규칙이라 하나를 빼도 DB 테스트는 그대로임. 문장에 거름이 있는지 따로 봄.
func TestEvidenceFilters(t *testing.T) {
	set := definitions(t)
	subject := authz.Subject{}
	for name, o := range set.Objects {
		if sql := evidenceSQL(o, subject); !strings.Contains(sql, " AND "+subject.Filter("o", 1)) {
			t.Errorf("%s의 문장에 표지의 거름이 없음: %s", name, sql)
		}
		shown, masked := evidenceProperties(o)
		if len(shown) == 0 {
			t.Errorf("%s에서 보일 속성이 없음", name)
		}
		for _, property := range masked {
			if sql := evidenceSQL(o, subject); strings.Contains(sql, ident(property)) {
				t.Errorf("%s의 문장이 가림 속성 %s를 읽음", name, property)
			}
		}
	}
}
