package rules

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"ontology/defs"
)

// Postgres는 주체를 정한 트랜잭션으로 읽는 저장소. 규칙에 쓸 때는 authz.SeeAll 뒤의 트랜잭션이어야 함.
type Postgres struct {
	tx  pgx.Tx
	set defs.Set
}

func NewPostgres(tx pgx.Tx, set defs.Set) Postgres { return Postgres{tx, set} }

func (p Postgres) TypeOf(id string) string { return p.set.TypeOf(id) }

func (p Postgres) Objects(ctx context.Context, typ string, where map[string]any, props ...string) ([]Object, error) {
	object, ok := p.set.Objects[typ]
	if !ok {
		return nil, fmt.Errorf("정의에 없는 유형임: %q", typ)
	}
	for _, name := range slices.AppendSeq(slices.Clone(props), maps.Keys(where)) {
		if _, ok := object.Properties[name]; !ok {
			return nil, fmt.Errorf("%s의 정의에 없는 속성임: %q", typ, name)
		}
	}
	columns := []string{"id"}
	for _, name := range props {
		columns = append(columns, pgx.Identifier{name}.Sanitize())
	}
	conditions := []string{"deleted_at IS NULL"}
	var args []any
	for name, value := range where {
		operator := "="
		switch v := value.(type) {
		case nil:
			conditions = append(conditions, pgx.Identifier{name}.Sanitize()+" IS NULL")
			continue
		case After:
			operator, value = ">", time.Time(v)
		case map[string]any:
			operator = "@>"
		}
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf("%s %s $%d", pgx.Identifier{name}.Sanitize(), operator, len(args)))
	}
	rows, err := p.tx.Query(ctx, fmt.Sprintf("SELECT %s FROM obj_%s WHERE %s ORDER BY id",
		strings.Join(columns, ", "), defs.TableName(typ), strings.Join(conditions, " AND ")), args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Object, error) {
		values, err := row.Values()
		if err != nil {
			return Object{}, err
		}
		o := Object{ID: values[0].(string), Properties: map[string]any{}}
		for i, name := range props {
			o.Properties[name] = values[i+1]
		}
		return o, nil
	})
}

func (p Postgres) LinkTargets(ctx context.Context, link, from string) ([]string, error) {
	return p.ends(ctx, link, "to_id", "from_id", from)
}

func (p Postgres) LinkSources(ctx context.Context, link, to string) ([]string, error) {
	return p.ends(ctx, link, "from_id", "to_id", to)
}

func (p Postgres) ends(ctx context.Context, link, read, by, id string) ([]string, error) {
	if _, ok := p.set.Links[link]; !ok {
		return nil, fmt.Errorf("정의에 없는 링크임: %q", link)
	}
	rows, err := p.tx.Query(ctx, fmt.Sprintf("SELECT %s FROM link_%s WHERE %s = $1 ORDER BY 1", read, link, by), id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
