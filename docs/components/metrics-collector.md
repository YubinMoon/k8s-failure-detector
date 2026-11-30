# Metrics Collector

> 상태: **구현**. 단위 테스트를 통과했고, kind와 학교 클라우드 클러스터에서 확인했습니다.
Metrics Collector는 클러스터에 **하나만** 배포되어, 모든 노드의 Monitoring Agent가 보낸 수집 데이터와 Heartbeat를 받아 검사·정규화한 뒤 SQLite 파일에 저장합니다. Detection Engine은 저장된 관측값을 Collector에 조회해 장애를 판정하고, Dashboard는 같은 방법으로 조회해 메트릭 그래프를 그립니다. Agent가 따로 보내는 연결 데이터도 저장했다가 Dashboard의 [서비스 토폴로지](bonus-topology.md)에 돌려줍니다. Collector는 측정이나 장애 판정을 하지 않습니다.

## 목차

1. [역할과 범위](#1-역할과-범위)
2. [코드 구성](#2-코드-구성)
3. [받는 데이터](#3-받는-데이터)
4. [수신 검사와 정규화](#4-수신-검사와-정규화)
5. [저장](#5-저장)
6. [조회](#6-조회)
7. [설정과 배포 구성](#7-설정과-배포-구성)
8. [테스트](#8-테스트)
9. [알려진 한계](#9-알려진-한계)

## 1. 역할과 범위

Collector는 다음 경로로 데이터를 주고받습니다.

- **Agent → Collector**: 각 노드의 Agent가 데이터 묶음, Heartbeat, 연결 데이터를 gRPC로 보냅니다. Collector는 이 호출을 받는 gRPC 서버입니다.
- **Collector → SQLite**: 받은 데이터를 검사하고 정규화해 SQLite 파일 하나에 저장합니다.
- **Detection Engine·Dashboard → Collector**: Detection Engine은 판정을 위해, Dashboard는 메트릭 그래프와 서비스 토폴로지를 위해 기간을 정해 저장된 관측값을 gRPC로 조회합니다.
- **Collector 자신**: 보존 기간이 지난 데이터를 주기적으로 지웁니다.

Collector가 하는 일은 수신(Receive), 정규화(Normalize), 저장(Store), 조회(Query), 보존(Retention)입니다.

Collector가 하지 않는 일은 다음과 같습니다.

- **측정**: Probe나 리소스 수집을 하지 않습니다. 저장하는 측정값은 모두 Agent가 보낸 값입니다.
- **판정**: 임계값 비교, 서비스 상태(UP/WARN/DOWN) 결정, 장애 이벤트 생성은 Detection Engine이 맡습니다.
- **계산**: 비율, p95, 평균 같은 값을 만들지 않고 받은 값을 그대로 돌려줍니다.
- **REST**: HTTP(REST) 서버를 두지 않습니다. Agent, Detection Engine, Dashboard와 모두 gRPC로만 통신합니다.

Collector를 여러 개로 나누지 않는 이유는 저장소를 나누고 서로 맞추는 문제가 생기기 때문입니다.

## 2. 코드 구성

Collector는 Go로 작성한 프로그램 하나이며, Agent와 같은 Go 모듈에서 같은 protobuf 정의로 빌드합니다. 진입점 `cmd/collector`가 gRPC 서버와 SQLite 저장소를 조립합니다.

### 패키지

- **`cmd/collector`**: 진입점입니다. 설정을 읽고, gRPC 서버에 서비스를 등록하고, 보존 기간 삭제 루프를 돌리고, 종료를 처리합니다.
- **`internal/collector`**: gRPC 호출을 받는 부분입니다. `collector.go`는 `Report`, `Heartbeat`, `Query` 세 호출을, `topology.go`는 서비스 토폴로지용 `ReportConnections`, `QueryConnections` 두 호출을 받아 검사·저장·조회를 부르고, 결과를 gRPC 상태 코드로 바꿉니다. `validate.go`는 수신 검사(4절)를 합니다. 서버 하나(`Server`)가 `agent.Collector`, `detection.Collector`, `agent.Topology`, `detection.Topology` 네 서비스를 함께 구현합니다. 두 패키지에 같은 이름의 서비스가 있어 겹치는 Go 이름(`UnimplementedCollectorServer`, `UnimplementedTopologyServer`)은 `detection` 쪽을 구조체로 한 번 감싸 함께 물려받습니다.
- **`internal/store`**: SQLite 저장소입니다. `schema.go`는 표 11개(기본 8개, 서비스 토폴로지용 3개)와 색인을 정의하고, `store.go`는 DB 열기, 수집 데이터·Heartbeat 저장, 보존 기간 삭제를 맡습니다. `query.go`는 기간 조회를, `topology.go`는 연결 데이터의 저장과 조회를 맡습니다.
- **`internal/config`**: `collector.go`에서 환경 변수를 읽고 검증합니다(7절).
- **`proto/detection`**: Detection Engine·Dashboard와의 조회 계약(`collector.proto`)과 연결 조회 계약(`topology.proto`), `protoc`로 만든 Go 코드입니다. Agent와의 계약은 `proto/agent/collector.proto`와 `proto/agent/topology.proto`를 그대로 씁니다.

### 시작과 종료

1. 설정을 읽고 검증합니다. 잘못된 값이 있으면 바로 종료합니다.
2. gRPC 포트를 엽니다.
3. SQLite 파일을 열고, 표와 색인이 없으면 만듭니다.
4. 보존 기간이 지난 행을 한 번 지웁니다. 실패해도 경고만 남기고 계속합니다.
5. gRPC 서버에 `agent.Collector`, `detection.Collector`, `agent.Topology`, `detection.Topology`, `grpc.health.v1.Health` 다섯 서비스를 등록하고 health를 `SERVING`으로 둡니다.
6. 1분마다 보존 기간 삭제를 하는 루프와 gRPC 서버를 시작합니다.
7. 종료 신호를 받으면 health를 `NOT_SERVING`으로 바꾸고, 진행 중인 호출이 끝나기를 최대 5초 기다린 뒤(`GracefulStop`), 한도를 넘기면 강제 종료(`Stop`)합니다. 그다음 보존 루프를 멈추고 DB를 닫습니다.

## 3. 받는 데이터

Agent와의 계약은 Agent가 이미 쓰는 protobuf 정의(`proto/agent/collector.proto`, 서비스 `agent.Collector`)입니다. Collector는 이 정의를 그대로 구현하며, 필드 구성은 [Monitoring Agent](monitoring-agent.md) 6절 "데이터 구성"을 따릅니다.

- **`Report`**: 수집 데이터 여러 건을 묶어 보냅니다. 데이터 1건에는 한 수집 주기(기본 5초)의 노드 메트릭, Pod·컨테이너 메트릭, 헬스체크, 노드 사이 측정, 누락 사유가 담깁니다.
- **`Heartbeat`**: Agent의 생존 신호입니다. 수집 데이터와 별도 호출로 오며, Agent는 실패한 Heartbeat를 다시 보내지 않습니다.
- **`ReportConnections`**: 연결 데이터입니다. `proto/agent/topology.proto`의 서비스 `agent.Topology`로 수집 주기마다 1건씩 옵니다. 한 주기에 Pod가 연 TCP 연결과 읽지 못한 사유가 담기며, 필드 구성은 [Monitoring Agent](monitoring-agent.md) 6절 "데이터 구성"을 따릅니다. Agent는 실패한 연결 데이터를 다시 보내지 않으므로 순번(`seq`)이 없습니다.

Collector는 Agent의 다음 전송 동작에 맞춰야 합니다.

- **응답 코드에 따른 재전송**: Agent는 `UNAVAILABLE`, `DEADLINE_EXCEEDED`를 받으면 같은 묶음을 나중에 다시 보냅니다. 그 밖의 오류(`INVALID_ARGUMENT` 등)를 받으면 다시 보내지 않고 묶음을 버린 뒤 버린 수(`dropped_reports`)에 더합니다. 그래서 Collector는 다시 받으면 저장할 수 있는 실패에만 `UNAVAILABLE`을 돌려줍니다.
- **중복 도착**: 제한 시간(기본 3초)을 넘겨 실패한 묶음은 Collector가 이미 저장했을 수도 있는데, Agent는 이 묶음을 다시 보냅니다. 다시 보낸 묶음 뒤에는 그 사이에 생긴 새 데이터가 더 붙어 있을 수 있습니다.
- **늦은 도착**: Collector에 보내지 못하는 동안 Agent는 수집 데이터를 최대 120건(기본값, 5초 주기면 약 10분)까지 보관했다가 다시 보냅니다. 그래서 오래전에 관측한 데이터가 나중에 도착할 수 있습니다.
- **연결 유지 확인**: Agent는 연결이 살아 있는지 10초마다 확인 신호(keepalive ping)를 보냅니다. Collector가 이 신호를 너무 잦다고 거부하면 연결이 끊기므로, 5초 간격까지 허용하고 진행 중인 호출이 없을 때도 허용합니다.
- **Agent 재시작**: Agent 컨테이너가 다시 시작되면 `seq`가 0부터 다시 시작합니다. `agent_id`(Pod 이름)는 그대로일 수 있으므로 `seq`만으로는 수집 데이터를 구분할 수 없습니다.
- **메시지 크기**: 묶음 하나는 최대 20건이라 gRPC 기본 수신 한도(4MiB)보다 훨씬 작을 것으로 예상합니다. 한도를 넘으면 gRPC가 `RESOURCE_EXHAUSTED`로 거부하고, Agent는 그 묶음을 다시 보내지 않습니다.

## 4. 수신 검사와 정규화

### 처리 순서

`Report` 호출 하나는 다음 순서로 처리합니다.

1. 묶음 안의 모든 수집 데이터를 검사합니다. 하나라도 잘못되었으면 아무것도 저장하지 않고 `INVALID_ARGUMENT`를 돌려줍니다.
2. Collector 시계로 수신 시각(`received_at`)을 한 번 정해, 묶음의 모든 수집 데이터에 같은 값을 붙입니다.
3. 트랜잭션 하나를 열고 수집 데이터를 차례로 저장합니다. 이미 저장된 데이터는 건너뜁니다(5절 "중복 제거").
4. 모두 저장되면 확정(commit)하고 성공을 돌려줍니다. 저장 중에 오류가 나면 묶음 전체를 되돌리고(rollback) `UNAVAILABLE`을 돌려줘 Agent가 다시 보내게 합니다.

`Heartbeat` 호출도 같습니다. 검사에 실패하면 `INVALID_ARGUMENT`, 저장에 실패하면 `UNAVAILABLE`입니다.

`ReportConnections` 호출은 연결 데이터 1건을 같은 규칙으로 처리합니다. 하나라도 잘못되었으면 데이터 전체를 저장하지 않고 `INVALID_ARGUMENT`를, 저장 중 오류가 나면 트랜잭션을 되돌리고 `UNAVAILABLE`을 돌려줍니다. 연결 데이터에는 수신 시각을 붙이지 않고 중복 제거도 하지 않습니다(5절).

검사는 `internal/collector/validate.go`, 저장은 `internal/store/store.go`(연결 데이터는 `internal/store/topology.go`)가 맡습니다.

묶음 단위로 받거나 거부하는 이유는 잘못된 수집 데이터를 드러내기 위해서입니다. 일부만 저장하고 성공을 돌려주면, 저장하지 않은 데이터가 Agent의 버린 수에도 남지 않습니다. 잘못된 데이터는 Agent와 Collector의 정의가 어긋난 버그이므로, 묶음 전체를 거부해 Agent의 버린 수와 Collector 로그 양쪽에 나타나게 합니다.

### 검사 항목

다음 경우에는 거부합니다.

- **식별자 빈 값**: `agent_id`, `node`와 각 목록 항목의 이름 필드(`interfaces[].iface`, `pods[].namespace`·`pod`, `containers[].name`, `probes[].target_pod`, `node_probes[].target_node`, `missing[].target`·`field`)가 비어 있는 경우
- **시각**: `observed_at`(Heartbeat는 `started_at`, `sent_at`)이 없거나 올바른 시각이 아닌 경우. 저장 형식(UTC 나노초 정수)으로 나타낼 수 없는 범위(약 1678년 이전, 2262년 이후)도 포함합니다.
- **enum**: 값이 `*_UNSPECIFIED`(0번)이거나 정의에 없는 번호인 경우. 값이 비어 있어도 되는 `probes[].protocol`과 `node_probes[].grpc`는 값이 있을 때만 검사합니다.
- **노드 사이 측정**: `node_probes[].tcp`가 없는 경우. TCP 연결은 항상 시도하므로 결과가 있어야 합니다. `grpc`는 TCP 연결이 실패하면 비어 있는 것이 정상입니다.
- **숫자 범위**: 실수 값이 NaN이나 무한대인 경우, `uint64` 값이 2^63 이상인 경우.
  - SQLite는 NaN을 NULL로 저장하므로 "값 없음"과 섞입니다.
  - SQLite 정수는 부호 있는 64비트라 2^63 이상은 그대로 저장할 수 없습니다. 검사에서 거르지 않으면 저장 오류(`UNAVAILABLE`)가 되어 Agent가 같은 묶음을 계속 다시 보냅니다.
- **연결 데이터**: `agent_id`, `node`, `observed_at`과 `missing`은 수집 데이터와 같은 기준으로 검사합니다. 연결 행은 이름 필드(`namespace`, `pod`, `remote`)가 비어 있거나 `rtt_ms`가 NaN·무한대·음수인 경우 거부합니다. 음수 검사는 연결 행의 `rtt_ms`에만 있습니다. 다른 실수 값은 NaN·무한대만 거부합니다.

다음 경우에는 거부하지 않습니다.

- **`optional` 측정값이 비어 있음**: 정상적인 "값 없음"입니다. 사유는 `missing`으로 따로 옵니다. 컨테이너 CPU limit은 limit이 없는 것이므로 사유 없이 비어 있습니다.
- **연결 상대 이름이 비어 있음**: 연결 행의 `remote_namespace`, `remote_service`는 Agent가 상대 주소에 이름을 붙이지 못하면 비어 있습니다. 연결도 `missing`도 없는 연결 데이터도 받아 저장합니다.
- **관측 시각이 Collector 시계와 많이 다름**: 늦게 도착한 수집 데이터인지 노드 시계가 어긋난 것인지 Collector가 구분할 수 없습니다. 그대로 저장하고 수신 시각을 함께 남깁니다.
- **처음 보는 Agent나 노드**: Collector는 Agent 목록을 미리 갖고 있지 않습니다. Kubernetes 노드 목록과의 대조는 Detection Engine이 합니다.
- **빈 묶음**: 저장할 것이 없으므로 아무것도 하지 않고 성공을 돌려줍니다.

### 정규화

- **구조 펼치기**: 수집 데이터 안의 중첩된 목록(인터페이스, Pod, 컨테이너, 헬스체크, 노드 사이 측정, 누락)을 종류별 표의 행으로 펼칩니다. 각 행에는 데이터의 `node`와 `observed_at`을 복사해 붙이고, 컨테이너 행에는 소속 Pod의 namespace, Pod 이름, 서비스도 붙입니다. 그래서 어떤 행이든 다른 표를 거치지 않고 노드, 서비스, 시각으로 찾을 수 있습니다.
- **시각 형식**: 모든 시각을 UTC Unix 나노초 정수로 저장합니다. protobuf `Timestamp` 값을 그대로 옮기므로 정밀도가 줄지 않습니다.
- **수신 시각 추가**: 수집 데이터와 Heartbeat에 Collector가 받은 시각(`received_at`)을 붙입니다. 관측 시각은 각 노드의 시계이고, 수신 시각은 Collector 시계 하나입니다.
- **값 없음 유지**: 비어 있는 `optional` 값은 NULL로 저장합니다. 0으로 채우지 않습니다.
- **단위와 식별자는 그대로**: 단위(ms, bytes, bytes/s, millicores, %)와 식별자(노드 이름, 서비스 이름, `<namespace>/<pod>`)는 Agent가 보낸 값을 바꾸지 않습니다. 서비스 이름을 다시 정하거나 비율을 계산하지 않습니다.

## 5. 저장

### 저장소

- **SQLite 파일 하나**: 별도의 데이터베이스 서버 없이 파일 하나로 표와 SQL 조회를 쓸 수 있고, Collector가 다시 시작해도 기록이 남습니다.
- **드라이버**: C 컴파일러 없이 빌드되는 순수 Go SQLite 드라이버 `modernc.org/sqlite` v1.61.1을 씁니다. 정적 바이너리 하나로 이미지를 만들 수 있습니다.
- **연결 하나**: DB 연결을 하나만 열어, 여러 Agent의 저장과 Detection Engine·Dashboard의 조회가 차례로 실행되게 합니다. 동시에 쓰다가 생기는 잠금 충돌을 처리하지 않아도 됩니다. 저장할 양이 많지 않아(아래 "데이터 양") 차례로 실행해도 충분하다고 봅니다.
- **표 만들기**: 시작할 때 11개 표와 각 표의 기준 시각 색인이 없으면 만듭니다(`internal/store/schema.go`). 표 정의가 `CREATE TABLE IF NOT EXISTS`라서, 표를 새로 더하기만 한 경우에는 쓰던 파일에도 새 표만 더해집니다. 기존 표의 열 구성이 바뀌면 기존 파일을 지우고 새로 만듭니다.

### 저장 형식

- **시각**: `INTEGER`, UTC Unix 나노초
- **값 없음**: `NULL`
- **enum**: `INTEGER`, protobuf에 정의된 번호(예: `PROBE_RESULT_OK` = 1). 조회 응답이 같은 protobuf enum을 쓰므로 이름으로 바꾸는 코드가 필요 없습니다. 번호와 이름의 대응은 `.proto` 파일에서 확인합니다.
- **정수·실수·문자열**: `INTEGER`, `REAL`, `TEXT`
- **bool**: `INTEGER` 0 또는 1

### 표 구성

표는 받는 데이터의 종류마다 하나씩, 기본 수집 데이터와 Heartbeat를 담는 8개와 연결 데이터를 담는 3개(아래 "연결 데이터 표"), 모두 11개입니다. 타입 표기는 [Monitoring Agent](monitoring-agent.md) 6절 "데이터 구성"과 같고, `enum(...)`은 가질 수 있는 값입니다(저장은 번호로 합니다).

```yaml
reports:                                   # 수집 데이터 1건 = 1행, 노드 메트릭 포함
  agent_id: string
  node: string
  seq: uint64
  observed_at: timestamp                   # 기준 시각: Agent 수집 시각
  received_at: timestamp                   # Collector가 받은 시각
  cpu_percent: optional double             # %, 노드 전체 코어 기준
  cpu_cores: optional uint32               # 개
  memory_bytes: optional uint64            # bytes, 사용량
  memory_total_bytes: optional uint64      # bytes, MemTotal
  memory_percent: optional double          # %
  # 중복 제거: (agent_id, seq, observed_at)이 같은 행은 하나만 둔다

interfaces:                                # 노드 인터페이스 (수집 데이터의 node_metrics.network)
  observed_at: timestamp                   # 기준 시각, 수집 데이터에서 복사
  node: string                             # 수집 데이터에서 복사
  iface: string
  rx_bytes: optional uint64                # bytes, 누적
  tx_bytes: optional uint64
  rx_bps: optional double                  # bytes/s
  tx_bps: optional double
  rx_errors: optional uint64               # 개, 누적
  tx_errors: optional uint64
  rx_drops: optional uint64
  tx_drops: optional uint64

pods:                                      # 수집 데이터의 pods
  observed_at: timestamp
  node: string
  namespace: string
  pod: string
  pod_uid: string
  service: string
  workload: string                         # 예: Deployment/cartservice
  phase: string
  ready: bool
  restarts: uint32
  rx_bytes: optional uint64                # Pod 네트워크(network를 펼침), bytes, 누적
  tx_bytes: optional uint64                # hostNetwork Pod는 네 값 모두 비어 있음
  rx_bps: optional double                  # bytes/s
  tx_bps: optional double

containers:                                # 수집 데이터의 pods[].containers
  observed_at: timestamp
  node: string
  namespace: string                        # 소속 Pod에서 복사
  pod: string                              # 소속 Pod에서 복사
  service: string                          # 소속 Pod에서 복사
  name: string
  container_id: string                     # 아직 없으면 빈 값
  cpu_millicores: optional double          # millicores
  cpu_limit_millicores: optional double    # millicores, 비어 있으면 limit 없음
  memory_bytes: optional uint64            # bytes

probes:                                    # 헬스체크 (수집 데이터의 probes)
  observed_at: timestamp
  node: string                             # 측정한 Agent의 노드 = 대상 Pod의 노드
  target_pod: string                       # <namespace>/<pod>
  service: string
  source: string                           # agent:<노드>
  protocol: optional enum(grpc | http | tcp)
  address: optional string                 # Pod IP:port
  result: enum(ok | timeout | refused | http_error | grpc_not_serving | error | not_applicable)
  latency_ms: optional double              # ms, 실패하면 비어 있음
  http_status: optional uint32

node_probes:                               # 노드 사이 측정 (수집 데이터의 node_probes)
  observed_at: timestamp
  node: string                             # 출발 노드 (측정한 Agent의 노드)
  target_node: string                      # 대상 노드
  target_agent_pod: string
  address: string                          # 상대 Agent Pod IP:gRPC 포트
  tcp_result: enum(ok | timeout | refused | error)
  tcp_latency_ms: optional double          # ms, TCP 연결 시간 (RTT)
  grpc_result: optional enum(ok | timeout | grpc_not_serving | error)  # TCP 연결이 실패하면 비어 있음
  grpc_latency_ms: optional double         # ms, RTT로 쓰지 않음

missing:                                   # 값이 비어 있는 항목과 사유 (수집 데이터의 missing)
  observed_at: timestamp
  node: string
  source: enum(procfs | cgroup | pod_netns | kubernetes_api)
  target: string                           # 노드, <namespace>/<pod>, 컨테이너 ID, 인터페이스 이름
  field: string                            # 비어 있는 필드 이름
  reason: enum(first_sample | counter_reset | cgroup_not_found | read_error)

heartbeats:
  received_at: timestamp                   # 기준 시각: Collector가 받은 시각
  agent_id: string
  node: string
  seq: uint64
  started_at: timestamp                    # Agent 시작 시각
  sent_at: timestamp                       # Agent가 보낸 시각
  send_failures: uint64                    # 누적
  dropped_reports: uint64                  # 누적
  # 중복 제거: (agent_id, started_at, seq)가 같은 행은 하나만 둔다
```

연결 데이터 표는 [서비스 토폴로지](bonus-topology.md)에만 씁니다. 연결 데이터의 `missing`을 기존 `missing` 표에 넣으면 기존 `Query` 응답에 섞이므로 `connection_missing`을 따로 둡니다.

```yaml
connection_reports:                        # 받은 연결 데이터 1건 = 1행
  observed_at: timestamp                   # 기준 시각: Agent 수집 시각 (같은 주기 기본 수집 데이터와 같은 값)
  node: string
  agent_id: string
  # 연결도 missing도 없는 주기도 남아, 노드마다 연결 데이터가 마지막으로 온 시각을 알 수 있다

connections:                               # 연결 데이터의 connections, (연 Pod, 상대 주소)마다 1행
  observed_at: timestamp                   # 연결 데이터에서 복사
  node: string                             # 연결 데이터에서 복사 (보낸 Agent의 노드)
  namespace: string                        # 연결을 연 Pod
  pod: string
  service: string
  remote: string                           # 상대 주소 ip:port (Service ClusterIP일 수 있음)
  remote_namespace: string                 # 이름을 붙이지 못하면 빈 값
  remote_service: string                   # 이름을 붙이지 못하면 빈 값
  established: uint32                      # 개, ESTABLISHED 소켓 수
  connecting: uint32                       # 개, SYN_SENT 소켓 수 (응답 없는 연결 시도)
  retransmitting: uint32                   # 개, 재전송 중인 소켓 수
  rtt_ms: optional double                  # ms, ESTABLISHED 소켓 RTT 중 가장 큰 값

connection_missing:                        # 연결 데이터의 missing, 열은 missing 표와 같음
  observed_at: timestamp
  node: string
  source: enum(procfs | cgroup | pod_netns | kubernetes_api)
  target: string                           # 노드 이름이나 <namespace>/<pod>
  field: string                            # connections
  reason: enum(first_sample | counter_reset | cgroup_not_found | read_error)
```

- **기준 시각**: 조회 기간과 보존 기간을 판단하는 시각입니다. `heartbeats`를 뺀 모든 표는 `observed_at`, `heartbeats`는 `received_at`입니다. Heartbeat가 끊겼는지는 "Collector가 마지막으로 받은 때부터 얼마나 지났는가"로 판단하므로, 노드 시계가 아니라 Collector 시계 하나를 기준으로 합니다.
- **색인(index)**: 모든 조회와 삭제가 기간 조건을 쓰므로 각 표의 기준 시각에 색인을 둡니다.
- **표를 평평하게 둔 이유**: 딸린 표가 `reports`의 행을 가리키게 하면 `node`, `observed_at`을 반복해 저장하지 않아도 됩니다. 하지만 모든 조회에 표 결합(JOIN)이 들어가고, 보존 기간 삭제도 표 사이의 관계에 기대게 됩니다. 평평한 표는 값 몇 개가 반복되는 대신 조회와 삭제가 모든 표에서 같은 모양의 SQL 한 문장입니다.

### 중복 제거

- **수집 데이터**: `reports`에는 (`agent_id`, `seq`, `observed_at`)가 같은 행을 하나만 둡니다. 이 세 열에 고유 조건(`UNIQUE`)을 두고 `ON CONFLICT DO NOTHING`으로 넣어, 같은 행이 이미 있으면 그 데이터에 딸린 행(인터페이스, Pod 등)도 넣지 않고 건너뜁니다.
  - `seq`만 쓰지 않는 이유: Agent 컨테이너가 다시 시작하면 같은 `agent_id`에서 `seq`가 0부터 다시 시작합니다. 관측 시각까지 같아야 같은 수집 데이터입니다.
- **Heartbeat**: (`agent_id`, `started_at`, `seq`)가 같은 행을 하나만 둡니다. Agent는 Heartbeat를 다시 보내지 않지만, 수집 데이터와 같은 규칙으로 저장합니다.
- **연결 데이터**: 순번이 없고 Agent가 다시 보내지 않으므로 중복 제거를 하지 않습니다. 받은 데이터를 그대로 세 표에 넣습니다.
- **응답**: 건너뛴 수집 데이터도 성공으로 칩니다. 그래서 Agent는 응답을 받지 못해 다시 보낸 묶음도 정상적으로 큐에서 지웁니다.

### 늦게 온 데이터

늦게 도착한 수집 데이터도 관측 시각 기준으로 저장되므로, 조회하면 시간 순서상 제자리에 나타납니다. Collector는 도착 순서를 맞추거나 늦은 데이터를 기다리지 않습니다. 그래서 최근 구간을 조회하면 아직 도착하지 않은 데이터가 빠져 있을 수 있습니다. 이 구간을 어떻게 다룰지는 Detection Engine과 Dashboard에서 정하며, 도착이 얼마나 늦었는지는 `reports`의 `received_at`으로 알 수 있습니다.

### 보존 기간

- 설정한 보존 기간(`RETENTION`, 기본 24시간)보다 오래된 행을 1분마다 지웁니다. 시작할 때도 한 번 지웁니다.
- 각 표에서 기준 시각이 `현재 시각 − 보존 기간`보다 이전인 행을 지웁니다. 지울 표는 `internal/store/store.go`의 `retentionTables`에 표 이름을 직접 적어 두었고, 연결 데이터 표 3개도 들어 있습니다. 이 목록에서 빠진 표는 보존 기간이 지나도 지워지지 않습니다.
- SQLite는 지운 행의 공간을 파일 안에서 다시 쓰므로, 보존 기간이 일정하면 파일 크기도 어느 수준에서 멈출 것으로 예상합니다. 파일 크기를 줄이는 작업(`VACUUM`)은 하지 않습니다.

### 데이터 양 (예상)

노드 4개, Pod 30개 정도면 5초마다 수집 데이터 4건과 행 약 120개가 생깁니다. Pod, 컨테이너, 헬스체크가 각각 Pod 수만큼이고, 노드 사이 측정이 4×3 = 12개입니다. 하루에 약 200만 행입니다. 학교 클라우드 클러스터(노드 3대)에서 약 하루치를 저장한 DB 파일은 약 400MB였고, 15분 범위 화면의 응답은 1초보다 짧았습니다. 저장 시간은 따로 재지 않았습니다.

연결 데이터는 5초마다 노드마다 1건(`connection_reports` 1행)이고, 연결 행은 Pod가 연 상대 주소마다 1행입니다. Online Boutique는 서비스 사이 호출 관계가 16개이므로, 시스템 Pod의 연결을 더해도 5초마다 연결 행 수십 개 정도가 더해질 것으로 예상합니다. 같은 클러스터에서 연결 데이터를 더하고 보존 기간 삭제가 도는 동안 파일은 초당 약 1KB 늘었습니다. 이 값으로 추정하면 연결 표는 하루 약 90MB입니다.

## 6. 조회

### 방식

- Detection Engine이나 Dashboard가 기간을 정해 요청을 보내면 Collector가 그 기간의 기본 표 8개를 한 번에 돌려주는 gRPC 호출(unary RPC)입니다. Collector가 먼저 데이터를 보내는(push) 방식이나 스트리밍은 쓰지 않습니다. Detection Engine은 판정 주기마다, Dashboard는 화면을 요청받을 때마다 필요한 기간을 다시 읽습니다.
- 계약은 `proto/detection/collector.proto`(패키지 `detection`, 서비스 `detection.Collector`)에 두고, `protoc`로 Go 코드를 만듭니다. Agent 계약과 같은 규칙으로, 폴더 이름은 호출하는 쪽이고 파일·서비스 이름은 Collector입니다. enum은 Agent 계약의 것(`agent.ProbeResult` 등)을 가져와 그대로 씁니다.
- 기본 조회 호출은 `Query` 하나이며, 읽기 전용 트랜잭션 하나에서 8개 표를 함께 읽어 시점이 어긋나지 않게 돌려줍니다. 저장된 값을 계산하거나 합치지 않고 그대로 돌려줍니다.
- **연결 조회**: 연결 데이터 표 3개는 `Query`가 돌려주지 않고, `proto/detection/topology.proto`의 서비스 `detection.Topology`에 둔 `QueryConnections`로 따로 돌려줍니다. 요청은 같은 `QueryRequest`이고, 읽기 전용 트랜잭션 하나에서 세 표를 함께 읽습니다. 그래서 Detection Engine과 Dashboard 기존 화면이 받는 `Query` 응답에는 연결 행이 섞이지 않고 크기도 그대로입니다. 이 호출은 Dashboard의 서비스 토폴로지 화면만 부릅니다.
- 조회 서비스와 서비스 토폴로지의 두 서비스(`agent.Topology`, `detection.Topology`)는 Agent 계약과 같은 gRPC 서버·포트에 함께 등록합니다.

### 조회 조건

- **기간** (`from`, `to`): `from`은 필수이고 `to`는 선택입니다. 각 표의 기준 시각(`heartbeats`는 `received_at`, 나머지는 `observed_at`)이 `from` 이상인 행을 돌려줍니다. `to`를 지정하면 `to` 미만까지만 돌려주고, 비우면 끝 제한 없이 `from` 이후의 모든 행을 돌려줍니다. 기간을 이어 붙여 조회할 때는 `to`를 지정하면 경계의 행이 두 번 나오거나 빠지지 않습니다.
- **순서**: 표마다 기준 시각 오름차순이고, 시각이 같으면 저장된 순서(`rowid`)입니다.
- **최근 값**: 마지막 Heartbeat처럼 최근 값만 필요할 때도 최근 기간을 조회해 마지막 행을 씁니다. "최신 값" 전용 호출은 두지 않습니다.
- **연결 조회**: `QueryConnections`도 같은 기간 조건, 순서, 오류 규칙을 씁니다. 세 표 모두 기준 시각은 `observed_at`입니다.

### 오류

- **`INVALID_ARGUMENT`**: `from`이 없거나 올바른 시각이 아닌 경우, `to`가 주어졌는데 올바른 시각이 아니거나 `from`이 `to`보다 앞서지 않는 경우
- **`UNAVAILABLE`**: 저장소 오류. 다음 판정 주기나 다음 화면 갱신 때 다시 조회하면 됩니다.
- **응답 크기**: gRPC 클라이언트는 기본적으로 4MiB보다 큰 응답을 받지 않습니다(`RESOURCE_EXHAUSTED`). 8개 표가 모두 담기므로 긴 기간을 한 번에 조회하면 이 한도를 넘을 수 있습니다. Detection Engine은 판정에 필요한 짧은 기간만 조회하고, Dashboard는 표시 범위를 1분씩 나눠 조회합니다.

### 데이터 구성

Detection Engine·Dashboard와 Collector가 주고받는 메시지의 구성입니다. 실제 정의는 protobuf(`.proto`)로 하고, 여기서는 Agent 문서와 같이 YAML로 나타냅니다.

```yaml
# gRPC 서비스: detection.Collector (Detection Engine·Dashboard → Collector)
rpc:
  Query: { request: QueryRequest, response: QueryResponse }

QueryRequest:
  from: timestamp                          # 이 시각 이상, 필수
  to: optional timestamp                   # 이 시각 미만, 선택 (비우면 끝 제한 없음)

QueryResponse:                             # 각 목록은 기준 시각 오름차순
  reports: [ReportRow]                     # reports 표 (수집 데이터·노드 메트릭)
  interfaces: [InterfaceRow]               # interfaces 표
  pods: [PodRow]                           # pods 표
  containers: [ContainerRow]               # containers 표
  probes: [ProbeRow]                       # probes 표
  node_probes: [NodeProbeRow]              # node_probes 표
  missing: [MissingRow]                    # missing 표
  heartbeats: [HeartbeatRow]               # heartbeats 표
```

- **행 메시지**: `ReportRow`, `InterfaceRow`, `PodRow`, `ContainerRow`, `ProbeRow`, `NodeProbeRow`, `MissingRow`, `HeartbeatRow`의 필드는 5절 "표 구성"의 열과 이름·타입이 같습니다. NULL인 열은 `optional` 필드를 비워서 돌려줍니다.
- **enum**: `result`, `protocol`, `source`, `reason` 같은 열은 Agent 계약의 enum 타입으로 돌려줍니다.

연결 조회는 다음과 같습니다.

```yaml
# gRPC 서비스: detection.Topology (proto/detection/topology.proto, Dashboard → Collector)
rpc:
  QueryConnections: { request: QueryRequest, response: QueryConnectionsResponse }

QueryConnectionsResponse:                  # 각 목록은 observed_at 오름차순
  reports: [ConnectionReportRow]           # connection_reports 표
  connections: [ConnectionRow]             # connections 표
  missing: [MissingRow]                    # connection_missing 표, 기본 조회와 같은 MissingRow
```

- **행 메시지**: `ConnectionReportRow`, `ConnectionRow`의 필드는 5절 "연결 데이터 표"의 열과 이름·타입이 같습니다. `rtt_ms`가 NULL이면 비워서 돌려줍니다.

## 7. 설정과 배포 구성

### 설정

환경 변수로 받고, 시작할 때 검증해 잘못된 값이 있으면 종료합니다.

- `GRPC_PORT`: gRPC 포트 (기본 9000, 1~65535)
- `DB_PATH`: SQLite 파일 경로 (기본 `/data/collector.db`)
- `RETENTION`: 보존 기간 (기본 24h, 1m 이상 720h 이하)
- **빈 값 처리**: `DB_PATH`는 환경 변수가 없을 때만 기본값을 쓰고, 빈 문자열이나 공백으로 명시하면 오류로 종료합니다. `GRPC_PORT`와 `RETENTION`은 설정하지 않거나 빈 문자열이면 기본값을 씁니다.

### 서버

- **포트**: gRPC 9000 하나로 Agent의 수집 데이터, Detection Engine·Dashboard의 조회, 상태 확인을 모두 받습니다.
- **연결 유지 정책**: keepalive 확인 신호를 5초 간격까지 허용하고, 진행 중인 호출이 없을 때도 허용합니다(3절).
- **상태 확인**: gRPC 표준 health 서비스(`grpc.health.v1.Health`)를 등록합니다. DB를 연 뒤 `SERVING`이 되고, 종료 신호를 받으면 먼저 `NOT_SERVING`으로 바꿉니다.
- **종료**: 종료 신호를 받으면 새 호출을 받지 않고, 진행 중인 호출(저장 트랜잭션 포함)이 끝나기를 최대 5초 기다립니다. 한도를 넘기면 강제 종료한 뒤 보존 루프를 정리하고 DB를 닫습니다.

### 배포 구성

> 상태: **구현**. 배포 파일은 `Dockerfile`과 `deploy/k8s/collector.yaml`입니다.

- **이미지**: 정적 바이너리 + distroless (셸 없는 최소 이미지). distroless의 `nonroot` 사용자(UID·GID 65532)로 실행합니다.
- **배포 단위**: Deployment, 복제본 1개
- **업데이트 방식**: 기존 Pod를 먼저 종료한 뒤 새 Pod를 만듭니다(`Recreate`). 두 Collector가 같은 DB 파일을 동시에 열지 않게 하기 위해서입니다. 교체하는 동안 Agent는 수집 데이터를 큐에 보관했다가 다시 보냅니다.
- **저장 공간**: PersistentVolumeClaim `collector-data`(ReadWriteOnce, 2Gi)를 `/data`에 마운트하고 DB 파일을 `/data/collector.db`에 둡니다. Pod를 다시 만들어도 기록이 남습니다. PVC에 저장소 클래스를 적지 않아 클러스터의 기본 저장소 클래스를 씁니다. 기본 저장소 클래스가 없는 클러스터는 아래 "저장소 클래스가 없을 때"를 따릅니다.
- **배치 노드**: 노드 장애 실험 대상 노드(라벨 `failure-detector/node-fault-target`)에는 두지 않고, 그 밖에는 제한하지 않습니다(아래 "노드 장애 실험 대상 노드").
- **Service**: ClusterIP Service를 두고, Agent의 `COLLECTOR_ADDR`에 이 Service의 주소와 포트를 넣습니다.
- **상태 확인**: Kubernetes의 gRPC probe로 readiness·liveness를 확인합니다.
- **권한**: Kubernetes API를 쓰지 않으므로 ServiceAccount 토큰을 마운트하지 않습니다. root가 아닌 사용자(65532)로 실행하고 capability를 모두 제거하며, 쓰기는 `/data`에만 합니다.
- **설정**: ConfigMap으로 위 환경 변수를 넣습니다.

### 저장소 클래스가 없을 때

볼륨을 자동으로 만들어 주는 저장소 클래스가 없으면 PVC가 Pending으로 남아 Collector가 뜨지 못합니다. 이때는 Deployment와 PVC는 그대로 두고, 노드 디스크의 디렉터리를 가리키는 PersistentVolume 하나를 직접 만들어 PVC와 묶습니다.

- **볼륨 종류**: `local` PersistentVolume입니다. 정해 둔 노드의 디렉터리를 쓰고, 이 볼륨을 쓰는 Pod는 스케줄러가 그 노드에 놓습니다. 그래서 Deployment에 노드를 따로 적지 않습니다.
- **노드 지정**: PV는 노드 이름 대신 라벨 `failure-detector/collector-data=true`로 노드를 고릅니다. 배포 전에 Collector를 둘 worker 하나에 이 라벨을 붙입니다. 매니페스트에 노드 이름이 없으므로 클러스터를 다시 만들어도 파일을 고치지 않습니다.
- **디렉터리와 소유자**: kubelet은 `local` 볼륨의 디렉터리를 만들지 않습니다. 배포 전에 그 노드에서 `/var/lib/failure-detector`를 Collector 사용자(UID·GID 65532) 소유, 권한 700으로 만들어 둡니다. root 소유이면 Collector가 DB 파일을 만들지 못해 시작하자마자 종료합니다.
- **묶음 고정**: PV의 `claimRef`에 `monitoring/collector-data`를 적어 다른 PVC가 이 볼륨을 가져가지 않게 합니다. PVC를 지워도 디렉터리의 DB 파일은 남습니다(`Retain`).
- **hostPath를 쓰지 않는 이유**: hostPath 볼륨으로도 같은 디렉터리를 쓸 수 있지만, Deployment의 볼륨과 노드 지정을 클러스터마다 다르게 적어야 합니다. `local` PV를 쓰면 Deployment와 PVC는 어느 클러스터에서나 같고 PV 파일 하나만 더합니다.

`deploy/cloudstack/collector-pv.yaml`의 내용입니다.

```yaml
# 저장소 클래스가 없는 클러스터에서 Collector PVC(monitoring/collector-data)와 묶을 local 볼륨.
# 적용 전에 Collector를 둘 worker에 라벨 failure-detector/collector-data=true를 붙이고,
# 그 노드에 /var/lib/failure-detector를 65532 소유, 권한 700으로 만들어 둔다.
#   - PersistentVolume: 정해 둔 노드의 디렉터리를 PVC에 제공하는 볼륨
apiVersion: v1
kind: PersistentVolume
metadata:
  name: collector-data
spec:
  capacity:                           # PVC가 요청한 크기(2Gi) 이상이어야 묶인다
    storage: 2Gi
  accessModes:                        # 한 번에 한 노드에서만 읽고 쓴다
    - ReadWriteOnce
  persistentVolumeReclaimPolicy: Retain   # PVC를 지워도 DB 파일을 남긴다
  claimRef:                           # 이 PVC만 이 볼륨을 쓴다
    namespace: monitoring
    name: collector-data
  local:                              # 노드 디스크의 디렉터리를 쓴다
    path: /var/lib/failure-detector   # 배포 전에 65532 소유로 만들어 둔다
  nodeAffinity:                       # 라벨을 붙인 노드에서만 쓴다
    required:
      nodeSelectorTerms:
        - matchExpressions:
            - key: failure-detector/collector-data
              operator: In
              values:
                - "true"
```

### 노드 장애 실험 대상 노드

노드를 멈추는 실험에서 Collector가 그 노드에 있으면 수집도 함께 멈춰, 노드 장애와 관측 실패가 섞입니다. 볼륨이 그 노드에 묶여 있으면 Collector가 다른 노드에서 다시 뜨지도 못합니다. 그래서 실험에 쓸 노드를 미리 빼 둡니다.

- **방법**: 실험 대상으로 쓸 worker에 배포 전 라벨 `failure-detector/node-fault-target=true`를 붙입니다. Collector Deployment에는 이 라벨이 없는 노드에만 놓이도록 `nodeAffinity`(`requiredDuringSchedulingIgnoredDuringExecution`, `DoesNotExist`)를 둡니다. Detection Engine과 Dashboard도 같은 조건을 씁니다.
- **라벨이 없을 때**: 어느 노드에도 라벨이 없으면 아무 제한이 없습니다. 같은 매니페스트를 모든 클러스터에 씁니다.
- **라벨을 먼저 붙이는 이유**: `nodeAffinity`는 Pod를 놓을 때만 확인합니다. 배포 뒤에 라벨을 붙이면 이미 그 노드에 있는 Pod는 옮겨지지 않습니다.
- **Agent와 대상 앱**: Agent(DaemonSet)와 Online Boutique는 이 조건을 쓰지 않습니다. 그 노드의 Agent가 멈추고 그 노드의 서비스가 영향을 받는 것이 실험에서 보려는 현상이기 때문입니다.

## 8. 테스트

아래는 단위 테스트입니다(`internal/config`, `internal/store`, `internal/collector`, `cmd/collector`). `go test -count=1 ./...`로 실행합니다. 클러스터에서의 확인은 [kind 테스트](../tests/kind-test.md)와 [학교 클라우드 테스트](../tests/cloudstack-test.md)에서 했습니다. 단위 테스트는 저장소를 가짜로 바꾸지 않고, 테스트마다 임시 디렉터리의 실제 SQLite 파일과 메모리 안의 gRPC 연결(`bufconn`)·로컬 TCP 리스너를 씁니다.

- **수신 검사**: 4절의 거부 항목마다 `INVALID_ARGUMENT`가 나오고 아무 행도 저장되지 않음. 거부하지 않는 경우(빈 `optional` 값, 비어 있는 `grpc`, 빈 묶음)는 성공
- **값 없음과 0**: 비어 있는 `optional` 값은 NULL로, 0은 0으로 저장되고 조회 응답에서도 구분됨
- **정규화**: 중첩 목록이 표마다 펼쳐지고 각 행에 노드·관측 시각(컨테이너는 Pod·서비스도)이 붙음. 시각이 나노초까지 그대로 돌아오고 수신 시각이 붙음
- **중복 제거**: 같은 묶음을 두 번 보내면 한 번만 저장되고 두 번 다 성공. 이미 저장된 수집 데이터와 새 데이터가 섞인 묶음은 새 데이터만 저장. `seq`가 같아도 관측 시각이 다르면 따로 저장(Agent 재시작)
- **트랜잭션**: 저장 중 오류가 나면 그 묶음의 어떤 행도 남지 않고 `UNAVAILABLE`
- **여러 Agent**: 여러 Agent가 동시에 보내도 모두 저장되고 노드별로 구분됨
- **조회 조건**: 기간 경계(`from` 포함, `to` 제외), `to`를 비웠을 때 `from` 이후 전체 반환, 8개 표가 한 번에 시각 오름차순으로 돌아옴, 잘못된 기간의 오류
- **보존 기간**: 기준 시각이 보존 기간보다 오래된 행만 모든 표에서 지워짐(연결 데이터 표 3개 포함). Heartbeat는 수신 시각 기준
- **연결 데이터**: 연결 행의 빈 이름 필드와 음수·NaN·무한대 `rtt_ms`, 잘못된 `missing`이면 `INVALID_ARGUMENT`이고 아무 행도 저장되지 않음. 상대 이름이 빈 연결과 연결도 `missing`도 없는 데이터는 저장됨. 세 표의 저장과 조회, 비어 있는 `rtt_ms`와 0의 구분, 기간 경계와 순서, 저장 중 오류 때 되돌림과 `UNAVAILABLE`, 기존 `Query` 응답에 연결 행이 섞이지 않음
- **설정 검증**: 범위를 벗어난 포트, 빈 경로, 범위를 벗어난 보존 기간 거부
- **시작과 종료**: 표·색인 생성, DB를 다시 열어도 데이터 유지, 다섯 gRPC 서비스 등록과 health 상태 변화(`SERVING` → `NOT_SERVING`), 시작 시와 주기마다의 보존 기간 삭제, 실제 서버로 `Report`·`Heartbeat`·`Query`·`ReportConnections`·`QueryConnections` 왕복

## 9. 알려진 한계

- **단일 장애 지점**: Collector가 하나뿐이라 Collector가 멈추면 모든 노드의 데이터가 함께 멈춥니다. Agent가 보관할 수 있는 동안(기본 약 10분)의 수집 데이터는 나중에 다시 오지만, Heartbeat는 다시 오지 않아 그 구간이 모든 노드에서 함께 빕니다. Detection Engine은 모든 노드의 Heartbeat가 한꺼번에 끊기면 노드 장애가 아니라 Collector 쪽 문제로 봐야 합니다.
- **Collector가 놓인 노드의 장애**: 그 노드가 멈추면 Collector도 멈춥니다. 볼륨이 그 노드의 디스크에 있으면(`local` 볼륨, kind의 기본 저장소) 노드가 돌아올 때까지 Collector가 다른 노드에서 다시 뜨지 못하고, 네트워크 볼륨이어도 Kubernetes가 다른 노드에 다시 만들기까지 몇 분이 걸립니다. 그래서 노드 장애 실험 대상 노드에는 Collector를 두지 않고(7절), 실험 기록에 Collector의 위치를 남깁니다.
- **저장과 조회가 차례로 실행됨**: DB 연결이 하나라서 긴 조회가 실행되는 동안 저장이 기다립니다. Agent의 제한 시간(기본 3초)을 넘기면 Agent가 다시 보내므로 데이터를 잃지는 않지만 도착이 늦어집니다.
- **응답 크기 한도**: `Query`는 8개 표를 한 번에 돌려주므로 긴 기간을 조회하면 4MiB를 넘어 실패할 수 있습니다. `QueryConnections`는 연결 표만 담아 Dashboard가 표시 범위(최대 15분)를 한 번에 조회합니다. 학교 클라우드 클러스터(노드 3대)에서 15분 조회 결과는 JSON으로 약 1.8MB였습니다. 노드와 연결이 더 많은 클러스터에서는 재지 않았습니다.
- **연결 데이터 중복과 유실**: 연결 데이터는 순번이 없어 중복을 가려내지 않습니다. Agent가 다시 보내지 않으므로 Collector가 멈췄던 구간의 연결 기록은 비어 있습니다.
- **노드 시계**: 관측 시각은 각 노드의 시계라서 노드 사이 시계가 어긋나면 노드별 시계열도 어긋납니다. Collector는 보정하지 않고 수신 시각만 함께 남깁니다. 수신 시각과 관측 시각의 차이에는 시계 차이와 전송 지연이 섞여 있어 둘을 나눌 수 없습니다.
- **묶음 단위 거부**: 묶음 안에 잘못된 수집 데이터가 하나라도 있으면 같은 묶음의 정상 데이터도 함께 버려집니다.
- **보낸 쪽 확인 없음**: Collector는 TLS나 인증 없이 클러스터 안의 호출을 받고, 수집 데이터의 `agent_id`와 `node`를 그대로 믿습니다.
- **표 구성 변경**: 기존 표의 열 구성을 바꾸면 기존 DB 파일을 지워야 합니다. 기존 데이터를 새 구성으로 옮기는 기능은 없습니다. 표를 새로 더하는 것은 시작할 때 만들어지므로 파일을 지우지 않아도 됩니다.
