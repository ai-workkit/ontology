package github

import (
	"context"
	"fmt"

	"ontology/authz"
	"ontology/collect/core"
)

// CatalogPath는 저장소가 자기 서비스를 적는 파일.
const CatalogPath = "service.yaml"

// Catalog는 기본 브랜치의 CatalogPath.
type Catalog struct {
	Found    bool // 파일이 없으면 false
	Text     string
	Markings []string // 저장소의 표지
}

// Catalog는 저장소의 카탈로그 파일을 읽음. repo는 Repo의 객체 ID. 저장소가 없으면 core.ErrGone.
func (s *Source) Catalog(ctx context.Context, repo string) (Catalog, error) {
	node := idShapes["Repo"].FindStringSubmatch(repo)
	if node == nil {
		return Catalog{}, fmt.Errorf("%w: 저장소 ID의 모양이 다름: %q", core.ErrInvalid, repo)
	}
	var out struct {
		Node struct {
			repository
			Catalog *struct {
				Text        *string
				IsTruncated bool
			}
		}
	}
	err := s.client.graphql(ctx, `query($id:ID!){node(id:$id){...on Repository{
		nameWithOwner visibility catalog:object(expression:"HEAD:`+CatalogPath+`"){...on Blob{text isTruncated}}
	}}}`, map[string]any{"id": node[1]}, &out)
	if err != nil {
		return Catalog{}, err
	}
	if out.Node.NameWithOwner == "" {
		return Catalog{}, fmt.Errorf("%w: ID가 가리키는 객체의 유형이 다름", core.ErrInvalid)
	}
	found := Catalog{Markings: authz.RepoMarkings(repo, out.Node.Visibility)}
	file := out.Node.Catalog
	if file == nil {
		return found, nil
	}
	// 읽지 못한 것을 파일이 없는 것으로 보면 저장된 서비스를 모두 지움
	if file.Text == nil || file.IsTruncated {
		return Catalog{}, fmt.Errorf("%w: %s가 글이 아니거나 커서 끝까지 읽지 못함", core.ErrInvalid, CatalogPath)
	}
	found.Found, found.Text = true, *file.Text
	return found, nil
}
