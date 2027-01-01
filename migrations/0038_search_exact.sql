-- 검색 엔진이 멈췄을 때 대소문자를 무시하고 같은 것을 찾는 인덱스. 규칙은 docs/design/search.md 「엔진이 멈췄을 때」
-- lower()는 leakproof가 아니라 행 보안 아래에서 인덱스를 못 탐. 같음 연산자는 leakproof이므로 대소문자를 무시하는 collation을 씀
CREATE COLLATION search_text (provider = icu, locale = 'und-u-ks-level2', deterministic = false);

-- btree는 긴 제목(2,704바이트)을 거부함
CREATE INDEX obj_alert_search_idx ON obj_alert USING hash (rule COLLATE search_text);
CREATE INDEX obj_bot_search_idx ON obj_bot USING hash (bot_id COLLATE search_text);
CREATE INDEX obj_doc_search_idx ON obj_doc USING hash (title COLLATE search_text);
CREATE INDEX obj_endpoint_search_idx ON obj_endpoint USING hash (route COLLATE search_text);
CREATE INDEX obj_incident_search_idx ON obj_incident USING hash (title COLLATE search_text);
CREATE INDEX obj_issue_search_idx ON obj_issue USING hash (title COLLATE search_text);
CREATE INDEX obj_issue_search_key_idx ON obj_issue USING hash (key COLLATE search_text);
CREATE INDEX obj_pull_request_search_idx ON obj_pull_request USING hash (title COLLATE search_text);
CREATE INDEX obj_repo_search_idx ON obj_repo USING hash (full_name COLLATE search_text);
CREATE INDEX obj_service_search_idx ON obj_service USING hash (name COLLATE search_text);
CREATE INDEX obj_team_search_idx ON obj_team USING hash (name COLLATE search_text);
CREATE INDEX obj_team_search_slug_idx ON obj_team USING hash (slug COLLATE search_text);
CREATE INDEX obj_unit_search_idx ON obj_unit USING hash (name COLLATE search_text);
