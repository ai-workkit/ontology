package search

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// 테스트가 부르는 안쪽 것.
var ErrEngine = errEngine

func (x *Indexer) Step(ctx context.Context, conn *pgx.Conn) (int, error) { return x.step(ctx, conn) }

func (x *Indexer) SetPoll(d time.Duration) { x.poll = d }

func SetCopyWait(d time.Duration) { copyWait = d }

const CopyAttempts = copyAttempts

// Columns는 유형 하나의 표와 색인하는 열.
type Columns struct {
	Table        string
	Texts, Lists []string
}

func Indexed() map[string]Columns {
	all := map[string]Columns{}
	for name, k := range kinds {
		all[name] = Columns{table(name), k.texts(), k.lists}
	}
	return all
}

// Equal은 정확 일치를 찾는 SQL과 그 조건에 드는 열.
func Equal(name string) (sql string, columns []string) {
	k := kinds[name]
	return k.equal(name), append([]string{k.title}, k.keys...)
}

func (s *Searcher) SetWaits(patience, rest time.Duration) { s.patience, s.rest = patience, rest }
