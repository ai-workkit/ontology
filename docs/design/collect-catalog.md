# 저장소의 서비스 카탈로그 수집

- 이슈: #173. 앞 계약: `collector.md`(쓰기 규칙), `collect-github.md`(GitHub App), `domain-ontology.md`의 `Service`와 `service_in_repo`
- 코드: `collect/catalog`, `collect/github/catalog.go`, `cmd/collector/catalog.go`
- 기본 브랜치의 `service.yaml`을 읽어 `Service` 객체와 `service_in_repo` 링크를 씀
- GitHub 수집기와 같은 App, 같은 환경 변수를 씀. 더 필요한 권한은 없음(`Contents` 읽기)

## 파일

저장소의 맨 위에 `service.yaml` 하나. 서비스가 여럿이면 `services`에 나란히 적음

```yaml
api_version: catalog.v1
services:
  - name: checkout
    runtime: go
    deploy_target: seoul-1
    slo_ref: docs/slo/checkout.md
  - name: checkout-worker
```

| 키 | 값 |
|---|---|
| `name` | 필수. OTel의 `service.name`과 같은 이름. 객체 ID가 `service:<name>`이라 `endpoint_of`, `deploy_of`, `alert_on`이 같은 객체를 가리킴. 255바이트까지 |
| `runtime`, `deploy_target`, `slo_ref` | 글. 없어도 됨 |
| `tier` | 1에서 3까지. 형식만 확인하고 저장하지 않음. 아래 「승인 규칙」 |

파일 전체를 거부하는 경우. 저장된 서비스는 그대로 남음

- 모르는 키, 다른 `api_version`, `services`가 없음, 둘 이상의 YAML 문서
- 이름이 없거나 겹침, 이름의 앞뒤 빈칸과 제어 문자, 범위 밖의 `tier`
- 글이 아니거나 GitHub이 끝까지 주지 않은 파일

## 규칙

| 상황 | 동작 |
|---|---|
| 기본 브랜치의 푸시, 저장소의 변경 | 그 저장소의 파일을 다시 읽음 |
| 파일에서 빠진 서비스, 지워진 파일, 지워진 저장소 | `deleted_at`을 적음. `service_in_repo`는 마지막 상태로 남고 질의에는 나오지 않음 |
| 다른 저장소가 이미 적은 이름 | 그 서비스만 쓰지 않음. 나머지는 씀 |
| 저장소가 없는 기록(`collector mapped`, 손으로 넣은 것)이 있는 이름 | 같음 |
| 서비스가 저장소를 옮김 | 옛 저장소에서 지워진 뒤 새 저장소를 다시 읽을 때 들어옴. 새 저장소에 푸시가 없으면 다음 재대조(6시간) |
| 먼저 읽은 응답이 늦게 도착 | 버림. 그 사이 다른 저장소가 같은 이름을 지웠으면 다시 읽음 |
| 비공개 저장소 | 서비스에 저장소의 표지를 붙임 |

- 겹친 이름은 로그에 `경보 catalog: 2번째 서비스는 이미 repo:<ID>에 있어 쓰지 않음`으로 남음. 읽은 저장소의 ID는 같은 줄의 `id`에 있음. 이벤트마다, 재대조마다 다시 나오고 재대조의 `invalid`에도 셈
- 로그에 서비스 이름을 적지 않음. 비공개 저장소의 서비스일 수 있음
- 저장소 하나의 파일을 한 트랜잭션에서 맞춤. 여러 저장소의 쓰기는 잠금 하나로 줄을 세움

## 승인 규칙

카탈로그는 저장소에 병합할 수 있는 사람이 고치는 파일이고, 액션의 규칙 둘이 이 수집기가 쓰는 값을 읽음

| 규칙 | 읽는 값 | 카탈로그로 느슨해지는가 |
|---|---|---|
| `slo_alert_has_incident` | `Service.tier`. 모르면 1로 보고 열린 장애를 요구함 | 쓰면 느슨해짐. `tier`를 2로 고치면 `page` 알림에도 장애가 필요 없음. 그래서 **저장하지 않음** |
| `active_mutes_max` | `service_in_repo`와 `repo_owned_by`로 찾은 팀. 모르면 거부함 | 거부되던 음소거가 팀의 상한까지 통과할 수 있음. 팀을 알아야 세는 규칙이라 정해진 동작임 |

- 서비스 이름은 먼저 적은 저장소가 가짐. 아직 아무도 적지 않은 이름을 다른 저장소가 적으면 그 저장소의 팀이 소유 팀이 됨. 진짜 저장소가 적을 때 `경보 catalog`로 드러남
- `tier`를 쓰려면 `service.yaml`을 고치는 데 승인이 필요하게 하는 방법을 먼저 정해야 함

## 한계

- 공개 저장소를 비공개로 바꾸면 `repository` 이벤트를 받을 때 표지를 붙임. 접근 목록 동기화(`markings.md`)의 표지 보충은 `Service`를 보지 않아, 이벤트를 놓치면 다음 재대조까지 늦어짐
- 서비스가 있는지는 저장소가 파일을 두었는지에 달림. 파일이 없는 서비스는 `impact`의 `services`와 `calling_services`에 나오지 않음

## 확인

| 안전장치 | 테스트 |
|---|---|
| 형식이 다른 파일 거부 | `TestDecode_Rejects` |
| 읽지 못한 파일을 없는 파일로 보지 않음 | `TestCatalog`, `읽지_못한_파일` |
| 빠진 서비스와 지워진 파일, 저장소 | `쓰고_다시_씀` |
| 뒤에 적은 저장소가 이기지 않음 | `두_저장소가_적은_이름`, `동시에_적은_이름` |
| 저장소를 옮긴 서비스 | `옮긴_서비스` |
| 옛 응답으로 되돌아가지 않음 | `늦게_온_응답` |
| `collector mapped`와 서로 덮지 않음 | `다른_기록의_서비스` |
| 비공개 저장소의 표지 | `저장소의_표지` |

이름만 적은 것은 `collect/catalog/postgres_test.go`의 `TestPostgres` 아래에 있음
