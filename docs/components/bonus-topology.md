# 보너스 구현: 서비스 연결 지도

> 상태: **계획**. 아직 구현하지 않았습니다.

지금 시스템은 서비스마다 상태를 판정하지만 서비스 사이의 호출 관계는 보지 않습니다. 헬스체크는 각 노드의 Agent가 자기 노드 Pod로 보내므로, "서비스 A → 서비스 B" 호출 하나만 막힌 경우는 보이지 않습니다([Monitoring Agent](monitoring-agent.md) 9절). 이 문서는 보너스 구현으로, 각 Pod가 실제로 맺은 TCP 연결을 Agent가 읽어 서비스를 노드로 하고 호출 관계를 방향이 있는 선으로 그리는 **서비스 연결 지도(토폴로지)** 화면을 더하는 계획입니다. 기존 한 화면 대시보드와 장애 판정은 바꾸지 않습니다.

## 목차

1. [목표와 범위](#1-목표와-범위)
2. [관계를 얻는 방법](#2-관계를-얻는-방법)
3. [연결 수집](#3-연결-수집)
4. [저장과 조회](#4-저장과-조회)
5. [연결 지도 화면](#5-연결-지도-화면)
6. [설정과 배포 변경](#6-설정과-배포-변경)
7. [구현 순서와 테스트](#7-구현-순서와-테스트)
8. [클러스터 확인 계획](#8-클러스터-확인-계획)
9. [알려진 한계](#9-알려진-한계)

## 1. 목표와 범위

- **서비스와 호출 방향**: 서비스를 노드로, 관측된 호출 관계를 호출하는 쪽에서 받는 쪽으로 향하는 선으로 그립니다.
- **연결 상태**: 선마다 RTT와 연결 실패(응답 없는 연결 시도, 응답 없는 재전송)를 색, 굵기, 라벨로 구분합니다.
- **자동 발견**: 서비스 목록이나 호출 관계를 설정에 적지 않습니다. 실행 중인 Pod와 실제 연결에서 찾고, 연결이 생기거나 사라지면 화면도 따라 바뀝니다.
- **관계의 출처 구분**: Kubernetes 메타데이터(Pod·Service 목록), 실제 연결 관측(소켓), Active Probe(Agent 헬스체크)에서 온 정보를 화면에서 구분합니다.

범위 밖은 다음과 같습니다.

- **장애 판정**: 선의 실패는 지도에만 표시하고 Detection Engine 장애로 열지 않습니다. 기존 판정 규칙과 장애 기록, 그 위에서 잰 탐지 지연을 그대로 두기 위해서입니다.
- **기존 계약과 Detection Engine**: 기존 `.proto` 파일(`proto/agent/collector.proto`, `proto/detection/collector.proto`, `proto/detection/detector.proto`)과 그 생성 코드, Detection Engine은 바꾸지 않습니다. 연결 지도의 데이터는 새 proto 파일에 둔 별도 서비스로 주고받으므로(3·4절), Detection Engine과 기존 화면이 받는 `Query` 응답도 지금과 같습니다.
- **UDP**: DNS 같은 UDP 통신은 보지 않습니다.
- **요청 단위 지표**: HTTP 상태 코드, 요청 수, 요청별 응답 시간은 보지 않습니다. 앱이나 배포를 바꾸지 않고는 얻을 수 없기 때문입니다.

## 2. 관계를 얻는 방법

Linux 커널은 소켓마다 상태와 TCP 정보(`tcp_info`)를 갖고 있고, sock_diag(netlink)로 한 네트워크 namespace 안의 소켓 목록을 한 번에 받을 수 있습니다. `ss -ti` 명령이 쓰는 방법입니다. 한 번의 조회로 다음 값을 얻습니다.

- **연결 상대**: 로컬 주소·포트와 상대 주소·포트
- **상태**: `ESTABLISHED`(연결됨), `SYN_SENT`(연결 시도 중. 상대가 응답하지 않으면 계속 이 상태로 남습니다), `LISTEN`(받는 포트)
- **RTT**: `tcpi_rtt`. 커널이 그 연결의 실제 트래픽으로 잰 평활 RTT입니다.
- **재전송**: `tcpi_retransmits`. 응답(ACK) 없이 재전송 타이머가 연달아 만료된 횟수이고, 응답을 받으면 0으로 돌아갑니다.

Agent는 이미 Pod 프로세스 하나의 PID로 `/proc/<PID>/net/dev`를 읽어 Pod 네트워크를 수집합니다([Monitoring Agent](monitoring-agent.md) 4.4절). 같은 PID의 네트워크 namespace(`/proc/<PID>/ns/net`)에 들어가 소켓 목록을 받습니다. 앱에 아무것도 설치하지 않고, 앱이 실제로 맺은 연결만 봅니다.

### 필요한 권한

- **`CAP_SYS_ADMIN`**: 다른 네트워크 namespace로 들어가는 `setns` 호출에 필요합니다.
- **`CAP_SYS_PTRACE`**: 다른 사용자로 실행되는 Pod 프로세스의 `/proc/<PID>/ns/net`을 여는 데 필요합니다.

지금 Agent는 root로 실행하되 capability를 모두 뺐습니다. 이 둘만 더하고 privileged는 쓰지 않습니다.

### 라이브러리

`github.com/vishvananda/netlink` v1.3.1과 `github.com/vishvananda/netns`를 씁니다. netlink 메시지를 직접 만들고 해석하는 코드보다 짧고 읽기 쉽습니다. Pod 하나는 다음 순서로 읽습니다.

1. **namespace 열기**: `netns.GetFromPath`로 Pod 프로세스의 `/proc/<PID>/ns/net`을 엽니다.
2. **소켓 만들기**: `NewHandleAt(ns, unix.NETLINK_INET_DIAG)`로 그 namespace 안에 sock_diag용 netlink 소켓을 만듭니다. 소켓을 만드는 동안만 그 namespace에 들어갔다 나오며, 그동안 다른 고루틴이 같은 OS 스레드를 쓰지 않게 하는 처리는 라이브러리가 합니다.
3. **제한 시간 걸기**: `SetSocketTimeout`으로 보내기·받기 제한 시간(1초)을 겁니다. 이렇게 만든 소켓에는 라이브러리가 제한 시간을 걸지 않아, 응답이 오지 않으면 수집 주기가 멈출 수 있기 때문입니다.
4. **읽기**: `SocketDiagTCPInfo`를 IPv4(`AF_INET`)와 IPv6(`AF_INET6`)로 한 번씩 불러 소켓 목록과 `tcp_info`를 받습니다.
5. **닫기**: netlink handle과 namespace handle을 모두 `Close`합니다. 주기마다 Pod마다 새로 열므로, 닫지 않으면 파일 디스크립터가 계속 늘어납니다.

결과를 쓸 때는 다음을 지킵니다.

- **family 지정**: `NewHandleAt`에 `unix.NETLINK_INET_DIAG`를 꼭 넘깁니다. 넘기지 않으면 라이브러리는 기본 family(ROUTE, XFRM, NETFILTER) 소켓만 Pod namespace에 만들고, sock_diag를 요청할 때 Agent 자신의 namespace에 새 소켓을 엽니다. 그러면 오류 없이 Agent의 소켓 목록이 돌아옵니다. 단위 테스트로는 잡을 수 없어 클러스터에서 확인합니다(7절 4단계).
- **부분 결과**: `SocketDiagTCPInfo`는 목록을 받는 도중 커널 쪽 목록이 바뀌면 결과와 함께 `ErrDumpInterrupted`를 돌려줍니다. 결과가 빠지거나 어긋났을 수 있으므로 쓰지 않고, 그 Pod를 읽기 실패로 다룹니다(3절 "관측 실패").
- **`tcp_info` 없음**: 응답에 `tcp_info`가 없으면 `TCPInfo`가 비어(nil) 있습니다. 그런 소켓은 상태로만 세고, RTT 최댓값과 재전송 수에서는 뺍니다.

### 검토한 다른 방법

- **`/proc/<PID>/net/tcp` 읽기**: 권한을 더하지 않고 연결 상대와 상태를 얻지만 RTT가 없습니다. 연결별 응답 시간을 보여 줄 수 없어 쓰지 않습니다.
- **선마다 Active Probe**: Agent는 노드 쪽에서 재므로 A → B가 아니라 Agent → B를 잽니다. 노드 지연처럼 경로에 따라 다른 문제를 구분하지 못합니다.
- **사이드카 프록시(서비스 메시)**: 요청 단위 값까지 얻지만 앱의 배포를 바꿔야 합니다.
- **eBPF**: 커널 프로그램을 따로 작성하고 올려야 해 코드와 권한이 커집니다.

## 3. 연결 수집

Agent는 수집 주기(5초)마다 자기 노드의 Pod마다 소켓 목록을 읽어 연결 보고 1건을 만들고, 기본 보고(`agent.Report`)와 따로 보냅니다. 소켓은 Pod 네트워크를 읽을 때 찾은 Pod 프로세스 PID로 읽습니다.

### 나가는 연결만 세기

- **나가는 연결**: Pod의 `LISTEN` 포트가 아닌 로컬 포트를 쓰는 소켓은 그 Pod가 연 연결입니다. 들어오는 연결은 상대 Pod의 Agent가 나가는 연결로 보고하므로 받는 쪽에서는 세지 않습니다. 같은 연결을 두 번 세지 않기 위해서입니다.
- **세는 상태**: `ESTABLISHED`와 `SYN_SENT`만 셉니다. 닫히는 중인 소켓(`TIME_WAIT` 등)과 루프백 상대는 뺍니다.
- **주소 정규화**: `::ffff:10.0.0.1` 같은 IPv4-mapped IPv6 주소는 IPv4로 바꿉니다. Go 같은 런타임은 IPv6 소켓으로 IPv4 연결을 맺기도 하기 때문입니다.
- **hostNetwork Pod**: 노드와 namespace를 같이 쓰므로 제외합니다. Pod 네트워크 수집과 같은 기준입니다.
- **Agent 자신**: Agent Pod(`POD_NAME`)의 소켓은 읽지 않습니다. Agent Pod에는 헬스체크, 노드 사이 측정, Collector 전송 연결이 있어서, 읽으면 Agent에서 모든 서비스로 가는 선이 생기기 때문입니다. Agent가 다른 Pod로 보낸 헬스체크는 받는 Pod에서 `LISTEN` 포트로 들어온 연결이라 세지 않습니다.

### 상대 이름 붙이기

Agent는 주기마다 Kubernetes API에서 Service 목록과 모든 노드의 Pod 목록을 읽어 상대 주소에 이름을 붙입니다. Pod 안의 소켓에는 Service ClusterIP가 상대로 남으므로(주소 변환은 노드에서 일어납니다) 대부분 Service로 찾습니다.

- **목록 조회**: `internal/kube`에 모든 namespace의 Pod 목록과 Service 목록을 묻는 함수 두 개를 더합니다. 지금 한 주기의 Kubernetes API 호출 두 개(자기 노드 Pod, Agent Pod)는 제한 시간 2초(`kubeTimeout`) 하나를 나눠 씁니다. 새 호출 두 개는 기존 호출 뒤에 같은 제한 시간 안에서 부릅니다. 기존 호출이 먼저 시간을 쓰므로 기본 보고는 영향을 받지 않고, 한 주기의 최대 시간도 늘지 않습니다. 남은 시간 안에 끝나지 못하면 조회 실패로 다룹니다. 상수의 주석(지금은 "Pod 목록 두 개")도 함께 고칩니다.
- **Service ClusterIP:포트**: 그 Service의 selector에 있는 서비스 라벨(`SERVICE_LABEL`, 기본 `app`) 값을 씁니다. 없으면 Service 이름을 씁니다(이름이 어긋나는 경우는 9절). Pod 쪽 서비스 이름([Monitoring Agent](monitoring-agent.md) 4.2절)과 같은 이름이 되게 하기 위해서입니다. ClusterIP가 없는 headless Service는 뺍니다.
- **Pod IP**: 그 Pod의 서비스 이름을 씁니다. hostNetwork Pod는 Pod IP가 노드 IP라 여러 Pod가 같은 주소를 쓰므로 뺍니다. 끝난 Pod(`Succeeded`·`Failed`)는 IP가 새 Pod에 다시 쓰일 수 있어 빼고, IP가 아직 없는 Pod도 뺍니다. 뒤의 두 기준은 노드 사이 측정에서 상대 Agent를 고르는 기준과 같습니다.
- **둘 다 아님**: 이름 없이 주소만 남깁니다. 화면에서는 "외부" 노드로 그립니다.

### 관측 실패

연결을 보지 못했으면 연결 0개로 보내지 않고 기존 `missing` 형식(field `connections`)으로 남깁니다. "연결 없음"과 "보지 못함"을 화면에서 구분하기 위해서입니다(5절 "관측 상태"). source와 reason은 기존 값을 쓰므로 enum을 더하지 않습니다.

- **목록 조회 실패**: 자기 노드 Pod 목록, 전체 Pod 목록, Service 목록 중 하나라도 가져오지 못하면, 이번 주기에는 연결 행을 보내지 않고 `missing`(source `KUBERNETES_API`, target 노드 이름) 한 줄만 보냅니다. 이름을 붙이지 못한 상대가 모두 "외부"로 그려지는 것을 막기 위해서입니다. 자기 노드 Pod 목록 실패는 지금처럼 기본 보고의 `missing`에도 남습니다.
- **Pod를 읽지 못함**: cgroup 탐색이나 Pod PID 찾기에 실패했거나, 소켓 목록을 읽지 못했거나 부분 결과만 받은 Pod는 `missing`(source `POD_NETNS`, target `<namespace>/<pod>`)에 남깁니다. reason은 Pod 네트워크 수집과 같이, cgroup을 찾지 못하면 `CGROUP_NOT_FOUND`이고 그 밖에는 `READ_ERROR`입니다.

### 데이터 구성

연결 보고는 새 파일 `proto/agent/topology.proto`(패키지 `agent`)의 서비스 `agent.Topology`로 보냅니다. 기존 `agent.Report`와 `proto/agent/collector.proto`는 바꾸지 않고, 같은 패키지의 `Ack`과 `Missing`은 그 파일을 가져와(import) 그대로 씁니다. 같은 패키지에 `Collector` 서비스가 이미 있으므로 서비스 이름은 `Topology`로 둡니다. 연결 행은 (연 Pod, 상대 주소)마다 한 줄입니다.

```yaml
# gRPC 서비스: agent.Topology (proto/agent/topology.proto)
rpc:
  ReportConnections: { request: ConnectionReport, response: Ack }  # 주기마다 1번, 실패해도 다시 보내지 않음

ConnectionReport:
  agent_id: string           # Agent Pod 이름
  node: string               # Agent가 실행 중인 노드 이름
  observed_at: timestamp     # 같은 주기 기본 보고의 observed_at과 같은 값 (UTC)
  connections: [Connection]
  missing: [Missing]         # 기존 agent.Missing, field는 connections

Connection:
  namespace: string          # 연결을 연 Pod
  pod: string
  service: string
  remote: string             # 상대 주소 ip:port (Service ClusterIP일 수 있음)
  remote_namespace: string   # 이름을 붙이지 못하면 ""
  remote_service: string     # 이름을 붙이지 못하면 ""
  established: uint32        # ESTABLISHED 소켓 수
  connecting: uint32         # SYN_SENT 소켓 수 (응답 없는 연결 시도)
  retransmitting: uint32     # tcpi_retransmits가 1 이상인 소켓 수
  rtt_ms: optional double    # ESTABLISHED 소켓 RTT 중 가장 큰 값, tcp_info가 있는 ESTABLISHED 소켓이 없으면 사유 없이 비움
```

- **순번 없음**: 다시 보내지 않으므로 기본 보고의 `seq` 같은 순번은 두지 않습니다.
- **서비스 목록 설정 없음**: 서비스는 실행 중인 Pod에서, 관계는 관측된 연결에서만 나옵니다.

### 전송

- **같은 연결**: Agent는 기존 Collector 연결(`grpc.ClientConn`)로 `agent.Topology` 클라이언트를 하나 더 만듭니다. 주기마다 기본 보고를 보낸 뒤(`Sender.Flush`) 연결 보고를 한 번 보내고, 제한 시간은 `COLLECTOR_TIMEOUT`(기본 3s)을 씁니다.
- **실패하면 버림**: 연결 보고는 큐에 넣거나 다시 보내지 않고 로그만 남깁니다. 지도는 화면 표시용이라 지난 구간을 채울 필요가 없기 때문입니다. Collector가 멈춘 구간은 지도에서 "관측 없음"으로 보입니다.
- **기본 보고가 밀렸으면 건너뜀**: 그 주기의 기본 보고가 큐에 남아 있으면(Collector가 응답하지 않아 `Flush`가 멈췄으면) 연결 보고는 보내지 않고 버립니다. Collector가 응답하지 않을 때 한 주기에 제한 시간을 두 번 기다리지 않게 하기 위해서입니다.
- **실패 수를 섞지 않음**: 연결 보고 실패는 기존 전송 실패 수(Heartbeat의 `send_failures`)에 더하지 않습니다. 이 값은 대시보드 노드 칸 툴팁의 전송 실패 수로 보이므로, 섞이면 기본 보고가 잘 가는데도 전송 실패가 늘어 보입니다.
- **새 서비스가 없는 Collector**: 이전 Collector는 `Unimplemented`로 답합니다. 이것도 다른 실패처럼 버리기만 하므로 기본 보고와 Heartbeat는 영향을 받지 않습니다.

## 4. 저장과 조회

- **표**: [Metrics Collector](metrics-collector.md)에 표 세 개를 더합니다. 모두 `observed_at`에 색인을 두고, 시작할 때 없으면 만듭니다. 표 정의가 `CREATE TABLE IF NOT EXISTS`라서 쓰던 DB 파일에도 새 표만 더해집니다.
  - `connection_reports`: 받은 연결 보고마다 한 줄(`observed_at`, `node`, `agent_id`)입니다. 연결도 `missing`도 없는 주기도 남으므로, 노드마다 연결 보고가 마지막으로 언제 왔는지 알 수 있습니다(5절 "관측 상태").
  - `connections`: 연결 행입니다. 다른 표처럼 보고의 `node`, `observed_at`을 복사해 붙입니다.
  - `connection_missing`: 연결 보고의 `missing`입니다. 열은 기존 `missing` 표와 같습니다. 기존 `missing` 표에 넣으면 기존 `Query` 응답에 섞이므로 따로 둡니다.
- **보존 기간**: 세 표를 보존 기간 삭제 목록(`internal/store/store.go`의 `retentionTables`)에 넣습니다. 이 목록은 표 이름을 직접 적은 것이라, 빠뜨린 표는 24시간이 지나도 지워지지 않고 계속 쌓입니다.
- **수신 검사**: `agent_id`·`node`가 비었거나 `observed_at`이 잘못됐으면 거부하고, `missing`은 기존 검사를 그대로 씁니다. 연결 행은 이름 필드(`namespace`, `pod`, `remote`)가 비었거나 `rtt_ms`가 NaN·무한대이면 거부합니다. `rtt_ms`가 음수이면 거부하는 것은 새 규칙입니다. 지금의 실수 검사는 NaN·무한대만 거부하므로, 연결 행의 `rtt_ms`에만 음수 검사를 더합니다. 하나라도 잘못되면 보고 전체를 저장하지 않고 `InvalidArgument`로, 저장에 실패하면 `Unavailable`로 답합니다. 기본 보고와 같은 규칙입니다.
- **조회**: 새 파일 `proto/detection/topology.proto`(패키지 `detection`)의 서비스 `detection.Topology`에 `QueryConnections`를 둡니다. 요청은 기존 `QueryRequest`(from, to)를 그대로 쓰고, 읽기 전용 트랜잭션 하나에서 세 표를 함께 읽어 돌려줍니다. 조회 조건(`from` 포함, `to` 제외, 기준 시각 오름차순)은 다른 표와 같습니다.
- **기존 조회는 그대로**: 기존 `Query`는 지금처럼 8개 표만 돌려줍니다. 그래서 Detection Engine과 기존 화면은 연결 행을 받지 않고, 응답 크기도 지금과 같습니다.
- **서버 등록**: Collector는 같은 gRPC 서버(같은 포트)에 `agent.Topology`와 `detection.Topology`를 더 등록합니다. 두 패키지에 같은 이름의 서비스가 생겨 Go 코드에서 겹치는 이름(`UnimplementedTopologyServer`)은 기존 `agent.Collector`·`detection.Collector`와 같은 방식(한쪽을 구조체로 감싸 함께 물려받기)으로 풉니다.
- **코드 생성**: 새 파일은 기존 폴더(`proto/agent`, `proto/detection`)에 두므로, 지금의 `protoc` 명령(`proto/agent/*.proto proto/detection/*.proto`)이 새 파일도 함께 생성합니다. 명령은 바꾸지 않습니다.
- **Detection Engine**: 새 서비스를 부르지 않고, 코드도 바꾸지 않습니다.

```yaml
# gRPC 서비스: detection.Topology (proto/detection/topology.proto, Dashboard → Collector)
rpc:
  QueryConnections: { request: QueryRequest, response: QueryConnectionsResponse }

QueryConnectionsResponse:          # 각 목록은 observed_at 오름차순
  reports: [ConnectionReportRow]   # connection_reports 표
  connections: [ConnectionRow]     # connections 표
  missing: [MissingRow]            # connection_missing 표, 기존 detection.MissingRow

ConnectionReportRow:
  observed_at: timestamp
  node: string
  agent_id: string

ConnectionRow:
  observed_at: timestamp
  node: string                     # 보고한 Agent의 노드
  namespace: string                # 이하 Connection과 같은 필드
  pod: string
  service: string
  remote: string
  remote_namespace: string
  remote_service: string
  established: uint32
  connecting: uint32
  retransmitting: uint32
  rtt_ms: optional double
```

## 5. 연결 지도 화면

Dashboard에 `GET /topology`를 더합니다. 기존 화면처럼 서버에서 HTML과 SVG를 만들고, 외부 그래프 라이브러리는 쓰지 않습니다. 기존 화면 위쪽에는 이 화면으로 가는 링크 하나만 더합니다.

### 요청 처리

- **주소 값**: `range`(1m·5m·15m, 기본 5m), `ns`(보여 줄 namespace, 기본 `TOPOLOGY_NAMESPACE`), `refresh`(자동 갱신 끄기). 범위 목록은 기존 화면의 것을 그대로 쓰지만, 기존 `parseRange`는 값이 없으면 15분을 고르므로 기본값 5분은 연결 지도에서 따로 정합니다.
- **조회**: Collector `QueryConnections`로 범위 안의 연결 보고·연결·`missing` 행을, Detection Engine `GetState`로 서비스 상태와 Pod 목록을 가져옵니다. 한쪽이 실패해도 다른 쪽 결과로 화면을 만들고 실패를 알립니다. Collector 조회가 실패하면 선을 그리지 않고 모든 서비스 칸을 "보지 못함"으로 그립니다. 빈 지도가 "연결 없음"으로 보이지 않게 하기 위해서입니다.
- **제한 시간**: 두 조회에 기존 `QUERY_TIMEOUT`(기본 2s)을 각각 씁니다. 연결 조회는 기존 화면처럼 1분씩 나누지 않고 범위 전체를 한 번에 받습니다. 15분 범위도 2초 안에 끝나고 응답이 gRPC 기본 한도(4MiB)보다 충분히 작은지는 클러스터에서 잽니다(8절). 넘으면 기존 화면처럼 1분씩 나눠 조회합니다.

### 관측 상태

서비스 칸을 그리기 전에 Pod마다 연결을 볼 수 있었는지 정합니다.

- **Pod 목록**: Detection Engine `GetState`의 서비스별 인스턴스(Pod와 노드)를 씁니다. 판정 대상 namespace(`TARGET_NAMESPACES`) 밖의 서비스는 이 목록에 없으므로, 연결의 한쪽 끝으로 관측됐을 때만 칸이 생깁니다.
- **보지 못함**: Pod가 있는 노드의 마지막 연결 보고(`connection_reports` 행)가 `EDGE_STALE_AFTER`보다 오래됐거나, 그 보고에 그 Pod나 그 노드 전체의 `missing`이 있으면 그 Pod는 "보지 못함"입니다.
- **연결 없음**: 보지 못한 Pod가 아닌데 그 서비스에서 나가거나 들어오는 연결이 범위 안에 없으면 "연결 없음"입니다.

### 선 판정

화면 표시용 판정입니다. 장애를 열지는 않습니다.

1. **보고 한 줄의 상태**: `connecting`이나 `retransmitting`이 1 이상이면 실패, `rtt_ms`가 `EDGE_RTT_MS` 이상이면 지연, 그 밖에는 정상입니다.
2. **선 상태**: 시간 순서로 보며, 최근 `EDGE_CONSECUTIVE`(기본 3)번 연속 실패면 실패, 연속 지연 이상이면 지연으로 바꿉니다. 실패·지연에서 벗어날 때도 같은 횟수만큼 연속으로 벗어나야 합니다. RTT가 한 번 튀거나 재전송이 한 번 나서 색이 바뀌지 않게 하기 위해서입니다. 복제본이 여러 개면 Pod마다 판정하고 가장 나쁜 상태를 씁니다.
3. **관측 없음**: 마지막 관측이 `EDGE_STALE_AFTER`(기본 20초)보다 오래되면 선을 흐리게 그리고 마지막 관측 시각을 적습니다. 실패였던 선은 실패로 둡니다. 연결 시도가 실패한 뒤 다시 시도하기까지 기다리는 동안에는 소켓이 없기 때문입니다.
4. **사라짐**: 표시 범위 안에 관측이 없으면 지도에서 뺍니다.

### 그리기

- **서비스 칸**: 이름과 상태 색을 표시합니다. 상태 색은 Detection Engine의 서비스 상태(헬스체크와 리소스 판정)를 기존 화면과 같은 색으로 씁니다. `GetState`에 없는 서비스(판정 대상 namespace 밖)는 상태 색 없이 흰 바탕으로 그리고 툴팁에 "판정 대상 아님"을 적습니다. Detection Engine의 "알 수 없음"과 섞지 않기 위해서입니다. 테두리는 연결이 관측된 서비스면 실선, 연결 없음이면 점선입니다. 모든 Pod를 보지 못했고 관측된 연결도 없으면 빗금 칸에 "보지 못함"을 적고, 일부 Pod만 보지 못했으면 칸에 "보지 못한 Pod n개"를 덧붙입니다. 이름을 붙이지 못한 상대는 회색 "외부" 칸입니다.
- **선**: 방향 화살표가 있습니다. 색은 상태(정상 회색, 지연 주황, 실패 빨강)이고, 실패는 점선입니다. 굵기는 연결 수(1개, 2~3개, 4개 이상)이고, 라벨은 RTT(ms) 또는 "응답 없음"입니다.
- **배치**: 들어오는 선이 없는 서비스를 맨 왼쪽 열에 두고, 나머지는 그 서비스들에서 가장 긴 경로의 길이로 열을 정합니다. 열 안은 이름순입니다. 호출이 순환하면 이미 방문한 서비스를 다시 따라가지 않아 끊습니다.
- **범례**: 세 출처를 적습니다. 서비스 칸과 점선 테두리는 메타데이터, 선은 실제 연결 관측, 칸의 상태 색은 Active Probe(헬스체크)를 포함한 판정입니다. 빗금 칸은 연결을 보지 못한 경우(관측 실패)라고 함께 적습니다.
- **관련 경로 강조**: 서비스 위에 마우스를 올리면 그 서비스로 들어오고 나가는 선을 강조합니다. 선의 툴팁에는 연결 수, RTT, 연결 시도·재전송 수, 마지막 관측 시각, 상태가 정해진 근거를 적습니다. 기존 화면의 작은 JavaScript 방식을 그대로 씁니다.
- **필터**: 관측된 namespace를 칩으로 보여 주고 고르면 그 namespace에서 나가는 연결만 그립니다.
- **자동 갱신**: 기존 화면과 같은 주기(`REFRESH_INTERVAL`)로 갱신합니다.

## 6. 설정과 배포 변경

- **기존 계약**: 기존 `.proto` 파일과 생성 코드는 바꾸지 않습니다. 새 파일 `proto/agent/topology.proto`, `proto/detection/topology.proto`와 그 생성 코드만 더합니다.
- **Go 모듈**: `go.mod`·`go.sum`에 `github.com/vishvananda/netlink` v1.3.1과 `github.com/vishvananda/netns`를 더합니다. 지금은 둘 다 없습니다. `golang.org/x/sys`는 지금 간접 의존성인데, `unix.NETLINK_INET_DIAG`를 직접 쓰므로 직접 의존성이 됩니다.
- **Agent**: ClusterRole에 `services` list를 더합니다(`pods` list는 이미 있습니다). DaemonSet의 `securityContext.capabilities.add`에 `SYS_ADMIN`, `SYS_PTRACE`를 더합니다. 새 설정은 없습니다.
- **Collector**: 바뀌는 설정이 없습니다. 새 표는 시작할 때 만듭니다.
- **Detection Engine**: 코드, 설정, 이미지 모두 바뀌지 않으므로 다시 배포하지 않습니다.
- **Dashboard**: 다음 설정을 더합니다.
  - `EDGE_RTT_MS`: 지연으로 보는 연결 RTT, 기본 100. 헬스체크 응답 지연 기준(`PROBE_LATENCY_HIGH_MS`)과 같은 값으로 둡니다.
  - `EDGE_CONSECUTIVE`: 선 상태를 바꾸는 연속 횟수, 기본 3. Detection Engine의 `FIRE_COUNT`·`RECOVER_COUNT`와 같은 값입니다.
  - `EDGE_STALE_AFTER`: 관측 없음으로 보는 시간, 기본 20s. Detection Engine의 `STALE_AFTER`와 같은 값입니다.
  - `TOPOLOGY_NAMESPACE`: 처음에 보여 줄 namespace, 기본 빈 값(전체). 배포 매니페스트에서는 `boutique`로 둡니다.

### 적용 순서

1. **이미지 태그 맞추기**: 클러스터에서 `kubectl set image`로 바꿔 둔 이미지가 있으면, 매니페스트의 이미지 태그를 먼저 지금 올라간 태그(또는 새로 넣을 태그)로 맞춥니다. 그대로 `kubectl apply`하면 매니페스트에 적힌 옛 태그로 되돌아갈 수 있습니다.
2. **RBAC**: Agent의 ClusterRole(`services` list)을 Agent 교체보다 먼저 적용합니다. 권한 없이 새 Agent가 시작하면 Service 목록 조회가 실패해 연결 행이 나오지 않습니다(3절 "관측 실패").
3. **ConfigMap**: Dashboard 설정을 적용합니다. ConfigMap은 Pod를 다시 만들어야 반영됩니다.
4. **이미지 교체**: Collector, Agent, Dashboard 순서로 바꿉니다. 새 서비스가 없는 Collector에도 Agent의 기본 보고는 영향을 받지 않지만(3절 "전송"), 이 순서면 연결 보고가 처음부터 저장되고 Dashboard도 처음부터 조회할 수 있습니다. 같은 태그로 이미지를 다시 넣었으면 `kubectl rollout restart`로 Pod를 다시 만듭니다. Detection Engine은 그대로 둡니다.

## 7. 구현 순서와 테스트

각 단계는 테스트를 먼저 작성해 실패를 확인한 뒤 구현하고, `gofmt`, `go vet`, `golangci-lint`, `go test`를 통과하면 다음 단계로 넘어갑니다.

1. **proto**: 새 파일 `proto/agent/topology.proto`(`agent.Topology`, `ConnectionReport`, `Connection`)와 `proto/detection/topology.proto`(`detection.Topology`, `QueryConnectionsResponse`, `ConnectionReportRow`, `ConnectionRow`)를 만들고, 지금의 생성 명령으로 코드를 생성합니다. 기존 `.proto` 파일과 생성 코드에 바뀐 곳이 없는지 확인합니다.
2. **상대 이름 붙이기**: Service selector 라벨로 이름 정하기, selector가 없거나 selector에 서비스 라벨이 없는 Service, headless Service(ClusterIP 없음) 제외, 포트가 여러 개인 Service, Pod IP로 찾기, hostNetwork Pod·끝난 Pod·IP가 없는 Pod 제외, 찾지 못한 주소를 테스트합니다.
3. **소켓 묶기**: `LISTEN` 포트 소켓과 루프백 제외, IPv4-mapped 주소 정규화, 같은 상대 묶기, `SYN_SENT`·재전송 수, RTT 최댓값(`ESTABLISHED`만), `tcp_info`가 없는 소켓을 테스트합니다. 소켓 목록을 받아 값을 돌려주는 함수로 만들어 커널 없이 테스트합니다.
4. **소켓 읽기**: namespace에 들어가 sock_diag로 소켓을 받는 부분입니다. 권한과 커널이 필요해 단위 테스트 대신 클러스터에서 확인합니다. 이때 같은 노드의 Pod마다 결과가 다른지 봅니다. family를 빠뜨려 Agent 자신의 namespace를 읽으면, 오류 없이 모든 Pod가 같은 결과를 내기 때문입니다.
5. **Agent 수집과 전송**: 가짜 읽기 함수와 가짜 Collector로 다음을 테스트합니다. Agent 자기 Pod를 읽지 않음, 목록 조회 실패 때 연결 행 없이 `missing` 한 줄만 보냄, cgroup·PID·소켓 읽기 실패와 부분 결과가 `missing`으로 남음, 연결 보고 실패 때 다시 보내지 않고 `send_failures`도 늘지 않음, `Unimplemented`에도 기본 보고와 Heartbeat가 그대로 감, 기본 보고가 큐에 남으면 연결 보고를 보내지 않음.
6. **Collector**: 행 검사(음수 `rtt_ms` 포함), 세 표의 저장과 조회, 기간 경계, 보존 기간 정리(새 표 포함), 기존 `Query` 응답에 연결 행이 섞이지 않음을 테스트합니다.
7. **Dashboard**: 선 판정(연속 횟수, 지연·실패, 벗어나기, 관측 없음, 실패 유지), 관측 상태(보지 못함과 연결 없음 구분, 노드의 연결 보고가 오래됨, 노드 전체 `missing`), 배치(열, 순환, 외부 칸), 서비스 칸(판정 대상 밖, 빗금 칸), SVG(선 종류, 라벨, 굵기), `/topology` 응답과 기본 범위 5m, namespace 필터, Collector 조회 실패 표시, 설정 기본값과 검증을 테스트합니다. 가짜 데이터로 만든 화면을 브라우저로 확인합니다.
8. **배포 파일과 문서**: 매니페스트와 `go.mod`를 고치고, 구성 요소 문서를 다음처럼 고칩니다.
   - [Monitoring Agent](monitoring-agent.md): 2절 "한 주기의 수집"(목록 네 개와 시간 배분, 소켓 읽기), 4절(Pod 소켓 목록 읽기), 6절 "전송"과 "데이터 구성"(연결 보고, `missing`의 `connections`), 7절 "배포 구성"의 권한(`services` list, capability), 9절 한계
   - [Metrics Collector](metrics-collector.md): "8개 표"라고 적은 곳(2·5·6·8·9절), 4절 검사 항목, 5절 "표 구성"과 "데이터 양", 6절 "방식"과 "데이터 구성"(새 서비스)
   - [Dashboard](dashboard.md): 1절의 "Collector는 바꾸지 않습니다"와 "토폴로지 그래프는 넣지 않습니다", 2절 코드 구성, 3절 요청 처리(새 주소)와 "나눠 조회하는 이유"의 8개 표, 7절 설정, 9절 "관련 서비스 표시"
   - [Detection Engine](detection-engine.md): 9절 "서비스 한 쌍만 막힌 경우"와 "관련 서비스 표시". 연결 지도에는 보이지만 판정에는 쓰지 않는다고 고칩니다. 코드는 바꾸지 않습니다.
   - [학교 클라우드 테스트 계획](../tests/cloudstack-test.md): "cgroup과 Agent 권한"의 "kind에서 정한 `hostPID`와 capability를 그대로 씁니다"

## 8. 클러스터 확인 계획

[학교 클라우드 테스트 계획](../tests/cloudstack-test.md)의 클러스터와 Online Boutique를 그대로 쓰고, 기록 방법(10절)도 같습니다. 각 확인에서 주입 시각과 화면이 바뀐 시각을 기록하고 화면을 캡처합니다.

- **배포**: Agent, Collector, Dashboard 이미지만 다시 넣습니다(6절 "적용 순서"). 배포 전후 Agent의 CPU·메모리 사용량과, 같은 시간 동안 Collector DB 파일이 늘어난 양을 비교합니다.
- **권한과 namespace**: 배포 뒤 연결 보고의 `missing`에 `connections` 사유가 없는지 봅니다. 사유가 있으면 Agent 로그와 함께, AppArmor 같은 노드 보안 설정이 다른 Pod의 namespace 접근(`/proc/<PID>/ns/net` 열기, `setns`)을 막는지 확인합니다. 같은 노드의 Pod 두 개를 골라 연결 행이 서로 다른지도 봅니다(Agent 자신의 namespace를 읽지 않는지).
- **조회 시간**: `/topology`를 1m·5m·15m 범위로 열어 응답 시간을 잽니다(`curl -w`). 연결 지도를 연 동안 Detection Engine의 판정 시각(`generated_at`) 간격이 늘지 않는지도 봅니다. Collector의 DB 연결이 하나라 조회하는 동안 저장과 다른 조회가 기다리기 때문입니다.
- **정상 상태**: Online Boutique 구조의 호출 관계 16개가 모두 나오고, 없는 관계가 나오지 않는지 확인합니다.
  - loadgenerator → frontend
  - frontend → adservice, cartservice, checkoutservice, currencyservice, productcatalogservice, recommendationservice, shippingservice
  - checkoutservice → cartservice, currencyservice, emailservice, paymentservice, productcatalogservice, shippingservice
  - recommendationservice → productcatalogservice
  - cartservice → redis-cart
- **연결 지연**: productcatalogservice Pod에 `tc netem delay 150ms`를 걸면, 그 서비스로 들어오는 선 3개(frontend, checkoutservice, recommendationservice)가 지연으로 바뀌고 라벨이 약 150ms가 되는지 봅니다. 해제 뒤 정상으로 돌아오는지도 봅니다.
- **한 쌍 차단**: checkoutservice → cartservice만 막는 NetworkPolicy를 걸고 checkoutservice를 재시작하면, 그 선만 실패(빨강 점선, "응답 없음")가 되고 다른 선은 정상인지 봅니다. 기존 판정에서는 장애가 열리지 않는 경우입니다.
- **수신 차단**: cartservice로 들어오는 연결을 모두 막으면 새로 연결하는 쪽만 실패가 되고, 이미 맺은 연결을 쓰는 쪽은 정상으로 남는지 봅니다. Calico는 NetworkPolicy를 걸어도 이미 맺어진 연결을 끊지 않기 때문입니다.
- **자동 발견**: 설정을 바꾸지 않고 `boutique` namespace에 새 Deployment(busybox `nc`로 frontend에 1초마다 HTTP 요청을 보내는 지속 연결)를 만듭니다. 점선 칸은 판정 대상 namespace의 Pod 목록에서 나오기 때문입니다(5절 "관측 상태"). 트래픽 전에는 점선 칸(Pod만 있음), 트래픽이 시작되면 실선 칸과 선이 나타나는지, 지우면 관측 없음으로 바뀌었다가 범위를 벗어나 사라지는지 봅니다. loadgenerator를 0개로 줄였다가 1개로 되돌려 선이 사라졌다 다시 생기는지도 봅니다.

## 9. 알려진 한계

- **스냅숏 방식**: 5초마다 한 번 소켓 목록을 보므로, 수집 사이에 열리고 닫힌 짧은 연결은 놓칠 수 있습니다. Online Boutique의 서비스 사이 호출은 연결을 유지하는 gRPC라 영향이 작습니다.
- **유휴 연결**: 연결이 열려 있으면 요청이 없어도 관계로 그립니다. RTT도 그 연결에서 마지막으로 잰 값입니다.
- **볼 수 없는 연결**: UDP, hostNetwork Pod가 연 연결, 클러스터 밖에서 들어오는 연결은 보지 않습니다.
- **장애로 열지 않음**: 선이 실패여도 장애 기록과 기존 화면에는 나타나지 않습니다.
- **Service 쪽 이름과 Pod 쪽 이름 차이**: Service selector에 서비스 라벨(`app`)이 없으면 그 Service로 가는 선의 상대는 Service 이름이 되는데, 라벨이 없는 Pod 쪽 서비스 이름은 워크로드 이름입니다. 그래서 같은 서비스가 두 칸으로 나뉠 수 있습니다. 예를 들어 `kube-dns` Service로 가는 선은 `coredns` 칸이 아니라 `kube-dns` 칸으로 그려집니다.
- **Agent 자신의 연결**: Agent Pod의 소켓은 읽지 않으므로, Agent에서 Collector로 가는 연결처럼 Agent 자신의 연결은 지도에 없습니다.
- **연결 보고 유실**: 연결 보고는 실패하면 다시 보내지 않으므로, Collector가 멈췄거나 응답하지 않던 구간의 지도 기록은 비어 있습니다.
- **권한 증가**: Agent에 `SYS_ADMIN`, `SYS_PTRACE`가 더해집니다. 노드의 모든 Pod 네트워크 namespace에 들어갈 수 있으므로 Agent 이미지와 배포를 관리하는 범위를 좁게 유지해야 합니다.
- **API 조회 부하**: Agent마다 주기마다 Service와 Pod 전체를 조회합니다. 노드와 Pod가 많은 클러스터에서는 watch 방식으로 바꿔야 합니다.
