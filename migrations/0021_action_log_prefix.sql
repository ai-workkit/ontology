-- 액션 기록 해시의 도메인 접두사를 조직 이름에 맞춤. 규칙은 docs/design/object-store.md 「액션 기록의 연쇄」
-- 앞 접두사로 만든 행은 새 함수로 검사하면 어긋나므로, 행이 있으면 멈춤

DO $$ BEGIN
    IF EXISTS (SELECT FROM action_log) THEN
        RAISE EXCEPTION '앞 접두사로 해시한 액션 기록이 이미 있음';
    END IF;
END $$;

CREATE OR REPLACE FUNCTION action_log_hash(seq bigint, prev_hash bytea, ref uuid, digest bytea, kind text) RETURNS bytea
LANGUAGE sql IMMUTABLE
RETURN sha256('ai-workkit/action-log/v1\000'::bytea || int8send(seq) || prev_hash || uuid_send(ref) || digest || convert_to(kind, 'UTF8'));
