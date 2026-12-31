-- 정의 차이에서 만든 초안(cmd/migrate-gen). 문장을 더할 수 있고 있는 문장은 고치지 않음

ALTER TABLE obj_proposal ADD COLUMN "attachments" jsonb;

ALTER TABLE obj_proposal ADD COLUMN "param_order" text[];

ALTER TABLE obj_proposal ADD COLUMN "traceparent" text;
