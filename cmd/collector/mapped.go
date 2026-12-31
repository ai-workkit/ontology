package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"os"

	"ontology/collect/mapped"
	"ontology/mapping"
)

func init() { commands["mapped"] = runMapped }

// runMapped는 MAPPING_FILE의 확정된 매핑으로 MAPPING_RECORDS_FILE의 레코드를 한 번 씀.
// 종료 코드 1은 사람이 매핑이나 레코드를 확인할 일, 3은 읽거나 쓰지 못해 다음 실행에서 풀릴 수 있는 일.
func runMapped(ctx context.Context, args []string, stderr io.Writer) int {
	if len(args) > 0 {
		_, _ = fmt.Fprintf(stderr, "모르는 인자 %q\n", args)
		return 2
	}
	report, err := syncMapped(ctx)
	switch {
	case errors.Is(err, mapping.ErrFormat), errors.Is(err, mapping.ErrUnconfirmed), errors.Is(err, mapping.ErrRecords), errors.Is(err, mapped.ErrEmpty):
		_, _ = fmt.Fprintln(stderr, "경보 mapped:", err)
		return 1
	case err != nil:
		_, _ = fmt.Fprintln(stderr, "매핑 수집 실패:", err)
		return 3
	}
	_, _ = fmt.Fprintf(stderr, "mapped: 바뀜 %d, 그대로 %d\n", report.Changed, report.Same)
	return 0
}

func syncMapped(ctx context.Context) (mapped.Report, error) {
	rules, records := os.Getenv("MAPPING_FILE"), os.Getenv("MAPPING_RECORDS_FILE")
	if rules == "" || records == "" {
		return mapped.Report{}, errors.New("MAPPING_FILE이나 MAPPING_RECORDS_FILE이 비어 있음")
	}
	set, err := mapping.Definitions(cmp.Or(os.Getenv("ONTOLOGY_DEFINITIONS_DIR"), "."))
	if err != nil {
		return mapped.Report{}, fmt.Errorf("ONTOLOGY_DEFINITIONS_DIR: %w", err)
	}
	m, err := mapping.Read(rules, set)
	if err != nil {
		return mapped.Report{}, err
	}
	if err := m.Ready(); err != nil { // DB에 접속하기 전에 거부함
		return mapped.Report{}, err
	}
	pool, err := open(ctx, "ONTOLOGY_DATABASE_URL")
	if err != nil {
		return mapped.Report{}, err
	}
	defer pool.Close()
	return mapped.Sync(ctx, pool, set, m, func() (list []jsontext.Value, err error) {
		f, err := os.Open(records)
		if err != nil {
			return nil, err
		}
		defer func() { err = errors.Join(err, f.Close()) }()
		return mapped.Decode(f)
	})
}
