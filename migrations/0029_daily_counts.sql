-- 하루의 BotRun과 Proposal 수. bot-record의 일일 대사가 씀. 규칙은 docs/design/daily-counts.md

-- 표지와 상관없이 모두 세므로 봇 이름과 수만 돌려줌. ontology_api에는 bot_run_span의 읽기 권한을 주지 않음
-- 일부만 셀 수 있는 날은 수 대신 오류를 냄. 끝나지 않은 날과, BotRun이 보관 기간이 지나 지워졌을 수 있는 날
CREATE FUNCTION daily_counts(day date) RETURNS TABLE (kind text, bot text, count bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
#variable_conflict use_column
DECLARE
    from_time timestamptz := $1::timestamp AT TIME ZONE 'UTC';
    to_time timestamptz := ($1 + 1)::timestamp AT TIME ZONE 'UTC';
BEGIN
    IF to_time > now() OR public.month_expired(from_time, (SELECT keep_months FROM public.retention_policy), now()) THEN
        RAISE object_not_in_prerequisite_state USING MESSAGE = format('%s은 끝나지 않았거나 보관 기간이 지나 모두 셀 수 없음', $1);
    END IF;
    RETURN QUERY
        SELECT 'bot_run', r.bot, count(DISTINCT s.trace_id)
          FROM public.bot_run_span s JOIN public.obj_bot_run r ON r.id = 'bot_run:' || s.trace_id AND r.bot = s.bot
         WHERE s.parent_id = '' AND s.started_at >= from_time AND s.started_at < to_time
         GROUP BY r.bot
        UNION ALL
        SELECT 'proposal', substr(p.requested_by, length('bot:') + 1), count(*)
          FROM public.obj_proposal p
         WHERE p.observed_at >= from_time AND p.observed_at < to_time AND p.status <> 'refused' AND starts_with(p.requested_by, 'bot:')
         GROUP BY p.requested_by;
END $$;

REVOKE ALL ON FUNCTION daily_counts(date) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION daily_counts(date) TO ontology_api;

-- 기본 키가 trace_id로 시작해 하루를 고르려면 표 전체를 훑음
CREATE INDEX bot_run_span_root_idx ON bot_run_span (started_at) WHERE parent_id = '';
