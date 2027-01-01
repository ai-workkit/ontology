package main

import (
	"context"

	"ontology/collect/catalog"
	"ontology/collect/core"
)

func init() {
	sources["catalog"] = func(context.Context) (core.Source, error) { return newCatalog() }
}

// newCatalog는 GitHub 수집기와 같은 설치로 저장소의 서비스 카탈로그를 읽음.
func newCatalog() (*catalog.Source, error) {
	repos, err := gitHubApp()
	if err != nil {
		return nil, err
	}
	return catalog.New(repos), nil
}
