# API 오류 예산

명령을 실행하는 곳은 [명령 준비](README.md#명령-준비).

## OntologyApiErrorBudgetBurn

질의나 제안 API의 실패(5xx, 10초 초과)가 한 달 오류 예산을 이틀에서 닷새 안에 다 쓸 속도로 나고 있음.

- 알림의 `api`가 `query`면 봇의 근거 조회, 방 게시 확인, 사람 화면이 실패함. 확인하지 못한 게시는 거절되므로 정보가 새지는 않음
- `proposals`면 봇의 제안과 승인, 실행 결과의 기록이 실패함. 실행기는 기록하지 못한 결과를 다시 보냄

### 1. 어디서 실패하는지

```promql
sum by (route, code) (
  (ontology_api_request_duration_seconds_count{code=~"5.."} unless ontology_api_request_duration_seconds_count{code=~"5.."} offset 15m)
  or increase(ontology_api_request_duration_seconds_count{code=~"5.."}[15m])
) > 0
```

```promql
sum by (instance, api) (increase(ontology_api_requests_total{result="failed"}[15m])) > 0
```

첫 질의의 앞줄은 15분 안에 처음 나온 상태를 셈. `increase`만 쓰면 그 실패가 0으로 나옴

`api`의 `/readyz`를 부르고 오류 로그(`"level":"ERROR"`)를 봄. 접속 오류의 원인은 로그의 `error`에 있음

| 보이는 것 | 할 일 |
|---|---|
| 모든 경로가 503이고 `/readyz`도 503 | DB에 닿지 못함. 2 |
| 인스턴스 하나만 실패 | 그 인스턴스를 다시 띄움 |
| 한 경로만 504 `query_timeout` | 느린 질의. 3 |
| 배포한 직후부터 실패 | 앞 버전으로 되돌림. 마이그레이션이 있었으면 bot-deploy의 되돌리기 절차 |
| 5xx가 없음 | 10초를 넘긴 응답임. 3 |

### 2. DB에 닿지 못함

- DB의 경보가 함께 울렸으면 그 런북이 먼저임. `api`는 DB가 돌아오면 다시 띄우지 않아도 이어짐
- DB가 살아 있으면 연결을 봄. `api` 하나가 쓰는 연결은 열 개까지

```sql
-- ontology
SELECT usename, state, wait_event_type, count(*), max(clock_timestamp() - state_change) AS longest
  FROM pg_stat_activity WHERE backend_type = 'client backend' GROUP BY 1, 2, 3 ORDER BY 4 DESC LIMIT 15
```

- 로그가 `password authentication failed`면 비밀값을 바꾼 뒤 `api`를 다시 띄우지 않은 것
- `/readyz`의 로그가 행 보안이 꺼졌다고 하면 되살리기 전까지 요청을 받게 하지 않음. 표지가 없는 사람에게 비공개 객체가 보일 수 있음

### 3. 느린 질의

```sql
-- ontology
SELECT pid, usename, clock_timestamp() - query_start AS running, wait_event_type, left(query, 80) AS query
  FROM pg_stat_activity WHERE backend_type = 'client backend' ORDER BY query_start LIMIT 10
```

- 모든 질의에는 기한이 있어 스스로 끝남. 같은 저장된 질의가 되풀이되면 그 질의를 부르는 봇을 bot-runtime에서 멈춤
- 잠금을 기다리면 잠금을 쥔 트랜잭션이 마이그레이션이나 재처리(`ontology resync`)인지 봄

### 4. 회복 확인

`/readyz`가 200이고 아래의 비율이 0.001보다 작음. 경보는 회복한 뒤 5분쯤에 꺼지고, 6시간 창으로 울린 것은 30분쯤 걸림

```promql
ontology:api:bad_ratio:rate5m
```

- 실행 결과를 기록하지 못한 동안이 있으면 실행기가 다시 보냈는지 확인함. 승인됐는데 실행이 없는 제안이 줄어야 함
- 한 달 예산을 다 썼으면 기능 배포를 멈춤(`architecture.md` 「가용성 목표」)
