-- 색인기의 권한. 색인기는 ontology_derive로 접속함. 객체는 이미 읽을 수 있고, 아웃박스에 넣는 것은 트리거뿐임
GRANT SELECT, DELETE, UPDATE (attempts, due_at) ON search_outbox TO ontology_derive;
