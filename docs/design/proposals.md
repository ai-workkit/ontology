# 제안 API

봇이 낸 변경 제안을 받아 정의에 맞는지 보고, 기록하고, 승인 게이트(bot-approval)에 접수시킴. 승인과 실행의 결과도 받아 기록함. 형식은 `api/openapi.yaml`, 코드는 `proposals/`, `api/proposal.go`, `api/past.go`, `api/record.go`, `api/review.go`.

| 경로 | 부르는 쪽 | 하는 일 |
|---|---|---|
| `POST /v1/proposals` | `propose` 범위의 봇 토큰(wltoken.v1) | 제안을 기록하고 접수시킴. 승인 카드를 돌려줌 |
| `GET /v1/proposals/{id}` | `approval`의 서명 | 승인할 내용. `viewer`를 주면 근거의 값과 지난 제안도 줌. 형식은 bot-approval `docs/gate-api.md` 「제안 API 응답 형식」 |
| `GET /v1/proposals/{id}/status` | `bot-runtime`의 서명 | 끝난 제안까지 지금 상태. 내용과 승인자는 주지 않음 |
| `GET /v1/proposals/{id}/sign-check` | `approval`의 서명 | 서명 직전에 다시 본 규칙과 대상의 지금 커밋 |
| `POST /v1/proposals/{id}/decisions` | `approval`의 서명 | 승인 게이트의 결정 하나를 기록함 |
| `POST /v1/proposals/{id}/executions` | `guard`나 `publisher`의 서명 | 실행 결과를 기록하고 정의의 `ontology_edits`를 적용함 |
| `GET /v1/reviews/{id}` | `guard`의 서명 | 게시기가 올린 리뷰의 기록. 아래 「리뷰를 숨기기 전의 조회」 |

사람이 내는 제안은 받지 않음. 화면(#37)이 생길 때 정함.

## 받는 차례

1. 토큰을 검증하고 주체를 요청자나 소유 팀으로 정함(`authz.md` 「봇이 읽을 때」)
2. 토큰의 `actions`와 액션 정의의 `proposers.bots` 둘 다에 있는 봇인지 봄
3. `traceparent`의 trace ID가 토큰의 `trace_id`와 같은지 봄
4. 파라미터와 첨부를 정의와 견줌. 값의 규칙은 `tasks/on-action-schema.md` 「파라미터」
5. 파라미터와 `evidence_refs`의 객체가 제안자에게 보이는지 봄
6. 주체를 `svc:proposals`로 바꾸고 액션마다 하나씩 판정함(advisory lock)
   1. `stages`에 `propose`가 있는 검증 규칙을 정의에 적은 순서로 봄
   2. `bind_sha`가 `none`이 아니면 묶을 커밋을 정함
   3. `limits`를 봄
7. 제안을 기록하고 커밋함. 거부했으면 같은 트랜잭션에 `refused` 사건을 더함
8. 커밋한 뒤 승인 게이트의 `POST /v1/proposals`를 부름. 게이트는 그 안에서 `GET /v1/proposals/{id}`를 되부름

5까지에서 멈춘 요청은 기록하지 않음. 6에서 거부한 제안은 기록함.

## 거부 코드

422의 `refusal`이고 `proposal_event.refusal`에 같은 값이 남음.

| 코드 | 때 |
|---|---|
| `validation:<검증 id>` | 검증 규칙이 거부함 |
| `bound_sha_unknown` | 묶을 커밋을 정하지 못함. 지금은 대상이 `PullRequest`인 `repo_head`만 `head_sha`로 정하고 나머지는 거부함 |
| `limit:per_target_open_proposals` | 같은 액션과 대상에 끝나지 않은 제안이 상한만큼 있음. 기한이 남은 `pending`과 `approved`를 셈 |
| `limit:per_day` | 지난 24시간에 이 액션의 제안이 상한만큼 있음. 거부한 제안은 세지 않음 |
| `gate:<코드>` | 승인 게이트가 내용을 거부함. `invalid_proposal`, `unknown_action`, `bound_sha_unsupported`, `card_too_large` |

- 게이트의 `409`와 `expired`는 이미 접수해 승인된 제안에도 올 수 있음. 거부로 기록하지 않고 409 `proposal_closed`로 답함
- 게이트의 다른 오류는 503. 제안은 `pending`으로 남음

## 다시 보내기

- 제안 ID는 봇, trace ID, 액션, 파라미터, 이유, 근거, 첨부의 해시에서 만듦. 같은 실행이 같은 내용을 다시 보내면 제안은 하나임
- 503을 받으면 같은 요청을 그대로 다시 보냄. 기록이 있으면 접수만 다시 시킴
- 다시 보내지 않으면 접수하지 않은 제안이 `pending`으로 남고 `expires_at`까지 대상의 상한에 듦
- 이미 거부한 제안을 다시 보내면 처음의 거부를 돌려줌. 다시 판정하지 않음

## 기록하는 값

- `markings`: 파라미터와 `evidence_refs`에 적은 객체의 표지를 합친 것. 근거를 볼 수 없는 사람은 제안도 볼 수 없음
- `param_order`: `params`는 `jsonb`라 순서를 잃음. 승인 카드와 승인 문서의 해시는 정의의 순서로 계산하므로 따로 남김. 정의가 바뀐 뒤에도 앞서 낸 제안을 그대로 돌려줄 수 있음
- `attachments`: 이름, SHA-256, 크기. 내용은 저장하지 않음
- `on_behalf_of`: 토큰의 계정이 아니라 `person:<id>`. 예약 실행이면 빈 글자
- 이미 있는 객체를 바꾸는 액션이면 `proposal_targets` 링크를 더함. 새로 만드는 액션은 대상이 아직 없어 `target_ref`만 남기고, 만든 뒤 `execution_created`로 이음
- `proposed_in`이 가리키는 `BotRun`은 실행이 끝난 뒤 생김. 그때까지 링크는 보이지 않고 `run` 속성으로 찾음

## 근거와 만든 객체의 링크

| 링크 | 잇는 것 | 잇는 때 |
|---|---|---|
| `proposal_evidence` | `evidence` 파라미터와 `evidence_refs`의 객체 가운데 액션의 `evidence`가 받는 유형(`Alert`, `Endpoint`, `Finding`, `Incident`, `Thread`) | 제안을 기록할 때 |
| `execution_created` | `create_issue`는 `key`가 `external_ref`와 같은 `Issue`, `block_ip`와 `mute_alert`는 ID에 제안 ID가 든 `IpBlock`과 `Mute` | 실행 기록을 커밋할 때, 이슈를 쓸 때 |

- DB의 트리거가 이음(`migrations/0030_evidence_links.sql`). 이슈의 ID는 실행기가 모르고 이슈 수집은 실행 기록보다 늦어, 수집기가 이슈를 쓸 때도 이어야 함. 수집기에 액션 기록을 쓰는 권한을 주지 않음
- 실행 하나에는 처음 이은 객체만 둠. 저장소 이름을 다시 쓰면 다른 이슈가 같은 `key`로 올 수 있음
- 링크는 양 끝이 보이는 사람에게만 보임. 제안한 뒤 근거의 표지가 바뀌면 제안은 보여도 링크는 보이지 않음
- 근거가 다른 유형이면 링크가 없고 `evidence_refs`에만 있음. 행 보안이 끝 유형의 표를 모두 읽어 `Commit`이나 `BotRun`을 넣으면 질의가 느려짐
- `open_pr`이 만든 PR은 잇지 않음. `external_ref`의 형식을 아직 정하지 않음

## 승인 게이트가 읽는 제안

- `pending`과 `approved`만 돌려줌. 거부되거나 끝난 제안은 404라 승인할 수 없음
- 비공개 표지가 붙은 제안도 돌려줌. 승인자가 볼 카드는 게이트가 만들고, 누가 승인할 수 있는지는 `role-check`가 봄
- `recorded_at`은 제안을 기록한 때(`observed_at`)를 유닉스 초로 내린 값. 게이트가 이 값과 `requested_by`를 `proposed` 사건에 남겨야 bot-record의 대사가 하루 수 API와 같은 날, 같은 봇으로 셈(`daily-counts.md`). 접수는 기록보다 늦고, 503 뒤에 다시 보낸 제안은 기한까지 늦을 수 있어 접수한 때로는 날이 어긋남
- 상태는 `proposal_event`의 트리거가 `status`만 바꾸고 API의 역할에는 `obj_proposal`의 `UPDATE`가 없어(bot-deploy의 역할 SQL도 회수함) `recorded_at`은 그대로임
- 아래 근거의 `then`은 이 값이 아니라 이력(`valid_from`)의 시각으로 찾음. 근거의 이력이 DB의 시각이라 API 서버의 시각인 `recorded_at`과 견주면 어긋남

### 승인자가 보는 근거

`GET /v1/proposals/{id}?viewer=person:<id>`는 응답에 `evidence`를 더함. `evidence_refs`와 순서와 수가 같음

```json
"evidence": [
  {"state": "changed", "type": "Alert", "id": "alert:1", "observed_at": "2026-12-31T00:05:00Z", "stale": false,
   "changed": ["severity"], "omitted": [], "now": {"severity": "page"}, "then": {"severity": "low"}},
  {"state": "unavailable", "stale": null, "changed": [], "omitted": []}
]
```

(`now`와 `then`에는 유형의 속성이 모두 있음. 여기서는 하나만 적음)

| `state` | 뜻 |
|---|---|
| `same` | 제안한 뒤 값이 그대로임 |
| `changed` | 값이 달라짐. 달라진 속성은 `changed` |
| `deleted` | 출처에서 지워짐. `now`가 없고 `then`만 있음 |
| `unavailable` | 없거나 `viewer`가 볼 수 없음. 둘을 구분하지 않고 유형과 ID도 주지 않음 |

- `now`는 온톨로지의 지금 값, `then`은 제안을 기록한 때의 값. 뒤의 것은 이력에서 찾고, 찾지 못하면 `then`이 없고 `changed`임
- `stale`은 `query.md` 「`stale`」과 같음. 재대조가 다시 읽지 않는 객체와 지워진 객체는 `null`
- 다시 읽기만 한 객체(`observed_at`, `source_version`만 바뀜)는 `same`
- 볼 수 있는지는 `viewer`의 지금 표지와 객체의 지금 표지로 판단함. 모르는 사람과 퇴사자는 모두 `unavailable`
- 게이트는 `unavailable`인 근거를 지우지 말고 승인자에게 「볼 수 없는 근거가 있음」을 알려야 함. 값은 `viewer`에게만 보이는 자리에 씀. 방에 게시하는 카드에 넣으면 못 보는 사람에게도 보임
- `omitted`는 값을 넣지 않은 속성. 가림 속성(도구 ID, 작성자 로그인)과 1KiB를 넘는 값, 값의 합이 128KiB를 넘은 뒤의 속성. bot-approval의 클라이언트가 256KiB를 넘는 응답을 버리기 때문. 큰 값도 달라졌는지는 `changed`로 알 수 있음
- `viewer`가 없으면 응답이 전과 같음. 접수와 서명은 근거를 쓰지 않으므로 붙이지 않음
- `viewer`가 `person:`으로 시작하지 않거나 둘이면 400. 근거를 읽지 못하면 제안도 돌려주지 않고 503

### 같은 대상의 지난 제안

`viewer`를 주면 응답에 `past`도 더함. 액션과 대상(`target_ref`)이 이 제안과 같은 끝난 제안을 최근에 끝난 것부터 5개까지 줌. 코드는 `api/past.go`

```json
"past": [
  {"ended_at": 1800000900, "status": "executed", "execution": {"result": "succeeded", "readback_ok": true}, "outcomes": [{"kind": "wrong_block", "value": true}]},
  {"ended_at": 1800000000, "status": "rejected", "refusal": "wrong_target", "outcomes": []}
]
```

| 필드 | 값 |
|---|---|
| `ended_at` | 그 상태가 된 때(`proposal_event.occurred_at`). 유닉스 초 |
| `status` | `rejected`, `expired`, `executed`, `failed` |
| `refusal` | 거절하거나 실패한 이유의 코드. 없으면 필드가 없음 |
| `execution` | 실행 결과. 실행하지 않고 끝났으면 필드가 없음 |
| `outcomes` | 나중에 맞았는지의 판정(`outcomes.md`). 없으면 빈 목록. 아직 판정하지 않은 것과 `viewer`가 볼 수 없는 것을 구분하지 않으므로 「맞았음」으로 읽으면 안 됨 |

- 요청자, 승인자, 거절한 사람, 제안 ID, 파라미터, 이유 글은 주지 않음. 사람별로 세지도 않음. 사람을 평가하는 자료가 아님
- `viewer`가 지금 볼 수 있는 제안과 판정만 나옴. 볼 수 없는 것은 있다는 것도 알리지 않음. 모르는 사람과 퇴사자에게는 빈 목록
- 게이트는 근거의 값처럼 `viewer`에게만 보이는 자리에 씀
- 접수 때 거부한 제안(`refused`)은 뺌. 승인자에게 간 적이 없고, 봇이 대상의 상한에 닿아 되풀이하면 다섯 자리를 모두 차지함
- 만료를 기록하는 쪽이 아직 없어 기한만 지난 제안은 나오지 않음(「런타임이 읽는 상태」)
- 새로 만드는 액션의 대상은 만들 자리임. `create_issue`와 `open_pr`는 같은 저장소의 지난 제안이 나오고, 같은 이슈나 PR이라는 뜻이 아님

## 서명 직전 확인

`GET /v1/proposals/{id}/sign-check`. 승인 게이트가 승인을 누를 때마다 부름. 형식은 bot-approval `docs/gate-api.md` 「서명 직전 확인 API」. 코드는 `proposals/sign.go`.

```json
{"proposal_id": "p-1", "action_type_version": "0123456789abcdef", "checked": ["public_only", "max_width", "not_allowlisted", "no_active_overlap"],
 "refused": "no_active_overlap", "current_sha": "", "stale": false}
```

- 부를 때마다 정의의 `stages`에 `sign`이 있는 규칙을 적은 순서로 다시 돌림. 접수할 때의 판정과 기록한 `bound_sha`는 돌려주지 않음
- 규칙은 접수할 때처럼 모든 객체를 보는 주체로 읽고, 규칙과 커밋을 트랜잭션 하나의 같은 상태에서 읽음. 상한(`limits`)과 기한은 보지 않음
- 처음 어긋난 규칙이 `refused`이고 뒤의 규칙은 돌리지 않음. `checked`에는 어긋난 규칙까지 들어 있음
- `current_sha`는 `bind_sha`가 `repo_head`이고 대상이 `PullRequest`일 때 그 객체의 지금 `head_sha`. GitHub에 바로 묻지 않으므로 수집이 늦은 만큼 옛 커밋일 수 있음
- `stale`은 읽은 객체 가운데 하나라도 `query.md` 「`stale`」이 참인지. 링크는 떠나는 쪽 객체와 함께 쓰이므로 그 객체를 봄. 다시 읽지 않는 기록(`Proposal`, 끝난 `Alert` 등)은 세지 않음
- 첨부의 내용을 읽는 규칙(`attachment_paths_changed`, `attachment_items_max`)은 돌리지 못함. 첨부는 해시만 저장함. `checked`에서 빠지므로 게이트가 서명하지 않음

| 상태 | `code` | 때 |
|---|---|---|
| 401, 403, 413 | `unauthorized`, `wrong_caller`, `too_large` | 서명이 틀림, `approval`이 아님, 본문이 4KiB를 넘음 |
| 404 | `unknown_proposal` | 없거나 거부되거나 끝난 제안. `GET /v1/proposals/{id}`와 같음 |
| 409 | `action_changed` | 제안한 뒤 정의가 바뀜. 새 제안이 필요함 |
| 503 | `sign_check_unavailable` | 규칙을 돌리지 못함, 대상의 지금 커밋을 모름, 1.5초를 넘김 |

액션마다 게이트가 서명할 수 있는지

| 액션 | 결과 |
|---|---|
| `post_review_comment` | 서명하지 못함. 첨부를 읽는 규칙 둘이 `checked`에 없음 |
| `open_pr`, `promote_deploy`, `rollback_deploy` | 접수할 때 `bound_sha_unknown`으로 거부돼 여기까지 오지 않음. 만들 PR의 저장소와 설정 저장소의 지금 커밋이 온톨로지에 없음 |
| 나머지 | 서명할 수 있음 |

## 승인 기록

승인 게이트가 일어난 일마다 하나씩 보냄. `kind`는 bot-approval `approval.EventKind`와 같은 이름.

| `kind` | 더하는 기록 | 제안의 상태 |
|---|---|---|
| `approval` | `Approval`(`approve`)과 `approval_of` | 그대로 |
| `signed` | 사건 `approved` | `approved` |
| `rejected` | `Approval`(`reject`)과 `approval_of`, 사건 `rejected`와 `refusal`(아래 「거절 이유」) | `rejected` |
| `failed` | 사건 `failed`와 `refusal`(`sign_failed` 등) | `failed` |

- 승인자는 `person:<id>`나 정책 승인의 `policy:<액션>@<버전>`. 사람이면 클릭할 때 확인한 `role`이 필수
- 승인 수가 찼는지, 승인자가 자격이 있는지는 다시 보지 않음. 판단은 게이트가 함
- 순서가 바뀌어 와도 받음. 끝난 상태는 뒤에 온 사건이 바꾸지 않음(`object-store.md` 「액션 기록의 연쇄」)
- 접수 때 거부한 제안의 결정은 409
- 클릭이 거부된 일(`self_approval` 등)은 제안의 상태를 바꾸지 않아 받지 않음. bot-record에 남음

### 거절 이유

`rejected`의 `refusal`은 아래 코드만 받고 `proposal_event.refusal`에 남김

| 코드 | 뜻 |
|---|---|
| `wrong_target` | 대상이 틀림 |
| `weak_evidence` | 근거가 틀리거나 모자람 |
| `already_done` | 이미 처리함 |
| `not_needed` | 필요 없음 |
| `bad_timing` | 지금은 안 됨 |
| `other` | 그 밖 |

- 선택 값임. 이유를 묻지 않는 옛 카드와 옛 게이트의 거절은 이유 없이 기록함
- 모르는 코드는 400 `bad_request`이고 아무것도 기록하지 않음. 자유 글은 받지 않음. 개인정보나 지시문이 섞일 수 있음
- 처음에 기록한 이유가 남음. 같은 결정이 다시 오거나, 코드만 다른 결정이 오거나, 이유 없이 기록한 뒤에 이유가 와도 200이고 바뀌는 것이 없음. 액션 기록은 고칠 수 없고, 제안은 처음 거절에서 이미 끝남. 409로 답하지 않는 이유: 게이트는 모르는 409를 다시 보내므로 그 제안의 다음 결정이 막힘
- 이 값을 모르는 판의 온톨로지는 400으로 답하고, 게이트는 400을 받은 결정을 다시 보내지 않음. 온톨로지를 먼저 배포한 뒤에 게이트가 이유를 보내야 함

## 거절 이유 세기

봇의 제안이 왜 거절됐는지 주, 액션, 봇, 이유마다 셈. DB의 superuser로 실행함(`docs/runbooks/README.md` 「명령 준비」)

```sql
-- ontology
SELECT date_trunc('week', v.occurred_at AT TIME ZONE 'UTC')::date AS week, p.action_type, substr(p.requested_by, length('bot:') + 1) AS bot,
       coalesce(v.refusal, '-') AS refusal, count(*)
  FROM proposal_event v JOIN obj_proposal p ON p.id = v.proposal AND p.status = v.status
 WHERE v.status = 'rejected' AND starts_with(p.requested_by, 'bot:')
 GROUP BY 1, 2, 3, 4 ORDER BY 1 DESC, 2, 3, 4
```

- `week`는 UTC 월요일. `-`는 이유 없이 거절한 것
- 거절한 사람과 요청한 사람은 넣지 않음. 사람을 평가하는 자료가 아님
- 비공개 저장소의 제안도 셈. 결과에는 액션, 봇, 코드, 수만 있음
- 하루 수 API에 넣지 않은 이유: 이 API의 응답에는 봇 이름과 수만 나간다고 정했고(`daily-counts.md`), 제안한 날로 세므로 거절한 주와 맞지 않음
- 저장된 질의로 만들지 않은 이유: 저장된 질의는 객체만 읽고 묶어 세지 못함. 이유는 객체가 아닌 `proposal_event`에 있음

## 실행 기록

실행기가 readback까지 끝낸 뒤 한 번 보냄. 서명한 호출자가 정의의 `executor`와 같아야 함.

- `result`, `reason`, `external_ref`는 bot-guard `docs/design/tasks/bg-5.md`의 판정과 같은 값
- `readback_ok`는 `reason`이 `readback_ok`일 때만 참. 사람이 확정한 성공(`human`)은 거짓
- `result`는 `succeeded`나 `failed`. bot-guard의 `unknown`은 확정된 뒤에 보냄. 그때까지 제안은 `approved`로 남음
- `Execution`의 ID는 `execution:<nonce>`. 승인 문서 하나는 한 번만 실행되므로 다시 보낸 결과는 더하지 않고, 같은 nonce의 다른 결과는 409 `execution_conflict`
- 서명했다는 사건보다 먼저 올 수 있어 `pending`인 제안의 결과도 받음
- 이미 끝난 제안의 결과는 409 `proposal_closed`

성공이면 같은 트랜잭션에서 `ontology_edits`를 적은 순서로 적용함. 규칙은 `tasks/on-action-schema.md` 「온톨로지 편집」.

- 만든 객체는 제안의 표지를 물려받음. `IpBlock`만 늘 `security`(`architecture.md` 「표지」). 제안의 표지를 붙이면 차단 목록을 대조하는 `svc:reconcile-ops`가 읽지 못함
- 편집이 하나라도 실패하면 실행도 기록하지 않고 503. 같은 결과를 다시 보내면 됨
- 제안한 때의 정의와 지금 정의의 버전이 다르면 409 `action_changed`. 무엇을 편집할지 알 수 없어 기록하지 않음. 정의를 바꾸는 배포는 그 액션의 끝나지 않은 제안이 없을 때 함

## 런타임이 읽는 상태

`GET /v1/proposals/{id}/status`. 제안을 낸 워크플로가 결과를 기다리며 읽음. 온톨로지가 런타임에 알리지는 않음.

```json
{"proposal_id": "p-1", "status": "failed", "refusal": "readback_absent",
 "requested_by": "bot:example", "on_behalf_of": "person:1", "expires_at": 1800003600,
 "execution": {"result": "failed", "readback_ok": false, "started_at": 1800000000, "finished_at": 1800000003}}
```

| `status` | 뜻 | 더 바뀌나 |
|---|---|---|
| `pending` | 승인을 기다림 | 바뀜 |
| `approved` | 승인 문서에 서명함. 실행을 기다림 | 바뀜 |
| `refused` | 접수 때 거부함. 이유는 `refusal` | 끝 |
| `rejected` | 승인자가 거절함. 고른 이유는 `refusal`. 이유 없이 거절했으면 필드가 없음 | 끝 |
| `expired` | 기한이 지났다고 기록함 | 끝 |
| `executed` | 실행에 성공함 | 끝 |
| `failed` | 서명이나 실행에 실패함. 이유는 `refusal`. `execution`이 없으면 실행 전에 실패한 것임 | 끝 |

- 기록한 상태를 그대로 줌. 만료를 기록하는 쪽이 아직 없어 `expires_at`이 지나도 `pending`이나 `approved`로 남음. 부르는 쪽이 `expires_at`으로 기다림을 끝냄. 기한 전의 결정이 늦게 도착하면 그 뒤에도 상태가 바뀔 수 있음
- 끝난 제안은 200, 없는 제안과 지워진 제안은 404 `unknown_proposal`. `GET /v1/proposals/{id}`는 전처럼 끝난 제안에도 404
- `requested_by`와 `on_behalf_of`는 제안할 때 서명된 토큰에서 정한 값이고 `GET /v1/proposals/{id}`와 같음. 게시기가 승인 카드를 올리기 전에 카드의 요청자와 견줌. 카드 글은 워커를 거쳐 오고, 게시기는 `slack:<팀>/<사용자>`를 `person:<id>`로 바꾸지 못함. 사람이 없으면 `on_behalf_of`가 빈 글자고, 필드가 없으면 이 값을 주기 전의 서버임
- 파라미터, 대상, 이유, 근거, 승인자, `external_ref`는 주지 않음. `external_ref`에는 `edge/203.0.113.0/24`처럼 파라미터의 값이 들 수 있음
- 어느 봇의 제안인지 보지 않음. 런타임은 모든 봇의 워크플로를 돌림
- 다시 읽는 간격은 정하지 않음. 503과 연결 실패는 다시 읽음

## 다시 보내기(승인과 실행)

- 503과 연결 실패는 같은 내용을 다시 보냄. 409와 400은 다시 보내도 같음

## 리뷰를 숨기기 전의 조회

bot-guard는 `dismiss_review_comment`를 실행하기 직전에 `GET /v1/reviews/{id}`로 그 리뷰를 올린 실행을 읽어 승인과 견줌. 게시는 게시기가 해 bot-guard에는 기록이 없음. 형식은 bot-guard `docs/design/v0.1-executor.md` 「`dismiss_review_comment`」가 원본.

```json
{"review_id":"9001","action_type":"post_review_comment","pr":"pr:R_fake#7","result":"succeeded"}
```

| 상태 | `code` | 때 |
|---|---|---|
| 200 | | `external_ref`가 이 번호인 `post_review_comment`의 실행이 하나 있음. `pr`은 그 제안의 `proposal_targets`, `result`는 실행의 결과(`failed`도 그대로 돌려줌) |
| 401, 403 | `unauthorized`, `wrong_caller` | 호출자는 `guard`만 |
| 404 | `unknown_review` | 그런 실행이 없음. 번호가 `^[1-9][0-9]{0,19}$`가 아님 |
| 409 | `ambiguous_review` | 그런 실행이 둘 이상. 어느 PR의 리뷰인지 정할 수 없음 |
| 413 | `too_large` | 본문이 4KiB를 넘음. 본문은 없어도 됨 |
| 503 | `review_unavailable` | 3초 안에 읽지 못함, 실행의 제안이나 대상을 찾지 못함. 원인은 로그에만 |

- 네 값은 모두 기록에서 읽음. 요청한 번호를 되돌려주지 않음
- 다른 액션의 실행은 세지 않음(`review_of_pr`과 같음). 리뷰를 숨긴 실행도 `external_ref`에 같은 번호를 적음
- 제안을 찾지 못한 실행은 건너뛰지 않고 503. 게시인지 알 수 없는데 404로 답하면 기록이 없다는 뜻이 됨
- 비공개 저장소의 리뷰에도 답해야 해 `svc:proposals`로 읽음. 표지로 거르지 않으므로 네 필드 말고는 돌려주지 않음
- bot-guard는 6초까지 기다리고 다시 부르지 않음

## 액션 설정

정의의 `config.<이름>`이 가리키는 값. `ONTOLOGY_ACTION_CONFIG_FILE`에 둠. bot-guard의 `exec.lists`, `exec.windows`와 같은 값이어야 함. 다르면 제안을 통과한 액션이 실행에서 거부됨.

```json
{
  "api_version": "action_config.v1",
  "lists": {"gateways": ["edge"], "never_block": ["198.51.100.0/24"], "issue_containers": ["acme/api"], "issue_labels": ["slow"],
            "deploy_envs": ["staging", "production"], "pr_repos": ["acme/api"]},
  "windows": {"deploy_freeze": [{"start": "2026-12-24T00:00:00+09:00", "end": "2026-12-27T00:00:00+09:00"}]}
}
```

- 정의가 쓰는 이름이 빠지면 시작하지 않음. 비워 두려면 빈 목록을 적음
- `never_block`은 비울 수 없음. 대역이 아닌 값도 시작 오류
- `windows`의 시각은 초 단위로 적음. 초 아래가 있으면 시작 오류. bot-guard는 초 단위로 판정해 초 아래가 있으면 두 판정이 갈림

## 한계

- 서명 단계의 검증은 게이트가 「서명 직전 확인」을 부르도록 켠 액션에서만 돎
- 서명 직전 확인의 `stale`은 읽은 객체만 봄. 겹치는 차단이나 열린 장애가 수집되지 않아 없는 것은 알아채지 못함
- `bound_sha`가 있는 제안은 게이트가 `bound_sha_unsupported`로 거부함. `post_review_comment`는 게이트가 지원할 때까지 접수되지 않음
- bot-approval은 `APPROVAL_SHOW_EVIDENCE=true`일 때만 `viewer`를 보내고 `past`는 아직 읽지 않음. 읽기 전까지 승인자는 지난 제안을 보지 못함
- 대상에 색인이 없어 지난 제안을 찾는 시간은 제안의 수에 비례함. 제안 10만 개에서 응답이 0.1초 남짓이었음(기한은 1초)
- 첨부의 내용을 승인자와 실행기에 넘기는 길이 없음. 승인 문서에는 해시만 있음
- 결정과 `guard`의 실행 결과는 보내는 쪽에서 켜야 옴. 둘 다 기본은 보내지 않음. 끈 동안의 기록은 보내는 쪽의 DB에 남고, 켜면 밀린 것부터 옴
  - 결정: bot-approval의 `APPROVAL_SEND_DECISIONS=true`. 시작할 때, 클릭 뒤, 30초마다 보냄. 끄면 거절하거나 서명한 제안도 실행 결과가 오기 전까지 여기서는 `pending`임
  - 실행 결과: bot-guard 설정의 `[exec.ontology]`(`base_url`, `key_file`). 실행이 끝날 때 한 번 보내고, 못 보낸 것은 `bot-guard exec report`를 주기적으로 불러야 옴. 오지 않으면 실행에 성공한 제안도 `pending`이나 `approved`로 남고 `IpBlock`과 `Mute`가 만들어지지 않음
  - 보낸 것을 400, 404, 409, 413의 정해진 코드로 거부하면 보내는 쪽이 다시 보내지 않음. 원인을 고친 뒤 사람이 다시 보내게 해야 함
- 실행기가 실행 전에 거부한 일(만료, 커밋 불일치)은 받지 않음. 제안은 `approved`로 남아 대상의 상한에 듦
- 사람이 확정한 성공에도 `ontology_edits`를 그대로 적용하므로 `block_ip`가 만드는 `IpBlock.readback_ok`는 참임. 되읽은 것인지는 `Execution.readback_ok`로 봄
- `reason`에 적은 글은 표지로 가리지 않음. 근거에 적지 않은 객체의 내용을 봇이 이유에 옮기면 제안을 볼 수 있는 사람이 모두 봄
- `sensitive_params`를 쓰는 정의가 있으면 시작하지 않음. 해시만 남기면 게이트가 카드를 만들 수 없음
