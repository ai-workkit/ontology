// action-log는 액션 기록의 해시 연쇄를 검사하고, 날마다 내보내고, 본문을 백업하고, 둘을 복원함.
// DB 접속 정보는 PG*, 저장소는 AWS_*와 ACTION_LOG_*_BUCKET, 매일의 예약은 TEMPORAL_* 환경 변수에서 읽음.
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/contrib/envconfig"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"

	"ontology/actionlog"
	"ontology/telemetry"
	"ontology/worm"
)

// 종료 코드. 변조와 접속 장애는 대응하는 사람이 달라 나눔.
const (
	exitIntact    = 0
	exitBroken    = 1
	exitUsage     = 2
	exitUnchecked = 3
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const usage = `action-log verify [-bodies] [-anchor <번호>:<해시>]... [-after <번호>:<해시>]   DB의 연쇄를 검사함
action-log export                    앞 덤프 다음의 연쇄를 오늘 덤프로 내보냄
action-log verify-export             내보낸 덤프를 모두 검사함
action-log backup                    본문 백업을 DB와 맞추고 지운 기록의 백업을 지움
action-log restore [-bodies]         빈 DB에 연쇄와 본문을 복원함
action-log worker <export|verify-export|backup>   그 일을 날마다 예약하고 실행함
`

func run(args []string, stdout, stderr io.Writer) int {
	command := ""
	if len(args) > 0 {
		command = args[0]
	}
	switch command {
	case "verify":
		return runVerify(args[1:], stdout, stderr)
	case "export", "verify-export", "backup", "restore":
		return runStore(command, args[1:], stdout, stderr)
	case "worker":
		if len(args) == 2 && slices.Contains([]string{"export", "verify-export", "backup"}, args[1]) {
			return runWorker(args[1], stdout, stderr)
		}
	}
	_, _ = fmt.Fprint(stderr, usage)
	return exitUsage
}

// runStore는 저장소를 쓰는 하위 명령을 실행함.
func runStore(command string, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("action-log "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	bodies := command == "backup"
	if command == "restore" {
		flags.BoolVar(&bodies, "bodies", false, "본문도 복원함")
	}
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "모르는 인자 %q\n", flags.Args())
		return exitUsage
	}
	do, ok := newStore(command, bodies, stderr)
	if !ok {
		return exitUsage
	}
	breaks, err := do.run(context.Background(), stdout)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "%s 실패: %v\n", command, err)
		return exitUnchecked
	case breaks > 0:
		return exitBroken
	}
	return exitIntact
}

// runWorker는 종료 신호를 받을 때까지 job을 날마다 실행함.
func runWorker(job string, stdout, stderr io.Writer) int {
	do, ok := newStore(job, job == "backup", stderr)
	if !ok {
		return exitUsage
	}
	if err := work(context.Background(), worm.Job{Name: job, Run: do.run}, stdout, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "워커를 멈춤:", err)
		return exitUnchecked
	}
	return exitIntact
}

func work(ctx context.Context, job worm.Job, stdout, stderr io.Writer) error {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	meters, flush, err := telemetry.Meters(ctx, "ontology-action-log", logger)
	if err != nil {
		return err
	}
	defer flush()
	options, err := envconfig.LoadDefaultClientOptions()
	if err != nil {
		return err
	}
	options.Logger = log.NewStructuredLogger(logger) // 표준 출력에는 결과만 적음
	c, err := client.DialContext(ctx, options)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := worm.EnsureSchedule(ctx, c, cmp.Or(options.Namespace, client.DefaultNamespace), job); err != nil {
		return err
	}
	w, err := worm.NewWorker(ctx, c, job, stdout, meters)
	if err != nil {
		return err
	}
	return w.Run(worker.InterruptCh())
}

// store는 저장소를 쓰는 하위 명령 하나.
type store struct {
	command string
	archive worm.Archive
	body    worm.Bodies
	bodies  bool
}

// newStore는 필요한 버킷의 이름이 비어 있으면 그 환경 변수를 stderr에 적고 false를 돌려줌.
func newStore(command string, bodies bool, stderr io.Writer) (store, bool) {
	ok := true
	bucket := func(name string, needed bool) string {
		value := os.Getenv(name)
		if needed && value == "" {
			_, _ = fmt.Fprintf(stderr, "환경 변수 %s가 비어 있음\n", name)
			ok = false
		}
		return value
	}
	return store{command: command, bodies: bodies,
		archive: worm.Archive{Bucket: bucket("ACTION_LOG_WORM_BUCKET", command != "backup")},
		body:    worm.Bodies{Bucket: bucket("ACTION_LOG_BODY_BUCKET", bodies)},
	}, ok
}

// run은 명령을 한 번 실행하고 결과를 stdout에 적음. 어긋난 수를 돌려줌.
func (s store) run(ctx context.Context, stdout io.Writer) (breaks int, err error) {
	client, err := worm.NewClient(ctx)
	if err != nil {
		return 0, err
	}
	s.archive.Client, s.body.Client = client, client
	if s.command == "verify-export" {
		report, err := s.archive.Verify(ctx, time.Now(), func([]actionlog.Row) error { return nil })
		return finish(report, err, stdout)
	}

	conn, err := pgx.Connect(ctx, "")
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	switch s.command {
	case "export":
		report, err := s.archive.Export(ctx, conn, time.Now())
		return finish(report, err, stdout)
	case "backup":
		written, erased, err := s.body.Backup(ctx, conn)
		if err == nil {
			_, err = fmt.Fprintf(stdout, "쓴 본문 %d개, 지운 백업 %d개\n", written, erased)
		}
		return 0, err
	default:
		report, err := s.archive.Restore(ctx, conn, time.Now())
		if err == nil && s.bodies {
			var restored int
			restored, err = s.body.Restore(ctx, conn)
			if err == nil {
				_, err = fmt.Fprintf(stdout, "복원한 본문 %d개\n", restored)
			}
		}
		return finish(report, err, stdout)
	}
}

// finish는 결과를 찍고 어긋난 수를 돌려줌. 결과를 다 찍지 못하면 하지 못한 것으로 봄.
func finish(report actionlog.Report, err error, stdout io.Writer) (int, error) {
	if err == nil {
		err = write(stdout, report)
	}
	return len(report.Breaks), err
}

func runVerify(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("action-log verify", flag.ContinueOnError)
	flags.SetOutput(stderr)
	bodies := flags.Bool("bodies", false, "본문도 맞춰 봄. 연쇄만 옮긴 DB에서는 쓰지 않음")
	var anchors []actionlog.Point
	flags.Func("anchor", "해시가 같아야 하는 자리 `<번호>:<해시>`. 여러 번 줄 수 있음", func(s string) error {
		point, err := actionlog.ParsePoint(s)
		anchors = append(anchors, point)
		return err
	})
	var start actionlog.Point
	flags.Func("after", "이 자리 `<번호>:<해시>`의 다음 행부터 봄", func(s string) (err error) {
		start, err = actionlog.ParsePoint(s)
		return err
	})
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "모르는 인자 %q\n", flags.Args())
		return exitUsage
	}
	report, err := verify(start, anchors, *bodies)
	return conclude(report, err, stdout, stderr)
}

// conclude는 결과를 찍고 종료 코드를 정함. 결과를 다 찍지 못하면 검사하지 못한 것으로 봄.
func conclude(report actionlog.Report, err error, stdout, stderr io.Writer) int {
	if err == nil {
		err = write(stdout, report)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "검사하지 못함:", err)
		return exitUnchecked
	}
	if len(report.Breaks) > 0 {
		return exitBroken
	}
	return exitIntact
}

func verify(start actionlog.Point, anchors []actionlog.Point, bodies bool) (actionlog.Report, error) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, "")
	if err != nil {
		return actionlog.Report{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	return actionlog.Verify(ctx, conn, start, anchors, bodies)
}

func write(w io.Writer, report actionlog.Report) error {
	for _, b := range report.Breaks {
		line := fmt.Sprintf("%s %d", b.Code, b.Seq)
		if b.Record != "" {
			line += " " + b.Record
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "행 %d개, 지운 기록 %d개, 머리 %s\n", report.Rows, report.Erased, report.Head)
	return err
}
