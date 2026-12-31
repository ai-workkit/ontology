# Slack 스레드 수집기

- 이슈: #139. 공통 규칙은 `collector.md`, 표지의 규칙은 `markings.md`
- 코드: `collect/thread`, `cmd/collector/slack.go`, `migrations/0032_threads.sql`
- 글의 내용, 쓴 사람, 방의 이름은 저장하지 않고 로그, 오류, Temporal 기록에도 남기지 않음

## 객체

`Thread`의 ID는 `thread:<방 ID>/<첫 글의 시각>`. 예: `thread:C0123/1800000000.000100`

| 속성 | 값 |
|---|---|
| `channel_id`, `thread_ts` | 방 ID, 첫 글의 `ts` |
| `started_at`, `last_at` | 첫 글과 마지막 글의 시각. 답이 없으면 같음 |
| `answered` | 첫 글을 쓴 계정이 아닌 사람이 답함. 봇의 답은 세지 않음 |
| `bot_replies` | 봇이 쓴 답의 수 |
| `resolved` | 채우지 않음. 해결됐는지를 알려 주는 출처가 정해지지 않음 |

- 답이 없는 첫 글도 스레드. 답을 기다리는 질문을 찾는 데 씀
- 봇이 방에 올린 첫 글은 답이 달릴 때 스레드가 됨
- `source_version`은 늘 첫 글의 시각이고 나중에 읽은 쪽이 이김. Slack은 스레드가 바뀐 시각을 주지 않음. 마지막 글의 시각을 쓰면 그 글을 지운 뒤의 상태가 옛것으로 버려짐

## 이벤트

| Slack 이벤트 | 하는 일 |
|---|---|
| `message`(글, 파일을 붙인 글, `/me`, 방에도 보낸 답, 봇의 글) | 그 글이 속한 스레드를 다시 읽음 |
| `message_deleted` | 지운 글이 속한 스레드를 다시 읽음. 첫 글과 답이 모두 없으면 지워진 것으로 적음 |
| `message_changed`, 들어옴과 나감, 반응 | 건너뜀. 저장하는 값이 바뀌지 않음 |
| 1:1 대화(`im`), 여럿의 대화(`mpim`) | 건너뜀 |
| `SLACK_TEAM`이 아닌 워크스페이스 | 건너뜀 |

- 이벤트에서는 방, 시각, 봇인지만 읽고 값은 `conversations.replies`를 끝까지 읽어 정함
- 놓친 이벤트를 찾는 재대조는 없음. 그 스레드에 다음 글이 올라올 때 고쳐짐. 그 전에는 `ontology resync`로 다시 읽음

| 응답 | 동작 |
|---|---|
| `thread_not_found`, `message_not_found` | 지워진 것으로 적음 |
| `channel_not_found`, `not_in_channel` | 저장된 것을 두고 그 이벤트를 건너뜀. 봇이 방에서 빠진 것과 토큰이 틀린 것을 구분할 수 없음 |
| 429 | Slack이 정한 시간 뒤에 다시 읽음 |
| 그 밖의 오류, 끝까지 읽지 못한 쪽 | 재시도. 읽은 데까지는 쓰지 않음 |

## 누가 보는가

스레드마다 표지 `channel:<방 ID>`가 붙고, 그 방의 구성원만 통과함. 공개 방도 같음

| 주체 | 통과하는 `channel:` |
|---|---|
| 사람 | 24시간 안에 읽은 구성원 목록에 있는 방 |
| 사람이 요청한 봇 | 요청자와 같음 |
| 예약 실행 | 소유 팀이나 상위 팀의 방(`Team.channel_id`) 가운데 그 팀이나 하위 팀의 재직 중인 구성원이 한 명이라도 들어 있는 방 |
| `svc:proposals` | 전부 |

- 표지가 빠진 스레드는 아무에게도 보이지 않음(`markings_complete`)
- 공개 방을 모두에게 열지 않는 이유: 방이 비공개로 바뀐 것을 놓치면 스레드가 그대로 보임. 좁게 시작하고 필요하면 넓힘

### 구성원 목록

- `channel_access`에 방마다 한 행. 구성원을 `person:<id>`의 배열로 두고 Slack 계정은 저장하지 않음. 어느 서비스 역할도 읽지 못함
- 예약 `sync-channels`가 30분마다 `users.conversations`(봇이 들어 있는 방)와 `conversations.members`를 읽음. 간격, 기한, 재시도는 `markings.md` 「예약과 시간」의 `sync-access`와 같은 코드(`access.RunList`)
- 쓰기는 `save_channel_access(channel, users, read_at)`로만. `ontology_sync_slack`만 부름
- 거둔 권한은 많아야 58분 안에 반영됨. 급하면 `go run ./cmd/collector slack-access`

| 상황 | 저장된 목록 |
|---|---|
| 방 하나를 끝까지 읽지 못함, 구성원이 비어 있는 응답 | 그대로. 실패로 셈 |
| 방의 목록을 읽지 못함 | 모두 그대로. 활동이 재시도함 |
| 더 늦게 읽은 목록이 이미 있음 | 그대로 |
| 계정과 이어진 `Person`이 없거나 둘 이상 | 그 사람만 빠짐. `unlinked`에 셈. 봇도 여기에 듦 |
| 봇이 방에서 빠짐 | 그대로. 24시간 뒤 통하지 않음 |

| `collector slack-access`의 종료 코드 | 때 |
|---|---|
| 0 | 모두 맞춤 |
| 1 | 맞추지 못한 방이 있음 |
| 2 | 잘못된 인자 |
| 3 | 설정이 틀림, 방의 목록이나 DB를 읽고 쓰지 못함 |

## 설정

`SLACK_TEAM`이 없으면 수집기와 예약이 켜지지 않음

| 환경 변수 | 값 |
|---|---|
| `SLACK_TEAM` | 워크스페이스 ID(`T...`). inbox의 `tenant`와 같음 |
| `SLACK_TOKEN_FILE` | 봇 토큰(`xoxb-`) 파일의 경로. 부를 때마다 읽어 바꾼 토큰이 바로 쓰임. 사용자 토큰은 받지 않음 |

- 봇 토큰의 scope: `channels:read`, `groups:read`, `channels:history`, `groups:history`. 쓰기 scope는 주지 않음
- 관문의 Slack 앱이 `message.channels`, `message.groups` 이벤트를 받아야 함. 지금 받는지는 이 저장소에서 확인하지 못함
- 수집할 방에는 봇을 넣음. 넣지 않은 방은 이벤트도 목록도 오지 않음

## 확인

`collect/thread/thread_test.go`, `collect/thread/postgres_test.go`(한글 이름), `authz/bot_postgres_test.go`의 `방의_스레드`. 모두 가짜 Slack 서버를 쓰고 실제 Slack에는 접속하지 않음

| 안전장치 | 빼는 방법 | 실패하는 테스트 |
|---|---|---|
| 방 밖의 사람에게 숨김 | `channel:` 표지를 붙이지 않음 | `TestFetch` |
| 방 밖의 사람에게 숨김 | `markings_complete()`의 `Thread` 줄을 지움 | `방의_스레드` |
| 예약 실행의 방 | `team_markings()`에서 팀의 방이나 구성원 가운데 하나를 보지 않음 | `방의_스레드` |
| 끝없이 남는 목록 금지 | `fresh_channel_access`의 조건을 지움 | `하루가_지난_목록` |
| 늦게 온 목록이 넓히지 않음 | `save_channel_access()`의 `read_at` 비교나 앞선 시각의 상한을 지움, 읽은 뒤의 시각을 씀 | `늦게_온_목록` |
| 실패 때 넓히지 않음 | 읽지 못한 목록이나 빈 목록을 저장함 | `실패하면_그대로` |
| 누구인지 모르는 계정 | 두 사람의 계정이나 지운 사람을 넣음 | `계정과_사람` |
| 목록의 쓰기 | `save_channel_access()`의 `REVOKE`를 지움 | `권한` |
| 1:1과 여럿의 대화를 읽지 않음 | `channel_type`을 보지 않음 | `TestRefs` |
| 다른 워크스페이스 | `tenant`를 보지 않음 | `TestRefs` |
| 답이 있는지 | 첫 글을 쓴 사람의 답도 셈 | `TestFetch` |
| 봇이 빠진 방의 스레드 | `not_in_channel`을 지워진 것으로 봄 | `TestFetch_Refused` |
| 지운 답이 반영됨 | 버전으로 마지막 글의 시각을 씀 | `스레드는_하나` |
| 끝까지 읽음 | `has_more`만 있고 다음 쪽이 없는 응답이나 되풀이되는 쪽을 받아들임 | `TestFetch_Refused` |
| 글을 남기지 않음 | 오류에 응답의 본문을 넣음 | `TestFetch_Refused` |
| 봇 토큰만 | `xoxb-`를 보지 않음 | `TestNew_RejectsBadSetup` |

## 한계

- 실제 Slack 응답으로 확인하지 않음. 응답의 모양은 공개된 문서를 따름
- 이벤트마다 스레드를 처음부터 읽음. 답이 많은 스레드는 글마다 여러 쪽을 읽어 속도 제한에 걸릴 수 있음
- 사람이 방을 나가도 다음 동기화까지는 스레드의 시각과 답 여부가 보임
- 봇을 넣은 비공개 방의 ID는 로그 `방의 구성원 목록을 바꾸지 못함`에 남음
