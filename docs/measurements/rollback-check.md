# 되돌리기 확인 측정

- 만든 방법: `go test -race -v -tags integration -run TestPostgresReleases ./rollback/...`의 출력
- 대상: 데모 서비스의 `--release` 버전과 `rollback/testdata/requests/demo.yaml`(주문 1건 쓰기, 주문 목록 읽기)
- 방식: 옛 버전은 `base`, `--repeat 2`. 확인 한 번에 DB 3개(대조 2, 실제 1)를 새로 만들고 지움

## 결과

| 구분 | 버전 | 결과 |
|---|---|---|
| 결함 | `new-status`, `rename-column`, `unreadable-value`, `changed-unit` | 4건 모두 `fail` |
| 정상 변경 | `add-column`, `expand-column`, `add-index`, `add-table` | 4건 모두 `pass` |
| 같은 버전끼리 | `base` | 11번 모두 `pass`. 거짓 실패 0 |

- 판정이 정해진 답과 다르거나 지우지 못한 DB가 하나라도 있으면 테스트가 실패함

## 명령을 처음부터 끝까지 실행

- 만든 방법: `go test -race -v -tags integration -run TestRollbackCheckOnPostgres ./cmd/deploycheck/`
- 위의 표는 패키지를 바로 부른 결과. 여기서는 `deploycheck`와 `demo`를 빌드해 README의 명령 그대로 실행함
- 옛 버전은 모두 `base`(v1). 실행마다 DB 3개를 만들고 지움

| 새 버전 | `--stores` | 종료 코드 | 출력의 첫 줄 |
|---|---|---|---|
| `add-column` | `postgres` | 0 | `verdict: pass` |
| `rename-column` | `postgres` | 1 | `verdict: fail` |
| `base`(같은 버전) | `postgres` | 0 | `verdict: pass` |
| `add-column` | `postgres,cache` | 3 | `verdict: undecidable (store_unsupported)` |

- 네 번 모두 `rollback.json`에 응답 8개의 판정이, `spans.jsonl`에 한 줄이 남고, 실행 전과 뒤의 DB 목록이 같음
- 접속 URL에 넣은 비밀번호는 표준 출력, `rollback.json`, span에 없음. 서버는 trust 인증이라 비밀번호를 보지 않음

## 환경

| 항목 | 값 |
|---|---|
| Postgres | 18.7, `fsync=off` 컨테이너 |
| Go | 1.27.4 |
| OS, 아키텍처 | darwin/arm64 |
| 실행 날짜 | 2027-01-01. 명령 실행은 2027-01-03 |

## 해석의 한계

- 결함과 정상 변경을 만든 쪽이 답을 아는 데모임. 실제 서비스에서 잡는 비율이나 거짓 경보의 비율이 아님
- 공개 앱의 연속 버전으로 재지 않음. 실제 이전 파일, 큰 스키마, 응답에 드러나지 않는 값에서 어떤지 모름
- 옛 버전의 시험을 새 스키마에서 돌리는 방식이나 정적 검사와 견주지 않음
