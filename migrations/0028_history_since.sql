-- 어느 시각 뒤에 끝난 이력만 읽는 object_history(). 승인자에게 보일 제안 시점의 값을 찾음. 규칙은 docs/design/proposals.md 「승인자가 보는 근거」
-- 0015의 함수는 객체의 이력을 모두 읽어, 시간마다 바뀌는 Endpoint가 근거로 여럿이면 승인 게이트의 기한 1초를 넘김

-- 보이는지 보는 방법과 남기는 열은 0015의 함수와 같음
CREATE FUNCTION object_history(kind name, object text, since timestamptz) RETURNS TABLE (valid_from timestamptz, valid_to timestamptz, state jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    base regclass := to_regclass(format('public.%I', kind));
    current_markings text[];
    readable text[];
BEGIN
    IF base IS NULL OR kind !~ '^obj_' OR kind ~ '_history$' THEN
        RAISE undefined_table USING MESSAGE = '객체 표가 아님';
    END IF;
    EXECUTE format('SELECT markings FROM %s WHERE id = $1', base) INTO current_markings USING object;
    IF (current_markings <@ public.passed_markings() AND public.markings_complete(object, current_markings)) IS NOT TRUE THEN
        RETURN;
    END IF;
    readable := ARRAY(SELECT attname FROM pg_attribute WHERE attrelid = base AND attnum > 0 AND NOT attisdropped
                         AND has_column_privilege('ontology_api', attrelid, attnum, 'SELECT'));
    RETURN QUERY EXECUTE format('SELECT h.valid_from, h.valid_to, (SELECT jsonb_object_agg(key, value) FROM jsonb_each(h.state) WHERE key = ANY ($2))
        FROM public.%I h WHERE h.state->>''id'' = $1 AND h.valid_to > $3 ORDER BY h.valid_to', kind || '_history') USING object, readable, since;
END $$;

-- 전체 이력은 위의 함수로 읽음. 보는 조건이 두 곳으로 갈라지지 않게 함
CREATE OR REPLACE FUNCTION object_history(kind name, object text) RETURNS TABLE (valid_from timestamptz, valid_to timestamptz, state jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT * FROM public.object_history($1, $2, '-infinity');
$$;

REVOKE ALL ON FUNCTION object_history(name, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION object_history(name, text, timestamptz) TO ontology_api;
