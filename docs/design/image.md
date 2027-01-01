# 서비스 이미지

- 이미지 하나에 `api`, `collector`, `indexer`, `retention`, `action-log`가 들어 있음. 무엇으로 돌지는 배포가 명령으로 정함
  - 정의(`/definitions`)와 마이그레이션(`/migrations`)이 실행 파일과 같은 커밋이어야 해서 나누지 않음
  - 이미지에 비밀값이 없음. 권한은 프로세스마다 주는 DB 역할과 키 파일이 가름
- 기반은 bot-runtime과 같은 `distroless/static`. 시스템 인증서와 시간대 자료만 있고 셸이 없음. 다이제스트로 고정함
- 사용자 65532. 루트 파일 시스템을 읽기 전용으로 둬도 됨. 예외는 아래 「볼륨」
- `linux/amd64`, `linux/arm64`. 실행 파일은 이미지 밖에서 교차 컴파일하고 `Dockerfile`은 복사만 해서 에뮬레이션이 필요 없음
- `ONTOLOGY_DEFINITIONS_DIR`는 이미지가 `/definitions`로 정함
- 사람이 쓰는 CLI(`ontology`, `cmd/mapping`)와 개발 도구(`cmd/migrate-gen`, `cmd/grants-gen`)는 넣지 않음

```sh
tools/image/build.sh arm64 --load -t ontology:dev   # 이 기계에서 쓸 이미지
tools/image/check.sh                                # 두 아키텍처를 만들어 검사하고 지움
```

발행하는 워크플로는 없음. `.github/workflows/image.yml`은 `check.sh`만 실행함

## 명령과 DB 역할

값의 형식과 규칙은 오른쪽 끝의 문서에 있음. 여기에는 명령마다 필요한 이름만 적음

계속 도는 것. 신호(`SIGTERM`)를 받으면 끝남

| 명령 | DB 접속과 역할 | 필수 | 있으면 쓰는 것 | 문서 |
|---|---|---|---|---|
| `/api` | `ONTOLOGY_API_DATABASE_URL`: `ontology_api` | `ONTOLOGY_API_LISTEN_ADDRESS`, `ONTOLOGY_SLACK_WORKSPACE`, `ONTOLOGY_ROLES_FILE`, `ONTOLOGY_CALLER_KEYS_FILE`, `ONTOLOGY_ACTION_CONFIG_FILE`, `ONTOLOGY_BOT_KEYS_FILE`, `ONTOLOGY_APPROVAL_URL`, `ONTOLOGY_APPROVAL_KEY_FILE` | `OPENSEARCH_*`, `OTEL_*` | `query.md` |
| `/collector` | `ONTOLOGY_DATABASE_URL`: `ontology_sync`<br>`INBOX_DATABASE_URL`: bot-runtime DB. 아래 「아직 없는 것」 | `GITHUB_APP_*`, `ISSUE_*`, `TEMPORAL_*` | `SLACK_*`, `ALERTMANAGER_*`, `INCIDENT_FILE`, `DEPLOY_FILE`, `OTEL_*` | `collector.md` |
| `/collector reconcile` | `ONTOLOGY_DATABASE_URL`: `ontology_sync`<br>`ONTOLOGY_API_DATABASE_URL`: `ontology_api`. `GATEWAY_BLOCKLISTS`가 있을 때만 | `GITHUB_APP_*`, `ISSUE_*`, `TEMPORAL_*` | `ALERTMANAGER_*`, `INCIDENT_FILE`, `DEPLOY_FILE`, `OPSBOARD_*`, `GATEWAY_BLOCKLISTS`, `OTEL_*` | `reconcile.md` |
| `/collector botrun` | `ONTOLOGY_DATABASE_URL`: `ontology_sync` | `OTLP_LISTEN_ADDRESS` | | `collect-botrun.md` |
| `/indexer` | `ONTOLOGY_DATABASE_URL`: `ontology_derive` | `OPENSEARCH_URL` | `OPENSEARCH_USERNAME`, `OPENSEARCH_PASSWORD`, `OTEL_*` | `search.md` |
| `/retention worker` | `PG*`: `ontology_derive` | `TEMPORAL_*` | | `object-store.md` |
| `/action-log worker export` | `PG*`: DB 소유자. 아래 「아직 없는 것」 | `ACTION_LOG_WORM_BUCKET`, `AWS_*`, `TEMPORAL_*` | `OTEL_*` | `worm-export.md` |
| `/action-log worker verify-export` | 없음 | 위와 같음 | `OTEL_*` | `worm-export.md` |
| `/action-log worker backup` | `PG*`: DB 소유자. 아래 「아직 없는 것」 | `ACTION_LOG_BODY_BUCKET`, `AWS_*`, `TEMPORAL_*` | `OTEL_*` | `worm-export.md` |

한 번 하고 끝나는 것

| 명령 | DB 접속과 역할 | 필수 | 있으면 쓰는 것 | 문서 |
|---|---|---|---|---|
| `/collector access` | `ONTOLOGY_DATABASE_URL`: `ontology_sync` | `GITHUB_APP_*` | | `markings.md` |
| `/collector slack-access` | 위와 같음 | `SLACK_*` | | `collect-slack.md` |
| `/collector idp` | 위와 같음 | `IDP_GROUP_FILE` | | `collector-idp.md` |
| `/collector doc` | 위와 같음 | `DOC_EXPORT_FILE`, `DOC_REPO`, `DOC_MARKINGS` | `DOC_ROOT` | `collector-doc.md` |
| `/collector mapped` | 위와 같음 | `MAPPING_FILE`, `MAPPING_RECORDS_FILE` | | `mapping.md` |
| `/collector endpoint` | `ONTOLOGY_DATABASE_URL`: `ontology_sync`<br>`ONTOLOGY_DERIVE_DATABASE_URL`: `ontology_derive` | `ENDPOINT_EXPORT_DIR` | | `collector-endpoint.md` |
| `/collector reconcile-issue` | `ONTOLOGY_DATABASE_URL`: `ontology_sync` | `ISSUE_*` | | `collect-issue.md` |
| `/collector reconcile-ops` | `ONTOLOGY_DATABASE_URL`: `ontology_sync`. `GATEWAY_BLOCKLISTS`만 있으면 필요 없음<br>`ONTOLOGY_API_DATABASE_URL`: `ontology_api`. `GATEWAY_BLOCKLISTS`가 있을 때만 | `ALERTMANAGER_*`, `INCIDENT_FILE`, `DEPLOY_FILE`, `OPSBOARD_*`, `GATEWAY_BLOCKLISTS` 가운데 하나 이상 | | `collect-ops.md` |
| `/collector outcome` | `ONTOLOGY_OUTCOME_DATABASE_URL`: `ontology_api` | | | `outcomes.md` |
| `/collector outcome export` | `ONTOLOGY_ANALYST_DATABASE_URL`: `ontology_analyst` | | | `outcomes.md` |
| `/indexer reindex` | `ONTOLOGY_DATABASE_URL`: `ontology_derive` | `OPENSEARCH_URL` | `OPENSEARCH_USERNAME`, `OPENSEARCH_PASSWORD` | `search.md` |
| `/retention run` | `PG*`: `ontology_derive` | | | `object-store.md` |
| `/action-log export`, `verify-export`, `backup` | `worker`와 같음 | `worker`에서 `TEMPORAL_*`을 뺀 것 | | `worm-export.md` |
| `/action-log verify` | `PG*`: DB 소유자 | | | `object-store.md` |
| `/action-log restore` | `PG*`: DB 소유자 | `ACTION_LOG_WORM_BUCKET`, `AWS_*`. `-bodies`면 `ACTION_LOG_BODY_BUCKET`도 | | `worm-export.md` |

묶어 적은 이름

| 이름 | 뜻 |
|---|---|
| `GITHUB_APP_*` | `GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID`, `GITHUB_APP_PRIVATE_KEY_FILE` 셋 모두 |
| `ISSUE_*` | GitHub(`ISSUE_GITHUB_REPOS`, `ISSUE_GITHUB_TOKEN_FILE`)이나 Jira(`ISSUE_JIRA_URL`, `ISSUE_JIRA_PROJECTS`, `ISSUE_JIRA_TOKEN_FILE`, Cloud면 `ISSUE_JIRA_USER`도) 가운데 하나 이상. 둘 다 비면 수집기가 시작하지 않음 |
| `SLACK_*` | `SLACK_TEAM`, `SLACK_TOKEN_FILE`. `SLACK_TEAM`이 비면 수집기가 스레드를 읽지 않음 |
| `ALERTMANAGER_*` | `ALERTMANAGER_URL`, `ALERTMANAGER_SECURITY_MATCHER`. `ALERTMANAGER_TOKEN_FILE`은 비어도 됨 |
| `OPSBOARD_*` | `OPSBOARD_ALERTS_DB`, `OPSBOARD_SECURITY_MATCHER` |
| `TEMPORAL_*` | `TEMPORAL_ADDRESS`, `TEMPORAL_NAMESPACE`, `TEMPORAL_TLS_*`. 비어도 시작 오류가 아니라 SDK의 기본값(`localhost:7233`, `default`)으로 접속함 |
| `PG*` | `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGSSLMODE`, `PGSSLROOTCERT`, `PGPASSFILE`. 비어도 시작 오류가 아니라 pgx의 기본값으로 접속함 |
| `AWS_*` | `AWS_ENDPOINT_URL_S3`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`. 사설 CA면 `AWS_CA_BUNDLE` |
| `OTEL_*` | `OTEL_EXPORTER_OTLP_ENDPOINT`. 비면 경고 로그를 남기고 지표를 보내지 않음 |

- `_DATABASE_URL`에는 비밀번호를 적지 않고 `passfile=<파일>`로 줌
- `ontology_sync`에는 자기 권한이 없음. 수집기가 트랜잭션마다 `SET LOCAL ROLE ontology_sync_<출처>`로 하나를 고름. 역할은 bot-deploy `sql/roles/create/ontology.sql`이 만듦
- 마이그레이션은 이미지의 실행 파일이 아니라 `bot-migrate`가 DB 소유자 `ontology`로 `/migrations`를 적용함
- 사설 CA로 서명한 `https` 상대(OpenSearch, OTel Collector 등)는 `SSL_CERT_FILE`에 그 CA를 적어 믿게 함. Go가 이미지의 `/etc/ssl/certs`도 함께 읽어 GitHub과 Slack의 인증서는 그대로 확인됨
- 설정이 빠지면 이름이나 까닭을 표준 오류에 적고 끝남. 종료 코드는 1. `action-log`는 2, 수집기의 `access`, `slack-access`, `idp`, `doc`, `mapped`는 3
- 모르는 인자는 2. `--help`는 따로 없고 모르는 인자로 다룸

## 포트와 준비 상태

| 명령 | 듣는 주소 | 검사 |
|---|---|---|
| `/api` | `ONTOLOGY_API_LISTEN_ADDRESS` | `GET /healthz`, `GET /readyz` |
| `/collector botrun` | `OTLP_LISTEN_ADDRESS` | 없음. 포트가 열리는지만 볼 수 있음 |

나머지는 듣는 포트가 없고, 이미지에 셸이 없어 `exec` 검사도 쓸 수 없음. 도는 중의 장애는 `alerts.md`의 경보로 봄

## 볼륨

- 키, 토큰, 설정 파일은 65532가 읽을 수 있게 붙임
- `OPSBOARD_ALERTS_DB`의 폴더만 쓸 수 있어야 함(`collect-ops.md`). SQLite의 WAL이라 읽을 때도 옆에 파일을 만듦. 나머지 명령은 파일을 쓰지 않음

## 아직 없는 것

- `INBOX_DATABASE_URL`의 역할. `inbox`와 `inbox_cursor`의 `SELECT`, `inbox_cursor`의 `UPDATE (last_id)`가 필요한데(`collector.md` 「설정」), 이 권한만 가진 로그인 역할이 bot-deploy의 역할 SQL과 bot-runtime의 마이그레이션에 없음. 수집기를 배포하기 전에 만들어야 함
- `ontology_export`와 `ontology_backup`의 권한. 역할은 bot-deploy가 만들지만 이 저장소의 `migrations/`가 아직 권한을 주지 않음. 줄 것은 `worm-export.md` 「권한」
- 발행과 배포. 이미지 이름, 태그, 차트는 정하지 않음

## 확인

`tools/image/check.sh`. 두 아키텍처의 이미지를 차례로 만들고, 끝나면 만든 태그와 `bin/image`를 지움

- 두 이미지의 아키텍처와 사용자, 든 파일(실행 파일 다섯, 정의, 마이그레이션), 셸이 없는 것, 시스템 인증서가 있는 것
- 이 기계의 아키텍처로 네트워크 없이, 읽기 전용 루트에서, 커널 권한을 모두 뺀 채 실행함
  - 실행 파일마다 설정 없이 띄워 종료 코드와 오류의 말
  - `/api`를 설정을 채워 띄워 이미지에 든 정의를 읽고 포트를 여는 것, `SIGTERM`에 0으로 끝나는 것
- 보지 않는 것: 다른 아키텍처의 실행, DB·Temporal·OpenSearch에 붙은 동작, 마이그레이션의 적용
