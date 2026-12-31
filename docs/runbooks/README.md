# 서비스 호출 경보 런북

호출을 받으면 알림 제목의 경보 이름을 아래 표에서 찾아 그 절차를 따름. 경보의 조건은 [서비스 지표와 경보](../design/alerts.md), DB와 Temporal의 런북은 bot-deploy의 `docs/runbooks/`에 있음.

| 경보 | 런북 |
|---|---|
| `OntologyApiErrorBudgetBurn` | [API 오류 예산](api-errors.md#ontologyapierrorbudgetburn) |
| `OntologyReadbackFailed` | [되읽기 실패](readback-failed.md#ontologyreadbackfailed) |
| `OntologyOpsSyncLate` | [수집 지연](sync-late.md#ontologyopssynclate) |
| `OntologyCollectorStopped` | [수집기 멈춤](sync-late.md#ontologycollectorstopped) |

여러 경보가 함께 오면 DB와 Temporal의 경보, `OntologyReadbackFailed`, 나머지 순서로 봄.

## 명령 준비

- `sql` 명령은 첫 줄의 `-- ontology`나 `-- runtime`이 가리키는 DB의 주 서버에서 superuser로 실행함. 접속하는 방법은 bot-deploy `docs/runbooks/postgres/README.md` 「명령 준비」. 서비스의 역할로는 행 보안 때문에 빠진 행이 보이지 않음
- `promql` 명령은 Prometheus의 질의 화면에 넣음
- `temporal` 명령은 네임스페이스 `ontology`로 접속한 곳에서 실행함
- 결과에는 비공개 저장소의 이름과 IP 대역이 나올 수 있음. 공개된 방에 붙이지 않음

## 리허설

`tools/rehearse/run.sh`가 네 경보의 장애를 만들고, 이 폴더의 `sql`, `promql`, `temporal` 명령을 그대로 실행하고, 복구한 뒤 경보가 꺼지는지 봄. 기록은 [리허설과 장애 기록](rehearsals.md)에 남김.
