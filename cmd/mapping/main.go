// mapping은 바깥 시스템의 레코드를 온톨로지에 맞추는 매핑 파일을 검사하고, 확정하고, 정답과 대조함.
// 형식은 docs/design/mapping.md에 있음.
package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"

	"ontology/defs"
	"ontology/mapping"
)

const usage = `사용법:
  mapping check <파일>             형식을 보고 확정한 그대로인지 확인
  mapping confirm <파일> <이름>    내용을 읽고 맞다고 본 사람이 파일 끝에 confirmed를 붙임
  mapping score <초안> <정답>      속성마다 대조해 정확도를 냄
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// run의 종료 코드: 0 됨, 1 확정되지 않았거나 확정할 수 없음, 2 잘못된 인자, 3 읽거나 쓰지 못함.
func run(args []string, stdout, stderr io.Writer) int {
	commands := map[string]struct {
		args int
		run  func(defs.Set, []string, io.Writer) error
	}{"check": {1, check}, "confirm": {2, confirm}, "score": {2, score}}
	if len(args) == 0 || commands[args[0]].run == nil || len(args)-1 != commands[args[0]].args {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	set, err := mapping.Definitions(cmp.Or(os.Getenv("ONTOLOGY_DEFINITIONS_DIR"), "."))
	if err == nil {
		err = commands[args[0]].run(set, args[1:], stdout)
	}
	switch {
	case errors.Is(err, mapping.ErrUnconfirmed), errors.Is(err, mapping.ErrConfirmed):
		_, _ = fmt.Fprintln(stderr, "오류:", err)
		return 1
	case err != nil:
		_, _ = fmt.Fprintln(stderr, "오류:", err)
		return 3
	}
	return 0
}

func check(set defs.Set, args []string, stdout io.Writer) error {
	m, err := mapping.Read(args[0], set)
	if err != nil {
		return err
	}
	if err := m.Ready(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s: %s이(가) 확정함\n", m.Object, m.Confirmed.By)
	return err
}

func confirm(set defs.Set, args []string, stdout io.Writer) (err error) {
	m, err := mapping.Read(args[0], set)
	if err != nil {
		return err
	}
	entry, err := m.Confirm(args[1])
	if err != nil {
		return err
	}
	f, err := os.OpenFile(args[0], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if _, err := io.WriteString(f, "\n"+entry); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s: 확정함\n", m.Object)
	return err
}

func score(set defs.Set, args []string, stdout io.Writer) error {
	draft, err := mapping.Read(args[0], set)
	if err != nil {
		return err
	}
	answer, err := mapping.Read(args[1], set)
	if err != nil {
		return err
	}
	result, err := mapping.Compare(draft, answer)
	if err != nil {
		return err
	}
	for _, line := range result.Lines() {
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			return err
		}
	}
	return nil
}
