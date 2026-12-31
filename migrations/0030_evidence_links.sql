-- 정의 차이에서 만든 초안(cmd/migrate-gen). 문장을 더할 수 있고 있는 문장은 고치지 않음

CREATE TABLE link_execution_created (
    from_id text NOT NULL,
    to_id text NOT NULL,
    props jsonb NOT NULL DEFAULT '{}',
    source_version text NOT NULL,
    observed_at timestamptz NOT NULL,
    PRIMARY KEY (from_id, to_id)
);

CREATE INDEX link_execution_created_to_id_idx ON link_execution_created (to_id);

CREATE TABLE link_proposal_evidence (
    from_id text NOT NULL,
    to_id text NOT NULL,
    props jsonb NOT NULL DEFAULT '{}',
    source_version text NOT NULL,
    observed_at timestamptz NOT NULL,
    PRIMARY KEY (from_id, to_id)
);

CREATE INDEX link_proposal_evidence_to_id_idx ON link_proposal_evidence (to_id);

-- 근거와 만든 객체의 링크는 기록에서 정해지므로 DB가 이음. 규칙은 docs/design/proposals.md 「근거와 만든 객체의 링크」
-- 이미 있는 링크는 그대로 둠

-- 제안 하나의 근거 가운데 links/proposal_evidence.yaml의 끝인 유형
CREATE FUNCTION link_evidence(proposal text) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    INSERT INTO public.link_proposal_evidence (from_id, to_id, source_version, observed_at)
    SELECT p.id, e.id, p.source_version, p.observed_at
      FROM public.obj_proposal p, unnest(p.evidence_refs || (p.params->>'evidence')) AS e (id)
     WHERE p.id = $1 AND split_part(e.id, ':', 1) = ANY ('{alert,endpoint,finding,incident,thread}')
    ON CONFLICT DO NOTHING
$$;

-- 실행 하나가 만든 객체. 이슈의 ID는 실행기가 모르므로 external_ref와 같은 key로 찾고, 처음 이은 것만 둠
CREATE FUNCTION link_created(execution text) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    INSERT INTO public.link_execution_created (from_id, to_id, source_version, observed_at)
    SELECT e.id, o.id, e.source_version, e.observed_at
      FROM public.obj_execution e JOIN public.obj_proposal p ON p.id = e.proposal
     CROSS JOIN LATERAL (
        SELECT i.id FROM public.obj_issue i WHERE p.action_type = 'create_issue' AND e.external_ref <> '' AND i.key = e.external_ref
        UNION ALL
        SELECT b.id FROM public.obj_ip_block b WHERE p.action_type = 'block_ip' AND b.id = 'ip_block:' || substr(p.id, length('proposal:') + 1)
        UNION ALL
        SELECT m.id FROM public.obj_mute m WHERE p.action_type = 'mute_alert' AND m.id = 'mute:' || substr(p.id, length('proposal:') + 1)
        ORDER BY 1 LIMIT 1) o
     WHERE e.id = $1 AND NOT EXISTS (SELECT FROM public.link_execution_created l WHERE l.from_id = e.id)
    ON CONFLICT DO NOTHING
$$;

CREATE FUNCTION link_action_record() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    CASE TG_TABLE_NAME
        WHEN 'obj_proposal' THEN PERFORM public.link_evidence(NEW.id);
        WHEN 'obj_execution' THEN PERFORM public.link_created(NEW.id);
        WHEN 'obj_issue' THEN PERFORM public.link_created(e.id) FROM public.obj_execution e WHERE e.external_ref = NEW.key;
    END CASE;
    RETURN NULL;
END $$;

REVOKE ALL ON FUNCTION link_evidence(text), link_created(text), link_action_record() FROM PUBLIC;

CREATE INDEX obj_issue_key_idx ON obj_issue (key);
CREATE INDEX obj_execution_external_ref_idx ON obj_execution (external_ref) WHERE external_ref <> '';

CREATE TRIGGER link_evidence AFTER INSERT ON obj_proposal FOR EACH ROW EXECUTE FUNCTION link_action_record();
-- 만든 객체는 실행 기록 뒤에 같은 트랜잭션에서 쓰므로 커밋할 때 이음
CREATE CONSTRAINT TRIGGER link_created AFTER INSERT ON obj_execution DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION link_action_record();
-- 이슈는 실행 기록보다 늦게 수집됨. 같은 때 커밋해 서로 못 본 둘도 이슈를 다음에 쓸 때 이어지도록 고칠 때마다 봄
CREATE TRIGGER link_created AFTER INSERT OR UPDATE ON obj_issue FOR EACH ROW WHEN (NEW.key <> '') EXECUTE FUNCTION link_action_record();

-- 이미 있는 기록을 이음
SELECT count(link_evidence(id)) FROM obj_proposal;
SELECT count(link_created(id)) FROM obj_execution;
