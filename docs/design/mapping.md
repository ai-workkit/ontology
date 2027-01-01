# 바깥 스키마의 매핑

- 이슈: #42. 근거: ADR-0003
- 코드: `mapping/`(형식, 변환, 정확도), `cmd/mapping`, `collect/mapped`, `cmd/collector/mapped.go`
- 원천마다 다른 레코드를 온톨로지 객체의 속성에 맞추는 규칙을 파일로 고정함. 수집할 때 모델을 부르지 않음
- 초안을 모델로 만드는 부분은 아직 없음. 지금은 사람이 파일을 씀

## 순서

```sh
go run ./cmd/mapping check <파일>             # 형식을 보고 확정한 그대로인지 확인
go run ./cmd/mapping score <초안> <정답>      # 속성마다 대조해 정확도를 냄
go run ./cmd/mapping confirm <파일> <이름>    # 내용을 읽고 맞다고 본 사람이 실행. 파일 끝에 confirmed를 붙임
MAPPING_FILE=<파일> MAPPING_RECORDS_FILE=<파일> go run ./cmd/collector mapped   # 한 번 쓰고 끝남
```

- 정의는 지금 폴더에서 읽음. 다른 폴더면 `ONTOLOGY_DEFINITIONS_DIR`에 적음. `collector mapped`는 `ONTOLOGY_DATABASE_URL`(`ontology_sync`)로 접속함

| 종료 코드 | `mapping` | `collector mapped` |
|---|---|---|
| 0 | 됨 | 씀 |
| 1 | 확정되지 않았거나 확정할 수 없음 | `경보 mapped:` 한 줄. 매핑이 형식과 다르거나 확정되지 않았거나, 레코드가 매핑과 맞지 않거나 하나도 없음. 사람이 확인할 일 |
| 2 | 잘못된 인자 | 잘못된 인자 |
| 3 | 파일을 읽거나 쓰지 못함, 형식이 다름, 대조할 수 없음 | 파일이나 DB를 읽고 쓰지 못함 |

## 매핑 파일

예: `mapping/testdata/service.yaml`

| 키 | 값 |
|---|---|
| `api_version` | `mapping.v1` |
| `object` | 유형 이름. 공통 속성을 수집기(`source:`)가 쓰는 유형만 됨. 쓰는 역할은 정의의 `common.writer`를 따름 |
| `system` | `source_system`에 적을 이름 |
| `markings` | 모든 객체에 붙일 표지. 없으면 `[]`로 적음. 빠뜨리면 거부함 |
| `fields` | `id`와, 공통 속성과 같은 수집기가 쓰는 속성 전부. 하나라도 빠지면 거부함 |
| `confirmed` | `mapping confirm`이 붙임. 손으로 쓰지 않음 |

속성마다 아래 셋 가운데 하나만 적음

| 적는 것 | 뜻 |
|---|---|
| `from: /spec/language` | 레코드 안의 자리(JSON Pointer). 배열 안은 가리킬 수 없음 |
| `none: true` | 원천에 없는 속성. 늘 빈 값 |
| `undecided: true` | 정하지 못함. 하나라도 남아 있으면 확정할 수 없음 |

- `values: {high: 1, low: 3}`을 `from`과 함께 적으면 레코드의 값을 표로 바꿈. 표에 없는 값은 거부함
- 유형에 속성이 늘면 매핑에 그 속성이 없어 거부됨. 적고 다시 확정함

## 확정

- `confirmed.sha256`은 `confirmed`를 뺀 내용의 해시임. 확정한 뒤에 한 값이라도 바뀌면 수집이 거부됨. 주석과 줄 바꿈은 들지 않음
- 다시 확정하려면 내용을 확인하고 `confirmed`를 지운 뒤 `mapping confirm`을 실행함
- 해시는 실수로 바뀐 것을 잡을 뿐 누가 확정했는지를 증명하지 않음. 파일을 저장소에 두고 PR 리뷰로 사람의 확인을 남김
- `Sync`와 `Apply`가 저마다 확정을 확인함. 수집은 레코드를 읽기 전에 거부함

## 수집

- 레코드 파일은 JSON 객체의 목록. 전체를 읽은 뒤 한 트랜잭션으로 씀. 하나라도 거부되면 아무것도 바뀌지 않음
- 객체 ID는 `<유형의 id_prefix>:<id의 값>`
- 값의 형식을 바꾸지 않음. `int`인 속성에 `"1"`이 오면 거부함. 필요하면 `values`를 씀
- 레코드에 없거나 `null`인 값은 빈 값이 됨. 한 속성의 자리가 어느 레코드에도 없으면 원천의 필드 이름이 바뀐 것으로 보고 전부 거부함
- 오류에는 레코드의 순서와 속성 이름만 있음. 레코드의 값은 적지 않음
- 버전은 고정한 값이라 나중에 읽은 쪽이 이김. 출처의 시각을 버전으로 쓰는 수집기가 먼저 쓴 객체를 만나면 거부함. 수집기가 이미 있는 유형에는 쓰지 않음. `Service`는 저장소의 `service.yaml`을 읽는 수집기(`collect-catalog.md`)가 쓰는 객체를 덮지 못함
- 레코드에 없는 객체는 지우지 않음. 링크도 만들지 않음

## 정확도

- `id`와 속성마다 `from`, `values`, `none`이 모두 정답과 같으면 맞음
- 미정은 맞은 것으로 세지 않음. 「정한 속성의 정확도」에서는 뺌. 모르는 것을 미정으로 남긴 초안과 틀리게 적은 초안을 구분하려는 것임
- 정답에는 미정이 없어야 함

```
맞음 id
틀림 name
미정 tier
정확도 4/6 (66.7%)
정한 속성의 정확도 4/5 (80.0%)
미정 1개
```

## 뒤에 정할 것

| 항목 | 이슈 |
|---|---|
| 원천 스키마에서 초안을 만드는 모델 호출 | #42. 비용이 들어 사람이 정함 |
| 원천에서 없어진 객체의 삭제, 링크 | 없음. 실제 원천을 정할 때 |

## 확인

| 안전장치 | 테스트 |
|---|---|
| 확정하지 않았거나 확정한 뒤에 바뀐 매핑을 거부 | `mapping` `TestReady`, `collect/mapped` `확정_없으면_거부`, `cmd/collector` `TestRunMapped_RejectsBadSetup` |
| 미정이 남으면 확정과 수집을 모두 거부 | `TestUndecidedIsNeverReady` |
| 정의와 맞지 않는 파일을 거부 | `TestDecode_Rejects` |
| 값의 형식, 겹친 ID, 바뀐 필드 이름 | `TestParse`, `TestApply` |
| 하나라도 거부되면 그대로 | `오류면_그대로` |
| 정확도 | `TestCompare` |
