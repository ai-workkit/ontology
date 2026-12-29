-- 액션 기록 해시의 도메인 접두사를 조직 이름에 맞춤. 규칙은 docs/design/object-store.md 「액션 기록의 연쇄」
-- 검사는 지금 두 접두사를 모두 받지만 옛 접두사는 곧 지움. 연쇄는 다시 쓸 수 없어 옛 행이 남으면 검사할 수 없게 되므로, 행이 있으면 멈춤

DO $$ BEGIN
    IF EXISTS (SELECT FROM action_log) THEN
        RAISE EXCEPTION '앞 접두사로 해시한 액션 기록이 이미 있음';
    END IF;
END $$;

CREATE OR REPLACE FUNCTION action_log_hash(seq bigint, prev_hash bytea, ref uuid, digest bytea, kind text) RETURNS bytea
LANGUAGE sql IMMUTABLE
RETURN sha256('ai-workkit/action-log/v1\000'::bytea || int8send(seq) || prev_hash || uuid_send(ref) || digest || convert_to(kind, 'UTF8'));
