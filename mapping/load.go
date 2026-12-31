package mapping

import (
	"fmt"
	"io/fs"
	"os"

	"ontology/defs"
)

// Definitions는 폴더의 types/, links/, schema/에서 읽은 정의.
func Definitions(dir string) (defs.Set, error) {
	root := os.DirFS(dir)
	schema, err := fs.ReadFile(root, "schema/ontology.v1.json")
	if err != nil {
		return defs.Set{}, err
	}
	v, err := defs.NewValidator(schema)
	if err != nil {
		return defs.Set{}, err
	}
	return v.LoadSet(root)
}

// Read는 매핑 파일 하나를 읽음.
func Read(path string, set defs.Set) (Mapping, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Mapping{}, err
	}
	m, err := Decode(data, set)
	if err != nil {
		return Mapping{}, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}
