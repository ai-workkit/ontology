# 수집 지연

명령을 실행하는 곳은 [명령 준비](README.md#명령-준비).

늦는 동안 봇은 해소된 알림을 울리는 것으로, 새 배포를 없는 것으로 봄. 답에는 `stale`이 붙지만 제안의 근거가 틀릴 수 있음. 이벤트는 inbox에 30일 남으므로 수집이 살아나면 빠짐없이 따라잡음.

## OntologyOpsSyncLate

`Alert`, `Incident`, `Deploy`의 이벤트 가운데 받은 지 15분이 넘은 것이 있음. 수집기는 돌고 있음.

### 1. 무엇이 막혔는지

```promql
sum by (source, type, result) (increase(ontology_sync_lag_seconds_count[10m])) > 0
```

`retry`가 있으면 쓰지 못해 다시 하는 중임. 이유는 워크플로의 기다리는 활동에 있음(`LastFailure`)

```sh
temporal workflow describe --workflow-id collect-inbox
```

| 보이는 것 | 할 일 |
|---|---|
| 출처의 응답 5xx, 접속 실패 | 출처의 장애. 출처의 담당에게 알림. 살아나면 1분 안에 이어짐 |
| 출처의 응답 401, 403 | 토큰이 만료됐거나 권한이 빠짐. 토큰 파일을 바꿈. 다시 띄우지 않아도 읽음 |
| DB 오류 | DB의 경보와 런북을 봄 |
| `retry`가 없고 `ok`만 있음 | 밀린 것을 따라잡는 중. 2에서 줄어드는지 봄 |

### 2. 얼마나 밀렸는지

```sql
-- runtime
SELECT source, count(*) AS events, min(received_at) AS oldest
  FROM inbox WHERE id > (SELECT last_id FROM inbox_cursor WHERE consumer = 'ontology') AND state = 'stored' GROUP BY source ORDER BY oldest
```

- 커서는 가장 늦은 이벤트 앞에 멈춰 있어 이미 쓴 이벤트도 함께 셈. 한 출처가 막혀도 다른 출처는 계속 써짐
- **커서를 손으로 옮기지 않음.** 건너뛴 이벤트의 객체는 다음 재대조까지 틀린 채로 남음

### 3. 회복 확인

밀린 수가 0이 되고 경보는 마지막 늦은 이벤트에서 10분 뒤에 꺼짐

```promql
ontology_inbox_backlog
```

## OntologyCollectorStopped

수집기가 이벤트를 읽지도 쓰지도 않음. 알림에 `source`가 있으면 그 수집기만, 없으면 `collector` 프로세스의 지표가 모두 없음.

1. `collector`가 떠 있는지 봄. 시작하자마자 끝나면 마지막 로그 `수집기를 멈춤:`에 이유가 있음. 설정이 비었거나 DB, Temporal에 닿지 못한 것
2. 떠 있으면 Temporal의 경보를 보고, 위의 `temporal workflow describe`로 워크플로가 `Running`인지 봄. 끝났거나 없으면 `collector`를 다시 띄움. 다시 띄우면 워크플로를 새로 시작하고 커서부터 이어 감
3. 떠 있고 이벤트도 처리하는데 지표만 없으면 로그에서 `지표를 보내지 못함`을 찾음. Collector나 Prometheus의 장애로, 수집은 멈추지 않은 것
4. 배포한 직후부터면 앞 버전으로 되돌림
5. 다시 뜨면 이 경보는 지표가 들어오는 대로 꺼짐. 멈춘 동안의 이벤트가 늦게 써지면서 `OntologyOpsSyncLate`가 울릴 수 있음. 2의 밀린 수가 줄고 있으면 기다림
