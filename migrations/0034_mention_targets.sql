-- 문서가 언급할 수 있는 서비스, 엔드포인트, 저장소의 이름. collect/doc의 언급 추출기가 씀

-- 비공개 저장소의 이름도 찾아야 해 표지로 거르지 않음. 추출기에 객체 표를 읽을 권한을 주지 않고 이름만 돌려줌
-- 찾은 링크는 문서와 언급한 객체가 모두 보이는 사람에게만 보임(sql/grants.sql의 link_doc_mentions 정책)
CREATE FUNCTION mention_targets() RETURNS TABLE (kind text, id text, name text)
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
BEGIN ATOMIC
    SELECT 'Repo', r.id, r.full_name FROM public.obj_repo r WHERE r.deleted_at IS NULL AND r.full_name <> ''
    UNION ALL
    SELECT 'Service', s.id, s.name FROM public.obj_service s WHERE s.deleted_at IS NULL AND s.name <> ''
    UNION ALL
    SELECT 'Endpoint', e.id, e.method || ' ' || e.route FROM public.obj_endpoint e WHERE e.deleted_at IS NULL AND e.method <> '' AND e.route <> '';
END;

REVOKE ALL ON FUNCTION mention_targets() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mention_targets() TO ontology_sync_doc_extract;
