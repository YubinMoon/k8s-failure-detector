# Monitoring Agent 구현

> 상태: **구현**. T1 단위 테스트를 통과했습니다. 클러스터 테스트(T3·T4)는 Web UI까지 구현한 뒤 전체 시스템으로 진행합니다.

Monitoring Agent는 [설계 문서](monitoring-agent.md)대로 구현했습니다. 이 문서에는 설계와 달라진 점만 적고, 적지 않은 내용은 설계 문서와 같습니다. 각 절 번호는 설계 문서의 절 번호와 같습니다.

- **코드**: `cmd/agent`(Agent), `internal/`(수집·Probe·전송), `proto/agent/collector.proto`(데이터 계약)
- **배포**: 배포 파일은 아직 없습니다. 전체 시스템 테스트를 준비할 때 작성합니다(6절).
- **테스트**: `go test ./...`(T1)

## 2. 수집 항목

- **노드 메모리 사용량**: `MemTotal − MemAvailable`로 계산합니다(`free`의 used와 같은 기준).

## 3. 다른 컨테이너의 데이터를 가져오는 방법

- **static Pod의 cgroup 키**: etcd, kube-apiserver 같은 static Pod는 cgroup 디렉터리 이름에 Pod UID 대신 `kubernetes.io/config.mirror` 주석 값이 들어갑니다. 이 Pod는 주석 값으로 디렉터리를 찾습니다.
- **서비스 이름**: 설계는 라벨로 정한다고만 적었습니다. 구현은 다음 순서로 정합니다.
  - 설정한 라벨 키(기본 `app`)의 값
  - 노드가 소유한 static Pod는 Pod 이름에서 `-<노드 이름>`을 뗀 값(예: `etcd-<노드 이름>` → `etcd`)
  - 소속 워크로드 이름, 그것도 없으면 Pod 이름
- **워크로드 표기**: `Kind/이름` 형식입니다. ReplicaSet이 소유한 Pod는 `pod-template-hash` 라벨로 Deployment 이름을 되돌려 `Deployment/<이름>`으로 적습니다. static Pod는 `Node/<노드 이름>`입니다.
- **컨테이너 목록**: init 컨테이너는 넣지 않습니다.
- **Pod 프로세스 ID (3.4)**: Pod 수준 cgroup의 `cgroup.procs`는 비어 있습니다. 그래서 Pod cgroup 아래 컨테이너 cgroup의 `cgroup.procs`에서 PID를 얻습니다.
- **veth 대체 방식 (3.4)**: 구현하지 않았습니다. `/proc/<PID>/net/dev`만 읽으며, 실제 클러스터에서 권한 문제 없이 읽히는지는 전체 시스템 테스트에서 확인합니다.
- **hostNetwork Pod (3.4)**: 노드 네트워크를 그대로 쓰므로 Pod 네트워크를 측정하지 않고 `network`를 비웁니다. 측정 대상이 아니므로 `missing`에도 남기지 않습니다. CPU·메모리는 수집합니다.

## 4. 서비스 상태와 통신 측정

- **측정 주기**: 리소스 수집, 헬스체크, 노드 사이 측정을 한 주기(`COLLECT_INTERVAL`, 기본 5s)로 함께 실행합니다. 보고 하나에 같은 주기의 리소스 값과 측정 결과가 담깁니다.
- **헬스체크 제외 대상**: 포트가 없는 Pod 외에 다음 Pod도 `not_applicable`로 보고합니다.
  - `hostNetwork` Pod: Pod IP가 노드 IP이고, `127.0.0.1`에만 포트를 여는 경우가 있습니다.
  - 실행 중(Running)이 아닌 Pod
  - IP가 아직 없는 Pod
- **방식 지정**: 헬스체크 대상과 방식은 readinessProbe로만 정합니다. 설정으로 바꾸는 기능은 없습니다.
- **readinessProbe 해석**:
  - 이름 붙은 포트(`port: http` 등)는 컨테이너 포트 이름으로 찾습니다.
  - `httpGet`의 `host`와 `httpHeaders`는 따르지 않고 Pod IP로 보냅니다.
  - HTTPS는 인증서를 검증하지 않고, gRPC는 평문으로 연결합니다.
- **Agent 종료와 노드 사이 측정**: Agent는 종료 신호를 받으면 `NOT_SERVING`으로 바꾼 뒤 일부러 기다리지 않고 종료합니다. 그래서 다른 Agent는 `grpc_not_serving` 대신 `refused`만 볼 수도 있습니다.

## 5. Heartbeat와 전송

- **Kubernetes API 제한 시간**: 시작할 때 첫 동기화를 기다리는 시간(기본 10s)만 제한합니다. 그 뒤 끊긴 연결은 watch가 스스로 다시 연결하며, 요청마다 제한 시간을 두지는 않습니다.
- **시작 순서**: Heartbeat와 보고 전송은 Kubernetes API 첫 동기화를 기다리지 않고 먼저 시작합니다. 동기화 전의 보고는 Pod 관련 목록을 비우고 `missing`에 `kubernetes_api` 사유를 남깁니다.
- **Heartbeat 재시도**: 실패한 Heartbeat는 다시 보내지 않고, `seq`는 성공 여부와 관계없이 1씩 늘립니다. 그래서 Collector가 처음 받은 `seq`가 0이 아닐 수 있습니다. Agent 재시작은 `started_at`이 바뀐 것으로 판단해야 합니다.
- **`send_failures`**: 실패로 끝난 `Report`·`Heartbeat` 호출 수입니다. 종료 중에 취소된 호출은 세지 않습니다.
- **중복 전송**: 제한 시간 초과(`DEADLINE_EXCEEDED`)도 재시도합니다. 그래서 Collector가 이미 저장했지만 응답만 늦었던 묶음이 다시 올 수 있습니다.
  - Collector는 (`agent_id`, `seq`, `observed_at`)으로 중복을 거른 뒤 저장해야 합니다.
  - `agent_id`는 Pod 이름이고, 컨테이너만 재시작하면 `seq`가 0부터 다시 시작합니다. 그래서 `seq`만으로는 보고를 구분할 수 없습니다.
- **종료 시 전송**: 종료 신호를 받으면 진행 중인 수집을 마친 뒤 남은 보고를 한 번 더 보냅니다.
- **연결 유지(keepalive)**: Agent는 10초마다 연결 확인을 보내고, 3초 안에 응답이 없으면 연결을 끊습니다. Collector는 이 연결 확인을 거부하지 않도록 설정해야 합니다(예: 최소 간격 5s, 스트림 없이도 허용).

### 데이터 구성

- **서비스 이름**: `agent.Collector`입니다. proto 파일은 `proto/agent/`에 두고 버전을 나누지 않습니다. Agent와 Collector는 항상 같은 최신 정의를 씁니다.
- **필드 이름**: 설계 YAML과 같습니다.
- **enum 값**: proto에서는 `<enum 이름>_<값 대문자>`로 씁니다(예: `ok` → `PROBE_RESULT_OK`, `first_sample` → `MISSING_REASON_FIRST_SAMPLE`). 0번 값은 `*_UNSPECIFIED`이며 보내지 않습니다.
- **메시지 타입 이름**: YAML에 없던 타입 이름은 `NodeMetrics`, `InterfaceMetrics`, `PodMetrics`, `PodNetwork`, `ContainerMetrics`, `Probe`, `NodeProbe`, `ProbeOutcome`, `Missing`으로 정했습니다. `node_probes[].tcp`와 `node_probes[].grpc`는 같은 `ProbeOutcome`(결과 + 지연)을 쓰고, 결과 값은 헬스체크와 같은 `ProbeResult`를 씁니다.
- **Pod 표기**: `target_pod`와 `missing.target`의 Pod는 `<namespace>/<pod>`로 적습니다. 컨테이너 ID가 아직 없는 컨테이너는 `<namespace>/<pod>/<컨테이너 이름>`입니다.
- **목록 전체를 못 읽은 경우**: `missing.field`에 상위 필드 이름(`network`, `pods`, `node_probes`)을 적습니다.

## 6. 배포 구성

배포 파일(Dockerfile, Kubernetes 매니페스트)은 아직 없습니다. Web UI까지 구현한 뒤 전체 시스템 테스트를 준비하면서 작성합니다. 아래는 지금 코드에 정해진 내용입니다.

- **포트**: HTTP 8080(`/healthz`, `/debug/sources`)과 gRPC 9090(gRPC health)입니다.
- **상태 확인**: `/debug/sources`의 `kubernetes_api` 항목은 첫 동기화가 끝났는지를 뜻합니다. 그 뒤의 연결 오류는 `last_error_at`으로 확인합니다.
- **설정 항목**: 모두 환경 변수로 받고, 시작할 때 검증해 잘못된 값이 있으면 종료합니다. 설계에 적은 "Probe 대상" 설정은 없습니다(4절 "방식 지정").
  - 필수(기본값 없음): `NODE_NAME`, `POD_NAME`, `POD_NAMESPACE`, `COLLECTOR_ADDR`
  - 주기·제한 시간: `COLLECT_INTERVAL`, `PROBE_TIMEOUT`, `HEARTBEAT_INTERVAL`, `SEND_INTERVAL`, `COLLECTOR_TIMEOUT`, `SEND_BACKOFF_MAX`, `K8S_SYNC_TIMEOUT`
  - 전송 큐: `QUEUE_CAPACITY`, `BATCH_MAX_REPORTS`
  - 대상 구분: `SERVICE_LABEL`, `AGENT_SELECTOR`, `NODE_IFACE_EXCLUDE`
  - 포트·경로: `HTTP_PORT`, `GRPC_PORT`, `HOST_PROC`, `HOST_CGROUP`
- **`NODE_IFACE_EXCLUDE`**: 빈 값이면 기본값 `lo,veth`를 씁니다. 아무것도 빼지 않으려면 `,`를 줍니다.

## 7. 테스트

- **T2 로컬 통합**: 수행하지 않습니다. Kubernetes 없이 Docker 컨테이너를 관측하는 실행 모드를 만들지 않았기 때문입니다. 대신 다음과 같이 확인합니다.
  - T1은 호스트의 실제 `/proc` 파일을 읽어 값의 범위만 확인합니다.
  - 노드 코어 수·총 메모리는 T3에서 노드 capacity와 비교합니다.
  - 컨테이너 CPU·메모리는 T3의 정확도 시나리오로 비교합니다.
  - 노드 CPU·메모리 사용량과 노드 네트워크는 아직 외부 도구와 비교하지 않았습니다.
- **T3·T4**: Web UI까지 구현한 뒤 전체 시스템으로 진행합니다. 그 전까지 각 구성 요소는 T1 단위 테스트만 둡니다. 시나리오 스크립트와 30분 연속 실행도 이때 작성하고 수행합니다.

## 8. 알려진 한계

설계 문서의 한계에 더해 구현에서 다음을 확인했습니다.

- **hostNetwork Pod**: kube-proxy, CNI, control-plane static Pod는 헬스체크가 없습니다.
- **종료 중인 Pod**: 삭제가 시작된 Pod도 phase가 Running이라 헬스체크를 계속 보냅니다. 이때 나오는 실패는 일반 실패와 구분되지 않으며, 보고에 종료 중 표시가 없습니다. 처리는 Detection Engine에서 정합니다.
- **Kubernetes API 단절**: 첫 동기화 뒤 API 연결이 끊기면 마지막으로 받은 Pod 목록으로 계속 보고하며, `missing`을 남기지 않습니다.
- **노드 인터페이스 제외 기본값**: `lo,veth`는 kind(kindnet) 기준입니다. flannel, calico, cilium 같은 다른 CNI에서는 `cni0`, `cali`, `cilium_` 같은 접두어를 더해야 Pod 트래픽이 노드 네트워크에 이중으로 집계되지 않습니다.
- **버린 보고 수**: 큐가 가득 찬 상태에서 전송 중이던 보고가 버린 것으로 세어진 뒤 전송에 성공하면, 복구 직후 `dropped_reports`가 1~2건 많게 셀 수 있습니다.
