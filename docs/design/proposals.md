# 제안 API

봇이 낸 변경 제안을 받아 정의에 맞는지 보고, 기록하고, 승인 게이트(bot-approval)에 접수시킴. 형식은 `api/openapi.yaml`, 코드는 `proposals/`와 `api/proposal.go`.

| 경로 | 부르는 쪽 | 하는 일 |
|---|---|---|
| `POST /v1/proposals` | `propose` 범위의 봇 토큰(wltoken.v1) | 제안을 기록하고 접수시킴. 승인 카드를 돌려줌 |
| `GET /v1/proposals/{id}` | `approval`의 서명 | 승인할 내용. 형식은 bot-approval `docs/gate-api.md` 「제안 API 응답 형식」 |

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
- 이미 있는 객체를 바꾸는 액션이면 `proposal_targets` 링크를 더함. 새로 만드는 액션은 대상이 아직 없어 `target_ref`만 남김
- `proposed_in`이 가리키는 `BotRun`은 실행이 끝난 뒤 생김. 그때까지 링크는 보이지 않고 `run` 속성으로 찾음

## 승인 게이트가 읽는 제안

- `pending`과 `approved`만 돌려줌. 거부되거나 끝난 제안은 404라 승인할 수 없음
- 비공개 표지가 붙은 제안도 돌려줌. 승인자가 볼 카드는 게이트가 만들고, 누가 승인할 수 있는지는 `role-check`가 봄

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

## 한계

- 서명 단계의 검증은 아직 돌지 않음. `action-types.md`는 서명 직전에 규칙을 다시 보라고 하지만 게이트에는 규칙을 부르는 코드가 없음
- `bound_sha`가 있는 제안은 게이트가 `bound_sha_unsupported`로 거부함. `post_review_comment`는 게이트가 지원할 때까지 접수되지 않음
- 첨부의 내용을 승인자와 실행기에 넘기는 길이 없음. 승인 문서에는 해시만 있음
- `reason`에 적은 글은 표지로 가리지 않음. 근거에 적지 않은 객체의 내용을 봇이 이유에 옮기면 제안을 볼 수 있는 사람이 모두 봄
- `sensitive_params`를 쓰는 정의가 있으면 시작하지 않음. 해시만 남기면 게이트가 카드를 만들 수 없음
