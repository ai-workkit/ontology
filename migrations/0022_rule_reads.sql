-- 정의 차이에서 만든 초안(cmd/migrate-gen). 문장을 더할 수 있고 있는 문장은 고치지 않음

ALTER TABLE obj_proposal ADD COLUMN "run" text;

ALTER TABLE obj_proposal ADD COLUMN "target_ref" text;

ALTER TABLE obj_pull_request ADD COLUMN "changed_paths" text[];

-- 0018의 함수에 제안의 검증을 더함. 모든 표지를 통과함
-- 제안자에게 보이지 않는 차단, 장애, 제안이 있어도 「없음」을 확인하는 규칙이 통과하지 않게 함. 판정의 결과만 밖으로 나감
CREATE OR REPLACE FUNCTION subject_markings(subject text) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT CASE
        WHEN starts_with($1, 'person:') THEN public.person_markings($1)
        WHEN starts_with($1, 'team:') THEN public.team_markings($1)
        WHEN $1 = 'svc:reconcile-ops' THEN ARRAY['security']
        WHEN $1 = 'svc:proposals' THEN ARRAY['data:customer', 'pii', 'security']
            || ARRAY(SELECT id FROM public.obj_repo UNION SELECT repo FROM public.repo_access UNION SELECT id FROM public.obj_team ORDER BY 1)
    END;
$$;
