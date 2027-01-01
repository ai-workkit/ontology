# 저장된 질의

- 이슈: #28, #35. 근거: ADR-0003, `architecture.md` 「질의」
- 코드: `queries/`(정의), `schema/query.v1.json`(형식), `defs/query.go`(읽기, 파라미터), `api/stored.go`(처리기). 문장을 만들고 거르는 코드는 `POST /v1/query`와 같음(`api/plan.go`)
- 요청과 응답 형식의 원본은 `api/openapi.yaml`

봇은 질의의 이름과 파라미터만 보냄. 유형, 조건, 링크, 응답의 속성, 상한은 정의 파일이 정하고 PR로 바꿈.

## `GET /v1/queries/{이름}`

```text
GET /v1/queries/slow-endpoints?min_hours=48
Authorization: Bearer <wltoken.v1>
```

```json
{"objects": [{"type": "Endpoint", "id": "endpoint:api/GET /orders/{id}", "observed_at": "2026-12-25T03:00:00Z", "stale": false,
  "properties": {"service": "api", "method": "GET", "route": "/orders/{id}", "slow_hours_14d": 61, "req_per_h": 812, "error_rate": 0.01}}], "next": ""}
```

1. 토큰을 검증하고 `scope`가 `query`이며 `queries`에 이 이름이 있는지 봄
2. 주체를 정함. 요청자가 있으면 그 사람, 예약 실행이면 소유 팀. 봇의 `data_scope`로 표지를 좁힘(`authz.md` 「봇이 읽을 때」)
3. 파라미터를 정의와 견주고 조건에 넣음. 값은 SQL의 매개변수로만 넘어감
4. 자유 질의와 같은 문장과 거름으로 읽음

- 파라미터는 이름마다 쿼리 파라미터 하나. 정의에 없는 이름, 겹친 이름, 빠진 필수 파라미터는 400. 조건, SQL, 주체, 상한을 넣을 자리가 없음. 본문은 읽지 않음
- 응답의 모양은 `POST /v1/query`의 객체 응답과 같고 `properties`에는 정의의 `properties`에 적은 속성만 있음. `next`는 늘 빈 글자
- 볼 수 없는 객체는 시작, 중간, 끝, 상한의 판단에서 모두 빠짐. 빠진 것이 있는지와 그 수는 알려 주지 않음
- 호출자 서명으로는 부르지 못함. 사람 화면은 `POST /v1/query`를 씀

| 상태 | `code` | 때 | 부르는 쪽 |
|---|---|---|---|
| 400 | `bad_request` | 파라미터가 정의와 다름. `reason`이 붙음 | 요청을 고침 |
| 401 | `unauthorized` | 토큰이 없거나 틀리거나 만료됨 | 새 토큰 |
| 403 | `query_not_allowed` | 토큰의 `queries`에 없는 이름, `propose` 범위의 토큰, 예약 실행이 아닌데 요청자가 없음 | 봇 정의를 고침 |
| 403 | `unknown_subject` | 모르는 요청자나 퇴사자 | 다시 부르지 않음 |
| 404 | `unknown_query` | 토큰에는 있지만 정의가 없음 | 등록부와 `queries/`를 맞춤 |
| 422 | `too_many_objects` | 결과가 `max_objects`를 넘음. 갈래가 있으면 갈래마다의 객체를 더한 수. 일부도 주지 않음 | 파라미터로 좁힘 |
| 503 | `query_unavailable` | 그 밖의 오류 | 다시 불러도 됨 |
| 504 | `query_timeout` | `timeout_seconds`를 넘음 | 파라미터로 좁힘 |

- 503과 504의 원인은 로그 `질의하지 못함`에 질의의 이름과 함께 남음. 파라미터의 값과 주체는 적지 않음

## 정의의 형식

`queries/<name>.yaml` 하나에 질의 하나.

```yaml
api_version: query.v1
name: slow-endpoints
description: 최근 14일에 p50이 300ms 이상이던 시간이 많은 엔드포인트. 이슈 제안을 기다리거나 그 이슈가 열려 있는 것은 뺌
params:
  - {name: min_hours, type: int, min: 1, max: 336, default: 24, description: 느린 시간 수의 하한}
type: Endpoint
where: ['slow_hours_14d>={min_hours}']
without:
  - - {link: proposal_evidence, reverse: true, where: [action_type=create_issue, status=approved]}
  # 나머지 셋은 queries/slow-endpoints.yaml
order: -slow_hours_14d
properties: [service, method, route, slow_hours_14d, req_per_h, error_rate]
max_objects: 500
timeout_seconds: 5
```

| 필드 | 뜻 |
|---|---|
| `name` | `^[a-z][a-z0-9-]{0,63}$`. 파일 이름과 같음. bot-guard 프록시가 받는 이름과 같은 규칙. `search`는 쓰지 못함(`search.md` 「질의 API」) |
| `params` | 없으면 파라미터를 받지 않음. `default`가 없으면 필수. 이름은 `^[a-z][a-z0-9_]{0,31}$` |
| `type`, `where`, `follow`, `order` | `query.md`의 같은 필드와 같은 뜻 |
| `without` | 시작 유형의 객체에서 뺄 것. 아래 「이어진 것을 빼기」 |
| `branches` | 여러 유형으로 퍼지는 질의. 아래 「갈래」. `follow`, `order`, `properties`와 함께 쓰지 못함 |
| `properties` | 응답에 넣을 속성. `branches`가 없으면 필수. 가림 속성과 공통 속성은 적지 못함 |
| `max_objects` | 결과의 상한. 1에서 10,000. 필수 |
| `timeout_seconds` | 시간의 상한. 1에서 10. 필수. 권한을 정하는 시간과 연결을 기다린 시간도 듦 |

### 이어진 것을 빼기

`without`은 경로의 목록이고 경로는 링크를 차례로 적은 목록. 어느 경로든 끝까지 이어진 객체가 있으면 시작 객체를 뺌.

- 단계의 `link`, `reverse`, `to`, `where`는 `follow`와 같은 뜻. `depth`와 `<유형>.<속성>` 조건은 쓰지 못하고 `where`에 파라미터를 넣지 못함
- 단계에 다시 `without`을 적으면 그 단계의 객체에서 이어진 것이 없을 때만 지나감
- 경로와 단계는 각각 4개까지. `POST /v1/query`에는 없음. 요청이 여러 경로를 겹쳐 비싼 문장을 만들지 못하게 정의에만 둠
- 부르는 쪽에게 보이는 객체와 링크만 지나감. 볼 수 없는 객체 때문에 빠지면 그 객체가 있다는 것이 드러남

### 갈래

`branches`는 시작 객체에서 차례로 넓혀 가는 갈래의 목록. 한 번 불러 유형이 다른 객체를 함께 받음. 응답의 객체에는 어느 갈래의 것인지 `branch`가 붙음.

```yaml
branches:
  - name: services
    via:
      - {link: alert_on, to: Service}
      - {from: endpoints, link: endpoint_of}
    properties: [name, tier]
```

| 필드 | 뜻 |
|---|---|
| `name` | 갈래의 이름. 응답의 `branch` |
| `via` | 이 갈래에 닿는 길. 여럿이면 합집합이고 닿는 유형이 같아야 함 |
| `via[].from` | 떠나는 갈래. 앞에 적은 것만. 없으면 시작 객체 |
| `via[].link`, `reverse`, `to`, `depth`, `where` | `follow`와 같은 뜻 |
| `via[].depth_param` | `depth`를 이 `int` 파라미터의 값으로 정함. `min`이 1 이상이어야 함 |
| `via[].before_start` | 닿은 객체의 `property`가 시작 객체의 `start`와 그 `hours`시간 전 사이. 양 끝을 포함하고 어느 쪽이든 비면 들지 않음 |
| `properties` | 응답에 넣을 속성. 없으면 지나가기만 하고 응답에 넣지 않음 |
| `rank` | 닿은 링크가 많은 순서로 늘어놓고 그 링크를 근거로 붙임. 아래 「순위와 근거」 |

- 단계의 상한은 둘. 링크 하나의 `depth`는 자유 질의와 같은 4, 정의 하나가 건너는 수의 합은 16. 넘는 정의가 있으면 API가 시작하지 않고, `depth_param`은 파라미터의 `max`로 셈
- 단계마다 겹친 객체를 지우고 `depth`번에서 끝나므로 고리가 있어도 멈춤. 고리 위에 있으면 떠난 객체 자신도 닿은 것에 듦
- 같은 객체가 여러 갈래에 있으면 갈래마다 한 번씩 나옴. 순서는 갈래를 적은 순서, 그 안에서는 ID 순서(`rank`가 있으면 순위)
- `POST /v1/query`에는 없음. 자유 질의의 상한은 4단계 그대로

### 순위와 근거

```yaml
  - name: people
    via: [{from: recent, link: authored, reverse: true, where: ['active=true']}]
    properties: [display_name]
    rank: {top: 3, evidence: 5, latest: merged_at}
```

| 필드 | 뜻 |
|---|---|
| `top` | 앞의 몇 개만 남김(1~100). 뒤 갈래도 남은 것에서만 떠남. 없으면 모두 |
| `evidence` | 객체마다 응답에 넣을 링크의 수(1~10). 필수 |
| `latest` | 떠난 객체의 이 시각이 늦은 링크부터 넣음. 없으면 `via`를 적은 순서, 그 안에서는 ID 순서 |

```json
{"branch":"people","type":"Person","id":"person:2","properties":{"display_name":"이름"},
 "evidence":{"total":7,"links":[{"link":"authored","id":"pr:R_1#16","properties":{}}]}}
```

- 순서는 닿은 링크의 수가 많은 쪽, 같으면 앞에 적은 `via`로 닿은 쪽, 그다음 ID
- `total`은 이 객체에 닿은 링크의 수. 부르는 쪽에게 보이는 객체에서 온 것만 셈
- `rank`가 있는 갈래에는 `depth`, `depth_param`, `before_start`를 쓰지 못하고 `via`의 링크가 서로 달라야 함. 같은 링크를 두 번 세지 않기 위함

파라미터의 형

| `type` | 받는 값 | 쓸 수 있는 속성 |
|---|---|---|
| `string` | 1~128바이트의 `[A-Za-z0-9._-]` | `string`, `enum` |
| `int` | `min` 이상 `max` 이하의 정수. `min`과 `max`는 필수 | `int`, `float`, `string` |

- `string`의 글자는 bot-guard 프록시가 쿼리 값으로 보내는 글자와 같음. 조건의 연산자(`=`, `>` 등)가 들 수 없어 값이 조건의 뜻을 바꾸지 못함
- `{이름}`은 조건의 값 끝에 하나, 또는 `/`나 `#`로 이은 둘을 둠. `id=issue:{issue}`처럼 앞에 글자를 둘 수 있음. `/`와 `#`는 파라미터의 값에 들 수 없어 둘의 경계가 바뀌지 않음. 속성과 연산자 자리에는 두지 못함
- 시각과 참거짓 속성에는 파라미터를 걸지 못함. 필요한 질의가 생기면 형을 더함
- 세기(`count`)는 없음. 쓰는 질의가 생기면 더함

검사하는 때

- API가 시작할 때 형식, 파라미터, 유형·링크·속성을 모두 봄. 정의마다 문장을 만들어 보고 하나라도 틀리면 시작하지 않음. `go test ./...`의 `TestStoredDefinitions`가 같은 검사를 함
- 쓰는 유형이나 속성을 `deprecated`로 바꾸면 여기서 걸림

## 지금 있는 질의

| 이름 | 파라미터 | 돌려주는 것 | 기다리던 이슈 |
|---|---|---|---|
| `slow-endpoints` | `min_hours`(1~336, 없으면 24) | `slow_hours_14d`가 이 수 이상이고 처리 중이 아닌 `Endpoint`. 많은 순서 | ops-board#3 |
| `board-team` | `team`(slug) | `Team` 하나 | work-bot#15 |
| `board-issues` | `team`(slug) | 팀이 `repo_owned_by`로 소유한 저장소의 끝나지 않은 `Issue` | work-bot#15 |
| `board-issue-prs` | `issue`(GitHub node ID) | 그 이슈를 `pr_fixes`로 해결하는 `PullRequest` | work-bot#15 |
| `board-issue-checks` | `issue`(GitHub node ID) | 그 이슈를 해결하는 열린 PR의 모든 커밋에서 돈 `CheckRun` | work-bot#15 |
| `impact` | `fingerprint`, `fired_ms`, `hops`(1~4, 없으면 4) | 알림 하나의 앞 단계와 뒤 단계. 아래 「영향 범위」 | #35 |
| `board-threads` | `channel`(`board-team`의 `channel_id`) | 그 방에서 최근 7일 안에 글이 올라온 `Thread`. 글의 내용은 없음 | work-bot#15 |
| `owner-suggest` | `source_hash`(문서 파일의 SHA-256) | 문서가 언급한 것에서 찾은 담당 팀과 사람의 후보와 근거. 아래 「담당 추천」 | #34 |

- `issue`는 객체 ID에서 `issue:`를 뺀 것. 프록시가 `:`를 보내지 못함
- 업무 보드는 이슈와 팀 단위. 사람별로 묶는 질의를 두지 않고 `reporter`는 응답에 넣지 않음. `assignee`는 비었는지 보는 데 씀
- `board-threads`는 그 방의 구성원에게만 답함. 방 밖의 사람이 받는 빈 목록은 스레드가 없는 방과 같음(`collect-slack.md`)
- `board-threads`의 `resolved`는 늘 비어 있음. 답이 있는지는 `answered`로 봄
- Jira 이슈에는 `issue_in`이 없어 `board-issues`에 들지 않음

### 처리 중인 엔드포인트

`slow-endpoints`는 엔드포인트를 근거(`proposal_evidence`)로 한 `create_issue` 제안이 아래 가운데 하나면 뺌. 접수할 때 `no_open_duplicate`가 보는 것과 같음

| 제안 | 빼는 때 |
|---|---|
| `approved` | 늘 |
| `pending` | `expires_at`이 남음 |
| `failed`가 아니고 실행이 있음 | 실행이 만든 이슈(`execution_created`)가 `done`이 아니거나 아직 수집되지 않음 |
| `failed`이고 실행에 `external_ref`가 있음 | 위와 같음. 요청과 다르게 만들어진 이슈가 남아 있을 수 있음 |

- 이슈가 닫히면 다시 나오고 다시 열리면 다시 빠짐
- 제안을 볼 수 없는 사람에게는 빠지지 않음. 같은 후보를 다시 제안하면 접수할 때 `no_open_duplicate`가 거부함
- 제안은 보이고 이슈는 볼 수 없으면 닫혔는지 알 수 없어 계속 빠짐. 지워진 이슈도 같음

### 영향 범위

`impact`는 알림이 가리키는 엔드포인트나 서비스에서 두 쪽으로 퍼짐.

| `branch` | 객체 |
|---|---|
| `endpoints` | 알림이 가리키는 `Endpoint`. 서비스에 건 알림이면 그 서비스의 전부 |
| `services` | 알림이 가리키는 `Service`나 위 엔드포인트의 서비스 |
| `deploys` | 그 서비스에서 알림이 울리기 전 6시간 안에 시작한 `Deploy` |
| `pull_requests` | 그 배포에 새로 든 커밋의 `PullRequest` |
| `callers` | 위 엔드포인트를 `hops`단계 안에서 부르는 `Endpoint` |
| `calling_services` | 그 엔드포인트의 `Service` |
| `teams` | `services`와 `calling_services`의 저장소를 소유한 `Team` |

- `fingerprint`와 `fired_ms`는 객체 ID `alert:<지문>/<울린 시각의 유닉스 밀리초>`의 두 부분. 같은 지문도 울릴 때마다 다른 알림이고, 프록시가 `/`를 보내지 못해 나눠 받음
- 없는 알림과 볼 수 없는 알림은 모두 빈 목록
- 비어 있는 갈래가 「영향 없음」을 뜻하지 않음. `callers`와 `calling_services`는 ops-board가 짝을 맞춘 호출만 보여 줌. 계측이 없거나 샘플링에서 빠진 호출, `collector calls`가 멈춘 동안의 호출은 나오지 않음(`collector-endpoint.md` 「호출」). 응답에는 갈래가 빈 까닭이 없음. 저장소에 `service.yaml`이 없는 서비스는 `services`와 그 뒤의 `deploys`, `pull_requests`, `teams`에 나오지 않음(`collect-catalog.md`)
- 1,000개를 넘으면 422. `hops`를 줄여 다시 부름
- 배포의 6시간은 `domain-ontology.md` 「영향 범위 추적」의 값

### 담당 추천

`owner-suggest`는 문서 하나가 언급한 서비스, 엔드포인트, 저장소에서 담당 후보를 찾음. 언급은 문서 수집기가 만듦(`collector-doc.md` 「언급」).

| `branch` | 객체 | 근거 |
|---|---|---|
| `endpoints`, `services`, `repos` | 문서가 언급한 것과, 그 엔드포인트의 서비스, 그 서비스의 저장소 | `doc_mentions`의 `evidence_span`(본문의 줄 번호), 앞 단계의 객체 |
| `teams` | 팀 후보 셋까지. 그 저장소를 소유한 팀과 문서의 담당 팀 | CODEOWNERS의 `*` 줄에서 온 `repo_owned_by`, `doc_owned_by` |
| `units` | 그 팀의 조직 | `member_of` |
| `path_teams` | 그 저장소의 일부 경로를 소유한 팀 열 개까지 | CODEOWNERS 줄의 경로 `path_owned_by.pattern` |
| `people` | 사람 후보 셋까지. 그 저장소에서 최근 90일에 병합된 PR을 많이 쓴 재직자 | 가장 최근에 병합된 PR 다섯 |

- 문서는 `source_hash`로 찾음. 객체 ID와 주소에는 프록시가 보내지 못하는 `/`와 한글이 있음. 부르는 봇은 읽은 문서의 해시를 계산해 보냄. 그 뒤에 고친 문서면 빈 목록이 와 옛 내용으로 추천하지 않음
- 내용이 같은 문서가 둘이면 함께 봄
- `teams`의 순서는 소유한 저장소의 수. 수가 같으면 저장소를 소유한 팀이 문서의 담당 팀보다 앞
- `path_teams`는 문서가 그 경로를 바꾸는지 보지 않음. 부르는 봇이 문서와 `pattern`을 견줌
- PR을 쓴 사람은 코드를 최근에 만진 사람이지 담당자가 아님. 봇은 근거와 함께 후보로만 보여 줌
- 빈 갈래가 「담당이 없음」을 뜻하지 않음. 저장소에 `service.yaml`이 없는 서비스는 객체가 없어(`collect-catalog.md`) 문서가 저장소를 바로 언급해야 `repos`가 나오고, 부르는 사람이 볼 수 없는 저장소도 빠짐

### 만들지 못한 것

| 필요한 것 | 없는 것 |
|---|---|
| ops-board의 후보 규칙(업무일 14일 가운데 N일)을 그대로 옮기기 | 하루치 p50. 하루 p50은 시간별 p50으로 계산할 수 없고 ops-board의 스케치를 합쳐야 함. `Endpoint`에는 시간별 값만 있음 |
| 해결된 스레드를 가리기 | `Thread.resolved`를 채우는 출처. 해결을 어떻게 표시할지(반응, 봇의 버튼) 정해지지 않음 |

## CLI의 저장된 질의

`schema.yaml`의 17개는 CLI(`ontology q`)에 남김. 모두 software-factory 저널을 읽고, 온톨로지에는 같은 값이 없음.

| 질의 | 온톨로지에 없는 것 |
|---|---|
| `results`, `escalated` | 실행의 시작 시각과 `outcome`. `BotRun.execution_status`는 `published`, `no_change`, `skipped`, `waiting`을 모두 `success`로 적음 |
| `causes` | 실행의 시작 시각과 `cause` |
| `attempts` | 시도 수, 시작 시각, `outcome` |
| `merge-rate`, `rework` | 검토 요청의 결말(`settled`, `settled_at`), 결함 표시(`bug`) |
| `review-miss`, `replay-cases` | 결말, `merged_head`, `base_sha` |
| `waiting`, `stale`, `review-wait`, `lead-time` | 실행의 시작·끝 시각, `outcome`, 결말 |
| `reverts`, `revert-rate` | `reverted_at`과 실행에 이어진 `merge_sha`, `merged_at` |
| `first-pass`, `review-pass` | 단계(`step`)에 맞는 유형 |
| `used-pages` | 문맥 페이지(`context`)에 맞는 유형 |

- 병합률처럼 `PullRequest`로 비슷한 수를 낼 수 있는 것도 옮기지 않음. 팩토리가 올린 PR만 고를 링크(`run_on`)를 쓰는 수집기가 없어 뜻이 다른 수가 됨
- 저널을 `BotRun`으로 모으는 수집기도 없음. 옮기려면 `types/`에 속성과 유형을 더하고 그 수집기를 만들어야 함

## 봇의 도구로 쓰기

bot-runtime 등록부(`registry/tools.yaml`)에는 이름을, bot-guard 프록시 설정에는 경로와 인자를 적음.

```yaml
# bot-runtime registry/tools.yaml
slow_endpoints:
  read_only: true
  ontology_query: slow-endpoints
```

```toml
# bot-guard 프록시 설정
[[tools]]
name = "slow_endpoints"
description = "최근 14일에 느린 시간이 많은 엔드포인트"
upstream = "ontology"
path = "/v1/queries/slow-endpoints?min_hours={min_hours}"

[tools.args.min_hours]
kind = "integer"
min = 1
max = 336
```

- bot-runtime은 봇 정의의 `tools`에서 이름을 모아 토큰의 `queries`에 넣음. 토큰에 없는 이름은 부르지 못하므로 두 곳에 같은 이름이 있어야 함
- 프록시는 `limits.body_bytes`(최대 1MiB)를 넘는 본문을 잘라서 줌. 잘린 JSON을 읽지 않게 파라미터로 좁히거나 상한을 올림
- 이름, 파라미터, `properties`를 바꾸면 부르는 쪽이 깨짐. 새 이름으로 더하고 옛 정의는 부르는 봇이 없어진 뒤 지움

## 확인

`api/stored_test.go`, `defs/query_test.go`와 `api/stored_postgres_test.go`의 `TestStoredQueriesPostgres`(한글 이름)

| 안전장치 | 빼는 방법 | 실패하는 테스트 |
|---|---|---|
| 이름 | 토큰의 `queries` 확인을 뺌, `propose` 범위로 확인함 | `봇의_범위` |
| 이름 | 정의에 없는 이름의 확인을 뺌 | `TestStoredQuery` |
| 파라미터만 받음 | 정의에 없는 파라미터나 겹친 파라미터를 받음 | `TestStoredQuery`, `TestQueryBind` |
| 파라미터의 형 | 정수의 범위나 글자의 모양을 보지 않음 | `TestQueryBind`, `TestStoredQuery` |
| 값은 매개변수 | 값을 문장에 적음 | `TestStoredValueIsArgument` |
| 결과 상한 | 비교를 뺌, `max_objects` 대신 1만을 씀 | `결과_상한`, `TestStoredQuery` |
| 시간 상한 | `timeout_seconds`를 쓰지 않음 | `시간_상한`, `TestStoredDeadline` |
| 권한의 거름 | `Subject.Filter`를 뺌 | `TestStoredDefinitions` |
| 권한의 거름 | 모든 표지를 통과하는 주체로 바꾸고 `Subject.Filter`를 뺌 | `볼_수_없는_객체`, `결과_상한`, `봇의_범위` |
| 봇의 범위 | `data_scope`로 좁히지 않음 | `봇의_범위` |
| 응답의 속성 | `properties`를 보지 않음, 가림 속성을 막지 않음 | `업무_보드`, `TestNewStoredRejects` |
| 이어진 것을 빼기 | 경로나 조건을 하나씩 뺌, 안쪽 `without`을 보지 않음 | `처리_중인_엔드포인트` |
| 이어진 것을 빼기 | 지나는 객체의 거름을 뺌 | `TestStoredDefinitions`, `볼_수_없는_링크` |
| 단계 상한 | 링크 하나의 4단계나 정의의 16단계를 보지 않음, 자유 질의에도 16을 씀 | `TestNewStoredRejects`, `TestQueryStepLimit` |
| 단계 상한 | `hops`의 범위를 보지 않음 | `TestQueryBindBranches`, `TestStoredQuery` |
| 고리 | 단계마다 겹친 객체를 지우지 않음 | `영향_범위의_고리` |
| 배포의 기간 | `before_start`의 앞이나 뒤 경계를 뺌 | `영향_범위` |
| 후보의 순위 | 링크의 수, 앞에 적은 `via`, `top`을 하나씩 보지 않음 | `담당_추천` |
| 근거 | 가장 늦은 것부터 넣지 않음, 링크의 속성을 빼놓음 | `담당_추천의_사람`, `담당_추천` |
| 순위의 거름 | 떠난 객체를 다시 읽을 때 거르지 않음 | `TestStoredDefinitions` |
| 순위와 함께 쓰지 못하는 것 | `depth`, `before_start`, 같은 링크, 시각이 아닌 `latest`를 받음 | `TestNewStoredRejects` |
| 정의의 검사 | 시작할 때 문장을 만들어 보지 않음, `{이름}`의 자리를 보지 않음 | `TestNewStoredRejects`, `TestLoadQueriesRejects` |

## 한계

- `owner-suggest`를 실제 문서로 확인하지 않음. 고정한 자료로만 봄
- 토큰을 취소하는 방법이 없음. 새면 만료될 때까지(길어야 24시간) 그 토큰의 `queries`를 부를 수 있음
- 옛 형식의 GitHub node ID(`=`로 끝남)는 `issue`로 보내지 못함
- `board-issue-checks`는 열린 PR의 지난 커밋에서 돈 점검도 돌려줌. 마지막 커밋의 것은 `head_sha`로 부르는 쪽이 고름
- 실제 bot-guard 프록시와 bot-runtime을 거쳐 불러 보지 않음
- `slow-endpoints`의 시간은 엔드포인트에 이어진 제안의 수만큼 늘어남. 엔드포인트 450개(합성)에서 제안이 없으면 0.1초, 2,000개면 2.4~3.0초, 2만 개면 5초 기한을 넘어 503
