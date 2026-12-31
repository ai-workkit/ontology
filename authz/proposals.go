package authz

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// proposalService는 모든 표지를 통과하는 주체. subject_markings()가 정함.
const proposalService = "svc:proposals"

// SeeAll은 tx의 나머지를 모든 객체가 보이는 주체로 바꿈. 제안을 판정하고 기록하는 데만 씀.
// 읽은 값은 요청한 쪽에 돌려주지 않음. 주체의 역할이 없으므로 Subject를 만들지 않음.
func SeeAll(ctx context.Context, tx pgx.Tx) error {
	var protected, known bool
	if err := tx.QueryRow(ctx, `SELECT set_config('ontology.subject', $1, true), set_config('ontology.role_markings', '', true),
		row_security_active('public.obj_person'), passed_markings() IS NOT NULL`, proposalService).Scan(nil, nil, &protected, &known); err != nil {
		return err
	}
	if !protected {
		return ErrUnprotected
	}
	if !known {
		return ErrUnknownSubject
	}
	return nil
}
