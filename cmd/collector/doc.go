package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"ontology/collect/doc"
)

func init() { commands["doc"] = runDoc }

// runDoc은 DOC_EXPORT_FILE의 문서에 한 번 맞춤.
// 종료 코드 1은 사람이 내보내기를 확인할 일, 3은 읽거나 쓰지 못해 다음 실행에서 풀릴 수 있는 일.
func runDoc(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("collector doc", flag.ContinueOnError)
	flags.SetOutput(stderr)
	allowDrop := flags.Bool("allow-drop", false, "급격한 문서 감소를 적용함. 내보내기가 맞는지 먼저 확인함")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "모르는 인자 %q\n", flags.Args())
		return 2
	}
	report, err := syncDoc(ctx, *allowDrop)
	switch {
	case errors.Is(err, doc.ErrRefused):
		_, _ = fmt.Fprintln(stderr, "경보 doc:", err)
		return 1
	case err != nil:
		_, _ = fmt.Fprintln(stderr, "문서 동기화 실패:", err)
		return 3
	}
	_, _ = fmt.Fprintf(stderr, "doc: 바뀜 %d, 그대로 %d, 지움 %d, 언급 %d\n", report.Changed, report.Same, report.Deleted, report.Mentions)
	return 0
}

func syncDoc(ctx context.Context, allowDrop bool) (doc.Report, error) {
	path := os.Getenv("DOC_EXPORT_FILE")
	if path == "" {
		return doc.Report{}, errors.New("DOC_EXPORT_FILE이 비어 있음")
	}
	repo, err := doc.NewRepo(os.Getenv("DOC_REPO"), os.Getenv("DOC_MARKINGS"))
	if err != nil {
		return doc.Report{}, fmt.Errorf("DOC_REPO나 DOC_MARKINGS: %w", err)
	}
	var body func(string) ([]byte, error)
	if dir := os.Getenv("DOC_ROOT"); dir != "" {
		root, err := os.OpenRoot(dir) // 파일의 경로가 폴더 밖을 가리켜도 읽지 않음
		if err != nil {
			return doc.Report{}, fmt.Errorf("DOC_ROOT: %w", err)
		}
		defer func() { _ = root.Close() }()
		body = root.ReadFile
	}
	pool, err := open(ctx, "ONTOLOGY_DATABASE_URL")
	if err != nil {
		return doc.Report{}, err
	}
	defer pool.Close()
	return doc.Sync(ctx, pool, repo, func() (x doc.Export, err error) {
		f, err := os.Open(path)
		if err != nil {
			return x, err
		}
		defer func() { err = errors.Join(err, f.Close()) }()
		return doc.Decode(f)
	}, body, allowDrop)
}
