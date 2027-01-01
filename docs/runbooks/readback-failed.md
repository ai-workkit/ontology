# 되읽기 실패

명령을 실행하는 곳은 [명령 준비](README.md#명령-준비).

## OntologyReadbackFailed

실행기가 `block_ip`나 `promote_deploy`를 실행한 뒤 대상을 다시 읽었는데 승인한 내용과 다름. 막았다고 믿는 IP가 열려 있거나, 승인하지 않은 버전이 배포됐을 수 있음.

- 경보는 한 시간 뒤 스스로 꺼짐. **꺼진 것은 고쳐졌다는 뜻이 아님**
- 자동으로 다시 실행하지 않음. 승인 하나로 두 번 실행할 수 없음

### 1. 어느 제안인지

```sql
-- ontology
SELECT v.occurred_at, p.id AS proposal, p.action_type, p.params, v.refusal AS reason, e.external_ref, p.requested_by
  FROM proposal_event v JOIN obj_proposal p ON p.id = v.proposal JOIN obj_execution e ON e.proposal = p.id
 WHERE v.status = 'failed' AND v.refusal LIKE 'readback\_%' AND p.action_type IN ('block_ip', 'promote_deploy')
 ORDER BY v.occurred_at DESC LIMIT 10
```

| `reason` | 뜻 |
|---|---|
| `readback_absent` | 대상에 아무것도 없음. 적용되지 않음 |
| `readback_mismatch` | 다른 값이 있음. 일부만 적용됐거나 다른 사람이 바꿈 |

실행기의 기록(`bot-guard`)에서 같은 제안의 `detail`을 봄. 대상의 어떤 값이 달랐는지 적혀 있음

### 2. `block_ip`

보안 당번과 함께 봄

1. 게이트웨이의 차단 목록에서 `params.cidr`을 직접 찾음. 온톨로지의 `IpBlock`은 성공한 실행만 담으므로 여기에 없는 것이 정상임
2. 없으면 공격이 이어지는지 봄. 이어지면 새로 제안해 승인받음. 게이트웨이가 쓰기를 받지 못하는 상태면 새 제안도 실패하므로 게이트웨이부터 고침
3. 다른 값이 있으면 누가 언제 바꿨는지 게이트웨이의 기록에서 확인하고, 잘못 막힌 대역이면 `unblock_ip`를 제안하거나 보안 당번이 직접 풂
4. 직접 바꿨으면 이유와 시각을 기록에 남김. 그 대역이 온톨로지에 `IpBlock`으로 있으면 재대조가 15분 안에 `readback_ok`를 거짓으로 적음

### 3. `promote_deploy`

배포 당번과 함께 봄

1. 설정 저장소에서 `params`의 환경과 서비스가 가리키는 버전을 봄
2. 승인한 버전이 아니면 `rollback_deploy`를 제안함
3. 아무것도 바뀌지 않았으면 설정 저장소의 권한과 충돌을 보고 새로 제안함

### 4. 끝났는지 확인

대상을 직접 다시 읽어 바라는 상태인지 봄. 새 실행이 성공했으면 아래에 `readback_ok`가 참인 행이 생김

```sql
-- ontology
SELECT p.id AS proposal, p.action_type, e.result, e.readback_ok, e.observed_at
  FROM obj_execution e JOIN obj_proposal p ON p.id = e.proposal
 WHERE p.action_type IN ('block_ip', 'promote_deploy', 'unblock_ip', 'rollback_deploy') ORDER BY e.observed_at DESC LIMIT 10
```

- 결과를 확정하지 못한 실행(`readback_undetermined`)은 온톨로지에 오지 않음. bot-guard에서 봄
