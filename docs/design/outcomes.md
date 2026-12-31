# 결정의 재채점

- 이슈: #36
- 코드: `collect/outcome/`(규칙, 내보내기), `cmd/collector/outcome.go`(명령)

끝난 결정이 나중에 맞았는지를 규칙으로 판정해 `Outcome`으로 기록하고 `outcome_of`로 대상에 이음. 기록한 것은 액션 기록의 연쇄에 들어감.

## `Outcome.kind`

이름은 아래 두 표에 있는 것만 씀. bot-record의 score 키(`schema/bot-record.yaml`)와 뜻이 같으면 같은 이름을 씀. 값의 뜻이 다르면 다른 이름을 쓰고 대응을 적음.

### 기록하는 것

| 이름 | 대상 | 값 | 참인 때 | 정해진 시각 | bot-record의 score |
|---|---|---|---|---|---|
| `wrong_block` | `block_ip` 제안 | 늘 `true` | 그 차단을 푼 `unblock_ip`의 `cause`가 `false_positive`이고 실행에 성공함 | 해제한 시각 | 맞는 키가 없음. 새 키를 정하기 전에는 score로 바꾸지 않음 |
| `applied_before_merge` | `Finding` | `true`, `false` | 지적이 머지 전에 반영됨 | 머지한 시각 | `applied_before_merge`에 그대로 |
| `reverted_within_14d` | `promote_deploy` 제안 | `true`, `false` | 승격한 배포를 14일 안에 되돌림 | 되돌린 시각. 되돌리지 않았으면 14일이 지난 시각 | `true`면 `revert_or_fix_within_14d`에 `true`. `false`면 score를 남기지 않음 |

- `reverted_within_14d`의 `false`를 옮기지 않는 이유: `revert_or_fix_within_14d`의 `false`는 되돌림도 후속 수정도 없었다는 뜻인데, 온톨로지에는 핫픽스를 알 수 있는 값이 없음
- 오차단이 아니라는 판정은 없음. 만료까지 둔 차단이 맞았는지는 값으로 알 수 없음. 오차단 비율의 분모는 실행된 `block_ip` 제안의 수

### 아직 기록하지 않는 것

| 이름 | 대상 | bot-record의 score | 없는 것 |
|---|---|---|---|
| `finding_label` | `Finding` | `finding_label`에 그대로 | 사람 라벨을 받는 액션 |
| `outdated_7d` | `Finding` | `outdated_7d`에 그대로 | 파생 속성을 쓰는 채점 |
| `assignee_accepted` | `Proposal` | `assignee_accepted`에 그대로 | 담당 추천(#34) |
| `p50_delta_ms` | `create_issue` 제안 | `p50_delta_ms`에 그대로 | 견줄 두 기간의 정의 |

- 새 `kind`는 이 표에 이름과 대응을 먼저 적음. 받는 쪽은 모르는 `kind`를 버리지 말고 오류로 다룸

## 규칙

- 판정은 대상과 `kind`마다 하나. ID는 `outcome:<kind>:<대상 ID>`이고 다시 돌려도 더하지 않음
- 기록한 판정은 고치지 않음. 액션 기록은 행을 더하기만 함
- 표지는 대상과 판정의 근거(해제, 되돌리기, 배포, PR)의 것을 합침. 근거를 볼 수 없는 사람은 판정도 볼 수 없음
- 값을 알 수 없으면 기록하지 않음. 판정이 없는 것은 `false`가 아님

`wrong_block`

- `ip_block:<제안 ID>`로 차단 제안을 찾음. 액션이 만들지 않은 차단은 판정할 제안이 없음

`applied_before_merge`

- 값은 `Finding.applied_before_merge`에서 읽음. 반영됐는지는 리뷰한 커밋과 머지 커밋의 내용을 견줘야 하고 온톨로지에는 커밋의 내용이 없음(`domain-ontology.md` 「쓰는 쪽을 정한 근거」)
- 속성이 비었거나 PR이 머지되지 않았으면 판정하지 않음

`reverted_within_14d`

- 14일은 `action-types.md`의 `promote_deploy` 재채점 기준. 실행이 끝난 시각부터 세고 양 끝을 넣음
- 되돌림은 둘 가운데 먼저 일어난 것
  - 같은 서비스와 환경에 성공한 `rollback_deploy`. 승격한 것과 같은 이미지로 되돌린 것은 뺌
  - 승격이 낸 배포의 `Deploy.rolled_back_at`. 서비스, 환경, 이미지가 같고 승격과 다음 승격 사이에 시작한 배포를 그 승격이 낸 것으로 봄
- 다음 승격 뒤의 되돌림은 다음 승격의 것임
- 되돌리지 않았다는 판정은 승격이 낸 배포를 보았을 때만 함. 배포를 수집하지 않으면 배포 도구에서 바로 되돌린 것을 알 수 없음

## 돌리기

```sh
go run ./cmd/collector outcome          # 새로 정해진 판정을 기록함
go run ./cmd/collector outcome export   # 기록한 판정을 표준 출력에 한 줄에 하나씩 씀
```

- 기록하는 접속은 `ONTOLOGY_OUTCOME_DATABASE_URL`. 역할은 `ontology_api`. 다른 역할은 `Outcome`을 쓰지 못함
- 내보내는 접속은 `ONTOLOGY_ANALYST_DATABASE_URL`. 역할은 `ontology_analyst`. 다른 역할이면 거부함
- 수집기 프로세스에 이 접속을 주지 않도록 한 번 돌고 끝나는 명령으로 둠. 예약은 배포 쪽에서 정함
- 종료 코드: 성공 0, 실패 1, 잘못된 인자 2. 실패하면 하나도 기록하거나 내보내지 않음

## 내보내는 형식

```json
{"id":"outcome:wrong_block:proposal:p-1","trace_id":"0af7651916cd43dd8448eb211c80319c","subject":"proposal:p-1","kind":"wrong_block","value":true,"decided_by":"rule","decided_at":"2026-12-22T01:02:03Z"}
```

| 필드 | 값 |
|---|---|
| `id` | 판정마다 하나. 늘 전체를 내보내므로 score의 ID로 쓰면 다시 읽어도 하나가 됨 |
| `trace_id` | 제안을 낸 실행의 trace ID. 대상이 `Finding`이면 빈 글자. 지적과 그것을 낸 실행을 잇는 링크가 없음 |
| `subject`, `kind`, `value`, `decided_by`, `decided_at` | `Outcome`의 속성 |

- score 이름으로 바꾸고 보내는 일은 bot-record#25. 여기서는 온톨로지의 이름 그대로 내보냄
- 표지가 없는 판정만 나감. 받는 쪽은 표지를 거르지 않으므로 행 보안이 표지 없는 것만 보여 주는 역할로 읽음. 기록한 뒤 비공개가 된 대상의 판정도 나가지 않음
- 표지 때문에 빠진 수는 알리지 않음. 이 역할은 볼 수 없는 것이 있는지 알 수 없음. 기록한 수는 앞 명령의 로그에 있음

## 한계

- `security` 표지가 붙은 제안과 비공개 저장소의 지적은 판정을 기록하지만 score로 나가지 않음. 내보내려면 받는 쪽이 표지를 지키는 방법을 먼저 정해야 함
- 14일이 지난 뒤 늦게 도착한 `rolled_back_at`은 이미 기록한 `false`를 고치지 못함
- 세 규칙이 읽는 값을 만드는 쪽이 아직 없어 지금 돌리면 판정이 생기지 않음
  - `wrong_block`: `unblock_ip`는 사람만 제안하는데 제안 API는 봇의 제안만 받음. 화면(#37)이 사람의 제안을 받은 뒤에 생김
  - `applied_before_merge`: `Finding`과 그 파생 속성을 쓰는 코드가 없음
  - `reverted_within_14d`: `promote_deploy`는 `check_run_passed`가 늘 거부해 제안할 수 없음(`rules/stored.go`)
