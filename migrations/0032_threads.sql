-- 정의 차이에서 만든 초안(cmd/migrate-gen). 문장을 더할 수 있고 있는 문장은 고치지 않음

ALTER TABLE obj_thread ADD COLUMN "answered" boolean;

ALTER TABLE obj_thread ADD COLUMN "last_at" timestamptz;

-- 아래는 Slack 방의 구성원 목록과 channel: 표지. 규칙은 docs/design/collect-slack.md

CREATE TABLE channel_access (
    channel text PRIMARY KEY CONSTRAINT channel_access_channel_check CHECK (channel ~ '^channel:[CG][A-Z0-9]+$'),
    readers text[] NOT NULL,
    read_at timestamptz NOT NULL
);
CREATE INDEX channel_access_readers_idx ON channel_access USING gin (readers);

-- 하루 안에 읽은 목록만 믿음. 더 오래된 것은 없는 것과 같음
CREATE VIEW fresh_channel_access AS
    SELECT channel, readers FROM channel_access WHERE read_at > now() - interval '24 hours';

-- 방 하나의 목록을 통째로 바꾸고 Person과 이어진 수를 돌려줌. 더 늦게 읽은 목록이 있으면 바꾸지 않고 NULL
-- 같은 계정이 두 사람에게 있으면 누구인지 알 수 없어 뺌
CREATE FUNCTION save_channel_access(channel text, users text[], read_at timestamptz) RETURNS integer
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    INSERT INTO public.channel_access AS a (channel, readers, read_at)
    SELECT $1, coalesce(array_agg(p.id ORDER BY p.id), '{}'), least($3, clock_timestamp())
      FROM (SELECT min(id) AS id FROM public.obj_person
             WHERE deleted_at IS NULL AND slack_user_id = ANY ($2)
             GROUP BY slack_user_id HAVING count(*) = 1) p
    ON CONFLICT (channel) DO UPDATE SET readers = excluded.readers, read_at = excluded.read_at
     WHERE a.read_at < excluded.read_at
    RETURNING cardinality(a.readers);
$$;

-- 0012의 함수에 방을 더함. 사람이 통과하는 repo:, team:, channel: 표지
CREATE OR REPLACE FUNCTION person_markings(person text) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    WITH RECURSIVE team AS (
        SELECT t.id, t.parent FROM public.link_member_of m JOIN public.obj_team t ON t.id = m.to_id
         WHERE m.from_id = $1 AND t.deleted_at IS NULL
        UNION
        SELECT t.id, t.parent FROM team JOIN public.obj_team t ON t.id = team.parent WHERE t.deleted_at IS NULL
    )
    SELECT ARRAY(SELECT repo FROM public.fresh_repo_access WHERE readers @> ARRAY[$1]
                 UNION ALL SELECT channel FROM public.fresh_channel_access WHERE readers @> ARRAY[$1]
                 UNION ALL SELECT id FROM team ORDER BY 1)
      FROM public.obj_person WHERE id = $1 AND active AND deleted_at IS NULL;
$$;

-- 0018의 함수에 방을 더함. 저장소처럼 그 팀이나 상위 팀의 방이고 재직 중인 구성원이 한 명이라도 들어 있는 것만 넣음
CREATE OR REPLACE FUNCTION team_markings(team text) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    WITH RECURSIVE up AS (
        SELECT t.id, t.parent, t.channel_id FROM public.obj_team t WHERE t.id = $1 AND t.deleted_at IS NULL
        UNION
        SELECT t.id, t.parent, t.channel_id FROM up JOIN public.obj_team t ON t.id = up.parent WHERE t.deleted_at IS NULL
    ), down AS (
        SELECT t.id FROM public.obj_team t WHERE t.id = $1 AND t.deleted_at IS NULL
        UNION
        SELECT t.id FROM down JOIN public.obj_team t ON t.parent = down.id WHERE t.deleted_at IS NULL
    ), members AS (
        SELECT array_agg(p.id) AS ids FROM down JOIN public.link_member_of m ON m.to_id = down.id
          JOIN public.obj_person p ON p.id = m.from_id WHERE p.active AND p.deleted_at IS NULL
    )
    SELECT ARRAY(
        SELECT a.repo FROM public.fresh_repo_access a
         WHERE a.repo IN (SELECT o.from_id FROM up JOIN public.link_repo_owned_by o ON o.to_id = up.id)
           AND a.readers && (SELECT ids FROM members)
        UNION ALL
        SELECT a.channel FROM public.fresh_channel_access a
         WHERE a.channel IN (SELECT 'channel:' || channel_id FROM up)
           AND a.readers && (SELECT ids FROM members)
        UNION ALL SELECT id FROM up ORDER BY 1)
     WHERE EXISTS (SELECT FROM up);
$$;

-- 0022의 함수에 방을 더함
CREATE OR REPLACE FUNCTION subject_markings(subject text) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT CASE
        WHEN starts_with($1, 'person:') THEN public.person_markings($1)
        WHEN starts_with($1, 'team:') THEN public.team_markings($1)
        WHEN $1 = 'svc:reconcile-ops' THEN ARRAY['security']
        WHEN $1 = 'svc:proposals' THEN ARRAY['data:customer', 'pii', 'security']
            || ARRAY(SELECT id FROM public.obj_repo UNION SELECT repo FROM public.repo_access UNION SELECT id FROM public.obj_team
                     UNION SELECT channel FROM public.channel_access ORDER BY 1)
    END;
$$;

-- 0012의 함수에 스레드를 더함. 방의 표지가 없는 스레드는 아무에게도 보이지 않음
CREATE OR REPLACE FUNCTION markings_complete(object text, markings text[]) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT CASE
        WHEN $2 IS NULL THEN false
        WHEN split_part($1, ':', 1) = 'thread' THEN EXISTS (SELECT FROM unnest($2) AS marking WHERE starts_with(marking, 'channel:'))
        WHEN split_part($1, ':', 1) NOT IN ('repo', 'pr', 'commit', 'check_run', 'finding', 'issue') THEN true
        WHEN EXISTS (SELECT FROM unnest($2) AS marking WHERE starts_with(marking, 'repo:')) THEN true
        WHEN EXISTS (SELECT FROM public.obj_issue WHERE id = $1 AND tracker = 'jira') THEN true
        ELSE EXISTS (SELECT FROM public.fresh_repo_access a JOIN public.obj_repo r ON r.id = a.repo
                      WHERE a.repo = public.object_repo($1) AND a.visibility = 'public'
                        AND r.visibility = 'public' AND r.deleted_at IS NULL)
    END;
$$;

REVOKE ALL ON FUNCTION save_channel_access(text, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION save_channel_access(text, text[], timestamptz) TO ontology_sync_slack;
