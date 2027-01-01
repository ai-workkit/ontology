-- 검색 색인에 아직 반영하지 않은 객체. 객체마다 한 행이고 색인기가 반영하면 지움. 규칙은 docs/design/search.md
CREATE SEQUENCE search_outbox_seq;
CREATE TABLE search_outbox (
    object_id text PRIMARY KEY,
    kind      name NOT NULL,                                -- 객체 표의 이름
    seq       bigint NOT NULL UNIQUE,                       -- 검색 문서의 버전
    queued_at timestamptz NOT NULL DEFAULT clock_timestamp(), -- 반영하지 않은 첫 변경의 시각
    attempts  int NOT NULL DEFAULT 0,
    due_at    timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- 번호를 받을 때 객체의 행이 잠겨 있어, 객체마다 번호의 순서가 커밋 순서와 같음
CREATE FUNCTION queue_search() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    INSERT INTO public.search_outbox (object_id, kind, seq)
    VALUES (CASE TG_OP WHEN 'DELETE' THEN OLD.id ELSE NEW.id END, TG_TABLE_NAME, nextval('public.search_outbox_seq'))
    ON CONFLICT (object_id) DO UPDATE SET seq = excluded.seq, attempts = 0, due_at = excluded.due_at;
    RETURN NULL;
END $$;

-- 색인하는 객체 표에 트리거를 붙임. columns와 표지, 삭제가 바뀔 때만 적음
CREATE FUNCTION attach_search(target regclass, VARIADIC columns name[]) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    before text;
    after text;
BEGIN
    SELECT string_agg(format('OLD.%I', c), ', '), string_agg(format('NEW.%I', c), ', ') INTO before, after
      FROM unnest(columns || '{markings,deleted_at}'::name[]) AS c;
    EXECUTE format('CREATE TRIGGER search_row AFTER INSERT OR DELETE ON %s FOR EACH ROW EXECUTE FUNCTION public.queue_search()', target);
    EXECUTE format('CREATE TRIGGER search_change AFTER UPDATE ON %s FOR EACH ROW WHEN (ROW(%s) IS DISTINCT FROM ROW(%s)) EXECUTE FUNCTION public.queue_search()',
        target, before, after);
END $$;

REVOKE ALL ON FUNCTION queue_search(), attach_search(regclass, name[]) FROM PUBLIC;

SELECT attach_search('obj_alert', 'rule');
SELECT attach_search('obj_bot', 'bot_id');
SELECT attach_search('obj_doc', 'title');
SELECT attach_search('obj_endpoint', 'route', 'service', 'method');
SELECT attach_search('obj_incident', 'title');
SELECT attach_search('obj_issue', 'title', 'key', 'labels');
SELECT attach_search('obj_pull_request', 'title', 'labels');
SELECT attach_search('obj_repo', 'full_name', 'topics');
SELECT attach_search('obj_service', 'name');
SELECT attach_search('obj_team', 'name', 'slug');
SELECT attach_search('obj_unit', 'name');
