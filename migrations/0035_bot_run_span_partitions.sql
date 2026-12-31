-- 받은 봇 실행 span의 월 파티션. 시작한 달이 보관 기간을 넘기면 정리 작업이 지움. 규칙은 docs/design/object-store.md 「월 파티션과 보관 기간」
SELECT partition_by_month('bot_run_span', 'started_at');

-- 새로 만든 부모 표에는 권한이 따라오지 않음. 0009와 같은 권한
GRANT SELECT, INSERT ON bot_run_span TO ontology_sync_botrun;
