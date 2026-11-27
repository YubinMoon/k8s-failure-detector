# Metrics Collector 구현

> 상태: **구현**. 단위 테스트를 통과했습니다. 클러스터 배포와 전체 시스템 테스트는 Web UI까지 구현한 뒤 진행합니다.

Metrics Collector는 [설계 문서](metrics-collector.md)대로 구현했습니다. 이 문서에는 설계와 달라진 점이나 구현에서 구체화한 내용만 적고, 적지 않은 내용은 설계 문서와 같습니다. 각 절 번호는 설계 문서의 절 번호와 같습니다.

- **코드**: `cmd/collector`(진입점·서버 조립), `internal/collector`(gRPC 핸들러·수신 검사), `internal/store`(SQLite 저장·조회·보존 삭제), `internal/config`(설정 읽기·검증), `proto/detection/collector.proto`(조회 계약)
- **배포**: 배포 파일은 아직 없습니다. 전체 시스템 테스트를 준비할 때 작성합니다(6절).
- **테스트**: `go test -count=1 ./...`

## 4. 저장

- **SQLite 드라이버**: 순수 Go 드라이버 `modernc.org/sqlite` v1.61.1을 사용합니다.
- **표와 색인**: 시작할 때 8개 표와 각 표의 기준 시각 색인(`heartbeats`는 `received_at`, 나머지는 `observed_at`)이 없으면 생성합니다.

## 5. 조회

- **조회 계약**: `proto/detection/collector.proto`(패키지 `detection`, 서비스 `detection.Collector`)에 `Query(QueryRequest) returns (QueryResponse)`를 정의하고 `protoc`로 코드를 생성했습니다.
- **정렬**: 각 표는 기준 시각 오름차순, 같은 시각이면 저장된 순서(`rowid`)로 돌려줍니다.

## 6. 배포 구성

배포 파일(Dockerfile, Kubernetes 매니페스트)은 아직 없습니다. Web UI까지 구현한 뒤 전체 시스템 테스트를 준비하면서 작성합니다. 아래는 지금 코드에 정해진 내용입니다.

- **종료 대기 한도**: 종료 신호를 받으면 gRPC health를 `NOT_SERVING`으로 바꾼 뒤 최대 5초 동안 진행 중인 호출이 끝나기를 기다리고(`GracefulStop`), 한도를 넘기면 강제 종료(`Stop`)한 뒤 보존 루프를 정리하고 DB를 닫습니다.
- **설정 빈 값 처리**: `DB_PATH`는 환경 변수가 없을 때만 기본값(`/data/collector.db`)을 쓰고, 빈 문자열이나 공백으로 명시하면 오류로 종료합니다. `GRPC_PORT`와 `RETENTION`은 미설정 또는 빈 문자열이면 기본값(`9000`, `24h`)을 씁니다.

## 7. 테스트

- 단위 테스트만 수행했습니다(`internal/config`, `internal/store`, `internal/collector`, `cmd/collector`).
- 가짜 저장소 대신 테스트마다 임시 디렉터리의 실제 SQLite 파일과 `bufconn`·로컬 TCP 리스너를 사용했습니다.
- 클러스터 배포, 저장소 클래스 확인, 장시간 데이터 양·조회 시간 측정은 Web UI 구현 뒤 전체 시스템 테스트에서 진행합니다.
