# 하루 수 API

`GET /v1/daily-counts?day=YYYY-MM-DD`. bot-record의 일일 대사(`reconcile-daily`)가 Langfuse의 trace 수, 승인 게이트의 `proposed` 사건 수와 견줄 `BotRun`과 `Proposal`의 수를 줌.

- 요구: bot-record#24
- 코드: `api/daily.go`, `migrations/0029_daily_counts.sql`. 형식은 `api/openapi.yaml`

```json
{"day": "2026-12-22", "bot_runs": {"review-bot": 5}, "proposals": {"review-bot": 1}}
```

- `reconcile-daily`가 `-ontology-file`로 읽는 파일과 같은 모양. 세 필드가 늘 있고, 하나도 없으면 `{}`. 0인 봇은 넣지 않음

## 부르는 쪽

- `reqauth`의 호출자 `bot-record`만 받음. 이 호출자는 다른 경로를 부르지 못함
- 사람이나 봇의 주체를 받지 않음. `day` 말고 다른 파라미터가 있으면 400
- 표지와 상관없이 모두 셈. 한 사람이 볼 수 있는 것만 세면 비공개 저장소의 실행이 빠져 늘 불일치가 남. 대신 밖으로 나가는 것은 봇 이름과 수뿐임

## 세는 기준

| 필드 | 기준 |
|---|---|
| 하루 | UTC `[00:00Z, 다음 날 00:00Z)` |
| `bot_runs` | `BotRun`이 있는 trace 가운데 그 `BotRun`의 봇이 남긴 루트 실행(`parent_id`가 빔)이 그날 시작한 trace의 수. 재시도로 루트가 여럿이어도 하나 |
| `proposals` | 그날 기록한(`observed_at`) 봇의 제안 가운데 `status`가 `refused`가 아닌 것. `requested_by`별로 세고 `bot:`를 뗌 |

- 루트의 시작 시각으로 세는 이유: Langfuse 쪽이 루트의 시작 시각으로 셈. `BotRun`에는 시작 시각이 없음
- span만 받고 `BotRun`을 쓰지 못한 trace는 세지 않음. 대사가 찾아야 할 불일치임
- 재시도가 자정을 넘으면 두 날에 하나씩 셈. bot-record의 Langfuse 수도 날마다 그날 시작한 루트를 세므로 같음
- 접수 때 거부한 제안에는 `proposed` 사건이 없어 뺌. 접수한 뒤 거절되거나 실패한 제안은 셈
- 사람이 낸 제안은 봇의 수가 아니라 뺌
- 견줄 쪽이 같은 날로 세도록 `GET /v1/proposals/{id}`가 같은 `observed_at`을 `recorded_at`으로 줌. 초로 내린 값이라 UTC 날짜가 같음(`proposals.md` 「승인 게이트가 읽는 제안」)

## 일부만 셀 수 있는 날

수 대신 409 `day_not_countable`. 적은 수를 돌려주면 대사가 없는 불일치를 보고함

| 날 | 이유 |
|---|---|
| 끝나지 않은 날 | 아직 실행과 제안이 더 생김 |
| 시작이 지금에서 보관 기간(`retention_policy.keep_months`, 13개월)을 뺀 시각보다 이른 날 | `BotRun`이나 `bot_run_span`의 달이 지워졌을 수 있음 |

- 세는 문장은 하나라 중간에 실패하면 수가 나가지 않음. DB에 닿지 못하거나 10초를 넘기면 503

## 권한

- `ontology_api`에 `bot_run_span`의 읽기 권한을 주지 않음. 이 표에는 표지가 없어 읽게 하면 API의 다른 질의가 비공개 실행의 작업 키를 표지 없이 읽을 수 있음. 봇 이름과 수만 돌려주는 함수 `daily_counts(day)`의 `EXECUTE`만 줌

## 한계

- 하루가 끝난 직후에 부르면 아직 오지 않은 span과 커밋하지 않은 제안이 빠짐. 받은 것이 다 왔는지는 DB만 보고 알 수 없음. 대사는 하루가 끝나고 여유를 두고 불러야 함
- `erase_action`으로 지운 제안은 세지 않음. 지웠다는 사실은 연쇄에만 남음
- 이벤트 하나를 여러 봇이 맡은 trace는 `BotRun`이 하나라 먼저 시작한 봇에만 셈(`collect-botrun.md` 「남은 것」)
