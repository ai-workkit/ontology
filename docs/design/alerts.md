# 서비스 지표와 경보

API와 수집기가 내는 지표, 그 지표로 울리는 경보. 요구는 `architecture.md` 「온콜 경보」, 규칙은 `docs/alerts/ontology.yaml`에 있음. DB와 Temporal의 경보는 bot-deploy에 있음.

## 지표

| 이름 | 종류 | 속성 | 내는 프로세스 |
|---|---|---|---|
| `ontology_api_requests_total` | 카운터 | `api`(`query`, `proposals`), `result`(`ok`, `failed`) | `api` |
| `ontology_api_request_duration_seconds` | 분포 | `api`(`query`, `proposals`), `route`, `code` | `api` |
| `ontology_execution_readback_failed_total` | 카운터 | `action` | `api` |
| `ontology_sync_lag_seconds` | 분포 | `source`, `type`, `result`(`ok`, `retry`) | `collector` |
| `ontology_inbox_backlog` | 게이지 | 없음 | `collector` |
| `ontology_inbox_reads_total` | 카운터 | `source` | `collector` |
| `ontology_access_stale_repos` | 게이지 | 없음 | `collector`(GitHub 수집기가 있을 때) |
| `ontology_index_lag_seconds` | 게이지 | 없음 | `indexer` |
| `ontology_reconcile_drift_total` | 카운터 | `source`, `type` | `collector reconcile` |
| `ontology_reconcile_runs_total` | 카운터 | `source`, `type`, `result`(`ok`, `failed`) | `collector reconcile` |
| `ontology_action_log_runs_total` | 카운터 | `task`(`export`, `backup`, `verify-export`), `result`(`ok`, `broken`, `failed`) | `action-log worker` |

- 오류 예산은 `ontology_api_requests_total`로 봄. `failed`는 5xx와 10초 초과. 네 시계열이 0에서 시작함. 분포의 시계열은 그 상태가 처음 나올 때 생겨, 첫 1분의 실패가 `rate`에 잡히지 않음(리허설에서 실패 20건이 4건으로 세어짐)
- `route`는 등록한 경로의 모양(`GET /v1/queries/{name}`)이라 값이 늘지 않음. `/healthz`, `/readyz`, 없는 경로는 세지 않음
- `api`는 가용성 목표가 질의와 제안을 따로 정해서 나눔. `/v1/proposals`로 시작하면 `proposals`, 나머지는 모두 `query`
- 부른 쪽이 응답 전에 끊은 요청은 `code`가 `499`이고 실패로 세지 않음. 대신 10초를 넘긴 뒤에 끊었으면 느린 요청이라 실패임
- 되읽기 실패는 실행기가 `failed`와 `readback_`으로 시작하는 이유로 보낸 것. 다시 보낸 기록은 세지 않고, 실행하기 전에 멈춘 실패도 세지 않음
- 반영 지연은 관문이 이벤트를 받은 때(`inbox.received_at`)부터 객체를 쓴 때까지. 쓰지 못한 시도도 `retry`로 세어 계속 실패하는 객체가 드러남. DB가 값을 거부해 건너뛴 객체는 세지 않음
- `ontology_index_lag_seconds`는 검색 색인에 반영하지 않은 가장 이른 변경의 나이. 없으면 0. 지표를 보낼 때마다 DB에서 읽어 색인기가 멈춰 있어도 늘고, 읽지 못하면 0이 아니라 빔. 여러 대가 같은 값을 냄
- `ontology_inbox_backlog`는 커서 뒤의 이벤트 수. 커서는 가장 느린 수집기를 따르므로 이 수만으로 어느 수집기가 밀렸는지 알 수 없음
- 두 게이지는 지표를 보낼 때마다 DB에서 셈. 수집이나 예약이 멈춰도 늘어남
- `ontology_action_log_runs_total`은 끝난 시도의 수. 값의 뜻은 `worm-export.md` 「매일 실행」
- 객체의 ID, 제목, 사람은 속성에 넣지 않음
- `job`과 `instance`는 속성의 이름으로 쓰지 않음. Prometheus가 `service.name`과 `service.instance.id`로 덮어씀

## 보내는 곳

- `OTEL_EXPORTER_OTLP_ENDPOINT`로 1분마다, 멈출 때 한 번 더 보냄. 비면 경고 로그를 남기고 보내지 않음. 나머지 `OTEL_*`는 `reconcile.md` 「설정」과 같음
- `service.name`은 `ontology-<프로세스>`. `collector reconcile`은 `ontology-reconcile`이고, `action-log worker`는 맡은 작업과 상관없이 `ontology-action-log`
- Prometheus에서의 이름은 표와 같음. `le`는 받는 길에 따라 `900`이나 `900.0`이라 규칙이 둘 다 받음

## 경보

| 이름 | 등급 | 조건 |
|---|---|---|
| `OntologyApiErrorBudgetBurn` | 호출 | 5xx와 10초 초과의 비율이 1시간과 5분 창에서 1.44%, 또는 6시간과 30분 창에서 0.6%를 넘고 긴 창의 실패가 5건을 넘음 |
| `OntologyReadbackFailed` | 호출 | `block_ip`, `promote_deploy`의 되읽기 실패가 한 시간 안에 있음 |
| `OntologyOpsSyncLate` | 호출 | `Alert`, `Incident`, `Deploy`에서 15분을 넘긴 시도가 10분 안에 있음 |
| `OntologyCollectorStopped` | 호출 | 운영 수집기가 15분 동안 읽지도 쓰지도 않음, 또는 `collector`의 지표가 없음. 5분 이어짐 |
| `OntologySyncLate` | 티켓 | 그 밖의 유형에서 목표의 3배(`Thread` 3분, 나머지 6분)를 넘긴 시도가 5%를 넘음. 30분 이어짐 |
| `OntologyAccessListStale` | 티켓 | 접근 목록을 1시간 넘게 맞추지 못한 저장소가 있음 |
| `OntologyIndexLate` | 티켓 | 검색 색인이 10분을 넘게 밀림 |
| `OntologyIndexerStopped` | 티켓 | 지난 7일 안에 나오던 색인기의 지표가 없음. 15분 이어짐 |
| `OntologyReconcileDriftHigh` | 티켓 | 하루 drift가 20 이상이고 앞 7일 중앙값의 5배를 넘음 |
| `OntologyReconcileStopped` | 티켓 | 주기의 세 배 동안 끝난 재대조가 없음, 또는 재대조의 지표가 없음 |
| `OntologyActionLogBroken` | 티켓 | 25시간 안에 `broken`이 있음 |
| `OntologyActionLogStopped` | 티켓 | 작업마다 25시간 동안 `ok`도 `broken`도 없음(처음 띄운 하루 동안은 `failed`가 있을 때만), 또는 그 작업의 지표가 없음. 1시간 이어짐 |

- 14.4배는 이틀, 6배는 닷새에 한 달 예산을 다 쓰는 속도. 짧은 창은 회복한 뒤에 경보를 빨리 끔
- 「5건 초과」와 「20 이상」은 요청이나 객체가 적을 때 한두 개로 울리지 않게 하는 값. 운영에서 잰 값이 아니라 다시 정할 수 있음
- 이벤트가 없으면 반영 지연이 없으므로 멈춘 수집기는 읽은 횟수로 봄. 출처 장애로 재시도가 차서 읽지 않는 동안은 시도가 세어져 울리지 않음
- 엔진이 문서 하나를 계속 거부해도 `OntologyIndexLate`가 울림. 어느 객체인지는 색인기의 로그 `검색 엔진이 문서를 거부함`에 있음
- `IpBlock`은 실행 기록과 같은 트랜잭션에서 써 반영 지연이 없음. 게이트웨이와의 대조가 멈춘 것은 `OntologyReconcileStopped`가 봄
- 액션 기록의 작업은 하루에 한 번 끝나 25시간을 봄. 예약보다 두 시간 넘게 늦으면 울리고, 그 안에 다시 시도해 성공하면 울리지 않음
- 액션 기록의 프로세스 셋 가운데 하나라도 띄우지 않으면 `OntologyActionLogStopped`가 계속 울림
- drift는 9일치 자료가 있어야 견줌. Prometheus의 보관 기간이 그보다 길어야 함

- 호출 경보마다 런북이 `docs/runbooks/`에 있음

## 확인

```sh
tools/alerts.sh   # promtool이 없으면 Docker로 돌림
```

- 경보마다 울리는 사례와 울리지 않는 사례가 `docs/alerts/*_test.yaml`에 있음
- `tools/rehearse/run.sh`는 실제 프로세스와 Prometheus로 호출 경보 넷을 울리고 런북의 명령을 실행한 뒤 복구까지 봄. 13분쯤 걸려 CI에서는 돌리지 않음. 기록은 `docs/runbooks/rehearsals.md`

| 안전장치 | 빼는 방법 | 실패하는 테스트 |
|---|---|---|
| 다시 보낸 실패와 실행 전의 실패 | 새 기록인지, 이유가 `readback_`인지 보지 않음 | `실패한_실행` |
| 첫 실패도 셈 | 0에서 시작하지 않음 | `TestMeasureSlow` |
| 끊긴 요청 | `499`로 바꾸지 않음 | `TestMeasure` |
| 실패한 시도의 지연 | 쓴 것만 셈 | `TestLag`, `워크플로` |
| 색인 지연이 멈춘 색인기와 거부된 행에서도 늘어남 | 시도할 때가 된 행만 셈 | `지연` |
| 색인 지연을 읽지 못하면 비움 | 0을 냄 | `TestIndex_NoLagWithoutDB` |
| 규칙의 임계값과 창 | 하나씩 바꿈 | `tools/alerts.sh` |
| 경보마다 두 사례 | 사례를 지움 | `TestEveryAlertHasBothCases` |
| 호출 경보마다 런북 | 표의 줄이나 절을 지움 | `TestEveryPageHasRunbook` |
| 규칙의 지표 이름 | 이름을 바꿈 | `TestMetricsExist` |
| 덮어쓰이는 속성 | 속성을 `job`으로 바꿈 | `TestLabelsAreNotReserved` |

## 한계

- 결과를 확정하지 못한 실행은 실행기가 보내지 않아 여기서 울리지 않음. 되읽지 못한 실행의 경보는 bot-guard의 몫
- 되읽기 실패를 센 뒤 지표를 보내기 전에 `api`가 강제로 죽으면 그 실패는 울리지 않음. 기록은 `Execution`에 남음
- 접근 목록과 달리 방의 구성원 목록(`경보 channels:`)은 로그로만 알림
- 반영 지연의 분포도 시계열이 처음 생길 때의 값은 잡히지 않음. 계속 실패하는 객체는 다음 시도에서 잡히지만, 처음 온 이벤트 하나가 늦게 써지고 끝나면 울리지 않음
- GitHub의 속도 제한을 기다리는 동안은 시도가 없어 `OntologySyncLate`가 늦게 울림
- 액션 기록의 워커가 지금까지 `ok`를 한 번만 센 뒤 같은 호스트 이름으로 다시 떠 1분 안에 또 끝내면, 값이 1에서 1이라 새 `ok`가 보이지 않음. 다음 `ok`까지 `OntologyActionLogStopped`가 잘못 울릴 수 있음
- `BotRun`은 inbox를 거치지 않아 반영 지연을 재지 않음

## 남은 것

| 항목 | 맡는 곳 |
|---|---|
| Collector가 지표를 받아 Prometheus에 넘기는 길, 규칙 파일을 읽히고 호출로 보내는 설정 | bot-deploy |
| `action-log`의 `export`, `verify-export`, `backup`의 종료 코드로 울리는 경보 | bot-deploy. 한 번 도는 작업이라 배포 도구가 봄 |
| `ontology_authz_denied_total`, `ontology_proposals_total` | 없음. 보는 경보가 없음 |
