# Monitoring Agent

> 상태: **구현**. 단위 테스트(T1)를 통과했습니다. 배포 파일과 클러스터 테스트(T3·T4)는 Web UI까지 구현한 뒤 작성하고 수행합니다.

Monitoring Agent는 Kubernetes의 각 노드에 **DaemonSet**으로 하나씩 배포되어, 그 노드와 노드 위의 Pod·컨테이너를 관측하고 결과를 Metrics Collector로 전송합니다. 관측 대상 애플리케이션의 소스코드나 설정은 변경하지 않습니다.

## 목차

1. [역할과 범위](#1-역할과-범위)
2. [코드 구성](#2-코드-구성)
3. [수집 항목](#3-수집-항목)
4. [다른 컨테이너의 데이터를 가져오는 방법](#4-다른-컨테이너의-데이터를-가져오는-방법)
5. [서비스 상태와 통신 측정](#5-서비스-상태와-통신-측정)
6. [Heartbeat와 전송](#6-heartbeat와-전송)
7. [설정과 배포 구성](#7-설정과-배포-구성)
8. [테스트](#8-테스트)
9. [알려진 한계](#9-알려진-한계)

## 1. 역할과 범위

Agent는 노드마다 하나씩 실행되며 다음 경로로 데이터를 주고받습니다.

- **커널 → Agent**: 노드의 `/proc`, `/sys/fs/cgroup`을 읽기 전용으로 읽어 노드·Pod·컨테이너 리소스 사용량을 얻습니다.
- **Kubernetes API → Agent**: 자기 노드에 있는 Pod 목록과 식별 정보를 받아 리소스 값과 연결합니다.
- **Agent → Pod**: 자기 노드의 Pod에 TCP/HTTP/gRPC health Probe를 보내 상태와 응답 지연을 측정합니다. 이 측정은 헬스체크 역할을 합니다.
- **Agent ↔ Agent**: 다른 노드의 Agent에 TCP 연결과 gRPC health 확인을 보내 노드 사이 네트워크 지연과 도달 여부를 측정합니다.
- **Agent → Metrics Collector**: 메트릭, Probe 결과, Heartbeat를 gRPC로 전송합니다. Collector는 하나만 두며 데이터를 받아 저장하는 일만 합니다.

Agent가 하는 일은 노드·Pod·컨테이너 리소스 수집, 자기 노드 서비스의 상태와 응답 시간 측정(헬스체크), 노드 사이 네트워크 측정, Heartbeat 전송, 수집 실패와 누락을 구분한 보고입니다.

데이터 저장·조회는 Metrics Collector, 장애 판정과 임계값 비교는 Detection Engine, 화면 표시는 Dashboard가 맡습니다. Agent는 대상 애플리케이션을 수정하지 않습니다.

## 2. 코드 구성

Agent는 Go로 작성한 프로그램 하나입니다. 진입점 `cmd/agent`가 `internal/`의 패키지를 조립하고, Collector와 주고받는 메시지는 `proto/agent/collector.proto`로 정합니다.

### 패키지

- **`cmd/agent`**: 진입점입니다. `main.go`는 시작과 종료 순서를 맡고, `collect.go`는 한 주기의 수집을 맡아 보고 1건을 만듭니다.
- **`internal/config`**: 환경 변수에서 설정을 읽고 검증합니다(7절).
- **`internal/procfs`**: `/proc/stat`, `/proc/meminfo`, `/proc/<PID>/net/dev`를 읽어 노드 메트릭과 Pod 네트워크 값을 만듭니다.
- **`internal/cgroup`**: cgroup v2 트리에서 Pod·컨테이너 디렉터리를 찾고 `cpu.stat`, `memory.current`, `cgroup.procs`를 읽습니다.
- **`internal/rate`**: 누적 카운터를 초당 변화량으로 바꿉니다. 첫 샘플이거나 카운터가 줄어들면 값 대신 사유를 돌려줍니다.
- **`internal/kube`**: Kubernetes API에서 자기 노드의 Pod와 Agent Pod 목록을 구독(informer)하고, Pod에서 서비스 이름·워크로드·컨테이너 목록을 뽑습니다.
- **`internal/probe`**: readinessProbe로 헬스체크 방식을 고르고, 헬스체크와 노드 사이 측정을 한 번씩 실행해 결과를 분류합니다.
- **`internal/transport`**: 보고를 큐에 보관해 Collector로 보내고, Heartbeat를 보냅니다.
- **`internal/server`**: HTTP 서버(`/healthz`, `/debug/sources`)와 gRPC health 서버를 만듭니다.
- **`proto/agent`**: Agent와 Collector의 데이터 계약(`collector.proto`)과 `protoc`로 만든 Go 코드입니다.

### 시작과 종료

1. 설정을 읽고 검증합니다. 잘못된 값이 있으면 바로 종료합니다.
2. HTTP 서버와 gRPC health 서버를 엽니다.
3. Kubernetes API 구독과 Collector 연결을 만들고, 보고 전송과 Heartbeat를 시작합니다.
4. Kubernetes API의 첫 동기화를 기다립니다. 제한 시간 안에 끝나지 않아도 멈추지 않고 다음 단계로 넘어갑니다.
5. 수집 주기마다 보고 1건을 만들어 전송 큐에 넣습니다.
6. 종료 신호를 받으면 gRPC health를 `NOT_SERVING`으로 바꾸고, 진행 중인 수집을 마친 뒤 남은 보고를 한 번 더 보내고, 서버와 Collector 연결을 닫습니다. 서버 종료는 2초까지만 기다립니다.

### 한 주기의 수집

리소스 수집, 헬스체크, 노드 사이 측정을 한 주기(기본 5s)로 함께 실행합니다. 그래서 보고 하나에 같은 주기의 리소스 값과 측정 결과가 담깁니다.

1. Kubernetes API 구독에서 자기 노드의 Pod 목록과 Agent Pod 목록을 가져옵니다. 첫 동기화 전인 목록은 비우고 `missing`에 `kubernetes_api` 사유를 남깁니다.
2. Pod마다 헬스체크를, 다른 노드의 Agent마다 노드 사이 측정을 동시에 시작합니다. 각 측정에는 제한 시간(기본 2s)을 겁니다.
3. 측정이 도는 동안 노드 메트릭(`/proc`)과 Pod·컨테이너 메트릭(cgroup, Pod 네트워크)을 읽습니다.
4. 모든 측정이 끝나면 결과를 보고 1건으로 묶습니다.
5. 출처(`procfs`, `cgroup`, `pod_netns`, `kubernetes_api`)마다 읽기 성공 여부를 기록해 `/debug/sources`로 보여 줍니다.

## 3. 수집 항목

**노드**

- CPU 사용률: % (노드 전체 코어 기준), `/proc/stat`
- CPU 코어 수: 개, `/proc/stat`
- 메모리 사용량·사용률: bytes, %, `/proc/meminfo`
- 총 메모리: bytes, `/proc/meminfo`의 `MemTotal`
- 네트워크 송수신량·전송률, 오류·drop: bytes, bytes/s, `/proc/1/net/dev`

**컨테이너**

- CPU 사용량: millicores, cgroup `cpu.stat`
- 메모리 사용량: bytes, cgroup `memory.current`

**Pod**

- 네트워크 송수신량·전송률: bytes, bytes/s, Pod 네트워크 namespace의 `net/dev`
- phase, ready, 재시작 횟수: Kubernetes API

**서비스**

- gRPC health·HTTP·TCP 응답 시간과 결과: ms, Agent의 능동 Probe (자기 노드 Pod 대상 헬스체크)

**노드 사이**

- 다른 노드 Agent까지 TCP 연결 지연(RTT), 도달 여부, gRPC health 응답: ms, Agent끼리의 능동 Probe

**Agent 자신**

- Heartbeat, 전송 실패·버린 데이터 수

### 측정값 처리 원칙

- **전송률 계산**: CPU 시간·네트워크 bytes 같은 누적 카운터는 `직전 샘플과의 차이 ÷ 실제 경과 시간`으로 계산합니다.
- **첫 샘플**: 비교할 이전 값이 없으므로 전송률을 만들지 않습니다.
- **카운터 리셋**: 값이 줄어들면(컨테이너 재시작 등) 그 구간을 버리고 리셋으로 표시합니다.
- **누락은 0이 아님**: 읽기 실패나 대상 없음은 0으로 채우지 않고, 값을 비운 채 사유(`first_sample`, `counter_reset`, `cgroup_not_found`, `read_error` 등)를 함께 보냅니다.
- **출처 구분**: Kubernetes API의 메타데이터(ready 등)와 Agent가 직접 관측한 값(Probe 결과)을 구분해 보냅니다.
- **비율은 보내지 않음**: 컨테이너 CPU·메모리는 limit 설정과 관계없이 사용량 값만 보냅니다. 노드 대비 사용 비율은 화면에서 같은 보고에 담긴 노드 코어 수와 총 메모리로 계산합니다.

## 4. 다른 컨테이너의 데이터를 가져오는 방법

### 4.1 원리

컨테이너는 Linux의 **namespace**(격리된 프로세스·네트워크·파일 시스템 공간)와 **cgroup**(자원 사용량 집계·제한)으로 구분된 일반 프로세스입니다. 커널은 모든 컨테이너의 자원 사용량을 이미 `/sys/fs/cgroup`과 `/proc`에 기록하고 있습니다.

따라서 Agent Pod가 노드의 이 경로를 **읽기 전용으로 마운트**하면, 대상 컨테이너에 아무것도 설치하거나 수정하지 않고 사용량을 읽을 수 있습니다.

```text
Agent Pod
 ├─ /host/proc            ← 노드의 /proc (읽기 전용)          : 노드 리소스, Pod 프로세스의 네트워크 통계
 ├─ /host/sys/fs/cgroup   ← 노드의 /sys/fs/cgroup (읽기 전용) : 컨테이너별 CPU·메모리
 └─ Kubernetes API        ← ServiceAccount (Pod 조회 권한)   : 이 노드의 Pod 목록과 식별 정보
```

### 4.2 "이 노드의 Pod" 찾기

1. Kubernetes Downward API로 Agent가 떠 있는 노드 이름(`spec.nodeName`)을 환경 변수로 받습니다.
2. Kubernetes API에서 `spec.nodeName=<자기 노드>` 조건으로 Pod 목록을 구독(informer)합니다. 다른 노드의 Agent Pod 목록도 라벨(`AGENT_SELECTOR`)로 따로 구독합니다(5절).
3. 각 Pod에서 다음 정보를 얻어 커널 데이터와 연결합니다.
   - **Pod UID** → cgroup에서 Pod 디렉터리를 찾는 열쇠. etcd, kube-apiserver 같은 static Pod는 cgroup 디렉터리 이름에 Pod UID 대신 `kubernetes.io/config.mirror` 주석 값이 들어가므로 이 값을 씁니다.
   - **컨테이너 ID** (`containerd://<id>`) → 컨테이너 디렉터리를 찾는 열쇠. init 컨테이너는 넣지 않습니다.
   - namespace, 이름, 소속 워크로드(Deployment 등), 라벨 → 서비스 이름

- **서비스 이름**: 다음 순서로 정합니다.
  - 설정한 라벨 키(기본 `app`)의 값
  - 노드가 소유한 static Pod는 Pod 이름에서 `-<노드 이름>`을 뗀 값(예: `etcd-<노드 이름>` → `etcd`)
  - 소속 워크로드 이름, 그것도 없으면 Pod 이름
- **워크로드 표기**: `Kind/이름` 형식입니다. ReplicaSet이 소유한 Pod는 `pod-template-hash` 라벨로 Deployment 이름을 되돌려 `Deployment/<이름>`으로 적습니다. static Pod는 `Node/<노드 이름>`입니다.

같은 서비스의 복제본(replica)은 하나의 서비스에 속한 여러 인스턴스로 다룹니다.

### 4.3 컨테이너 CPU·메모리: cgroup v2

kubelet은 Pod와 컨테이너마다 cgroup 디렉터리를 만듭니다. systemd cgroup 드라이버를 쓰는 경우의 기본 경로는 다음과 같습니다.

```text
/sys/fs/cgroup/kubepods.slice/
  └─ kubepods-burstable.slice/                                  # QoS 등급 (Guaranteed는 이 단계 없음)
      └─ kubepods-burstable-pod<UID의 '-'를 '_'로>.slice/        # Pod
          └─ cri-containerd-<컨테이너 ID>.scope/                  # 컨테이너
              ├─ cpu.stat         (usage_usec: 누적 CPU 시간)
              └─ memory.current   (현재 메모리 bytes)
```

- **CPU millicores**: `Δusage_usec ÷ Δ경과 시간(µs) × 1000`
- **메모리**: `memory.current` 값을 그대로 씁니다.
- **노드 대비 %** (화면에서 계산):
  - CPU: `컨테이너 millicores ÷ (노드 코어 수 × 1000) × 100`. 예: 4코어 노드에서 12.5m는 약 0.31%입니다.
  - 메모리: `컨테이너 memory.current ÷ 노드 MemTotal × 100`

실제 경로는 환경마다 다릅니다. 예를 들어 개발용 kind 클러스터는 kubelet의 `cgroupRoot`가 `/kubelet`이라 아래처럼 접두어가 붙습니다.

```text
/sys/fs/cgroup/kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-burstable.slice/
  kubelet-kubepods-burstable-pod<UID>.slice/cri-containerd-<컨테이너 ID>.scope/
```

그래서 Agent는 고정 경로를 쓰지 않고, cgroup 트리를 깊이 6까지 **탐색**해 이름에 Pod UID가 들어 있는 디렉터리를 찾습니다. cgroup 드라이버별 이름 규칙(systemd의 `kubepods-burstable-pod<UID>.slice`, cgroupfs의 `pod<UID>`)은 `internal/cgroup`에 모았습니다. 컨테이너 디렉터리는 Pod 디렉터리 바로 아래에서 이름에 컨테이너 ID가 들어 있는 디렉터리입니다. 찾지 못하면 `cgroup_not_found`로 보고합니다.

**cgroup을 직접 읽는 이유**: kubelet의 통계 API나 컨테이너 런타임 API를 쓰면 구현이 쉽지만, 이미 다른 도구가 집계한 값을 가져오는 셈이라 "수집 기능 직접 구현"의 의미가 약해집니다. cgroup은 커널이 기록하는 원천 값이라 CPU 부하 실험(E1)의 결과도 직접 확인할 수 있습니다.

### 4.4 Pod 네트워크

한 Pod 안의 컨테이너들은 네트워크 namespace를 공유하므로, 네트워크는 **Pod 단위**로 측정합니다.

1. Pod cgroup 아래 컨테이너 cgroup의 `cgroup.procs`에서 Pod에 속한 프로세스 ID를 하나 얻습니다. Pod 수준 cgroup의 `cgroup.procs`는 비어 있기 때문입니다.
2. 노드의 `/proc/<PID>/net/dev`를 읽습니다. 이 파일은 그 프로세스의 네트워크 namespace 기준 인터페이스 통계를 보여 줍니다.
3. Pod의 `eth0` 송수신 bytes를 사용하고 `lo`는 제외합니다.

이를 위해 Agent는 노드의 프로세스를 볼 수 있어야 합니다(`hostPID`). 권한 문제로 읽지 못할 때 노드 쪽 veth 인터페이스 통계(`/sys/class/net/<veth>/statistics/`)를 쓰는 대체 방식은 구현하지 않았습니다. 실제 클러스터에서 권한 문제 없이 읽히는지는 전체 시스템 테스트에서 확인합니다.

- **hostNetwork Pod**: 노드 네트워크를 그대로 쓰므로 Pod 네트워크를 측정하지 않고 `network`를 비웁니다. 측정 대상이 아니므로 `missing`에도 남기지 않습니다. CPU·메모리는 수집합니다.

### 4.5 노드 리소스

노드의 `/proc/stat`, `/proc/meminfo`, `/proc/1/net/dev`(노드 init 프로세스 = 노드 네트워크 namespace)를 읽습니다. Pod 트래픽이 이중으로 집계되지 않도록 `lo`, `veth*` 등 가상 인터페이스는 설정(`NODE_IFACE_EXCLUDE`, 기본 `lo,veth`)에 따라 제외합니다.

- **코어 수**: `/proc/stat`의 `cpu0`, `cpu1` … 줄 수(현재 켜져 있는 CPU 수)로 셉니다. Agent 컨테이너 안에서 보이는 CPU 수(Go `runtime.NumCPU()`)는 Agent에 걸린 CPU 제한의 영향을 받을 수 있어 쓰지 않습니다.
- **총 메모리**: `/proc/meminfo`의 `MemTotal`(kB 단위)을 bytes로 바꿔 씁니다.
- **메모리 사용량**: `MemTotal − MemAvailable`로 계산합니다.

## 5. 서비스 상태와 통신 측정

- **측정 대상**: 각 Agent는 **자기 노드에 있는 Pod**만 측정합니다.
- **검사 방식 선택**: Pod 스펙에 적힌 readinessProbe 정의를 읽어 서비스마다 같은 방식으로 Agent가 직접 확인합니다. 정의가 없으면 컨테이너 포트에 TCP로 확인합니다. 대상과 방식은 readinessProbe로만 정하며, 설정으로 바꾸는 기능은 없습니다.
- **헬스체크 제외 대상**: 다음 Pod는 헬스체크를 보내지 않고 결과를 `not_applicable`로 보고합니다.
  - 포트가 없는 Pod
  - `hostNetwork` Pod: Pod IP가 노드 IP이고, `127.0.0.1`에만 포트를 여는 경우가 있습니다.
  - 실행 중(Running)이 아닌 Pod
  - IP가 아직 없는 Pod
- **readinessProbe 해석**:
  - 이름 붙은 포트(`port: http` 등)는 컨테이너 포트 이름으로 찾습니다.
  - `httpGet`의 `host`와 `httpHeaders`는 따르지 않고 Pod IP로 보냅니다.
  - HTTPS는 인증서를 검증하지 않고, gRPC는 평문으로 연결합니다.
- **gRPC Probe**: gRPC 표준 health 검사(`grpc.health.v1.Health/Check`)를 보내 응답이 `SERVING`인지와 응답 시간을 잽니다. Online Boutique의 gRPC 서비스 9개가 이 방식입니다.
- **HTTP Probe**: HTTP 경로가 있는 서비스(frontend의 `/_healthz`)는 응답 상태 코드와 응답 시간을 잽니다.
- **TCP Probe**: 그 밖의 서비스(redis-cart)는 Pod IP:port로 연결이 완료될 때까지 걸린 시간을 잽니다.
- **결과 분류**:
  - `ok`: 정상 응답
  - `timeout`: 제한 시간 안에 응답 없음
  - `refused`: 연결 거부 (포트 닫힘, 프로세스 중지)
  - `http_error`: HTTP 4xx/5xx
  - `grpc_not_serving`: gRPC health 응답이 `SERVING`이 아님
  - `error`: 그 밖의 오류
  - `not_applicable`: 헬스체크 대상이 아님

실패한 Probe는 지연 시간을 0으로 기록하지 않고 결과 분류만 남깁니다.

### 헬스체크와 노드 사이 측정의 구분

- **헬스체크 (Agent → 자기 노드 Pod)**: Agent와 대상 Pod가 같은 노드에 있어 요청이 노드 안의 가상 인터페이스만 거칩니다. 네트워크 지연이 1ms 미만으로 작으므로, 이 측정은 대상이 응답하는지(가용성)와 앱 처리 시간이 포함된 응답시간을 보여 주는 헬스체크로 씁니다.
- **노드 사이 측정 (Agent ↔ Agent)**: 각 Agent는 다른 노드의 Agent에 연결 하나를 열어, TCP 연결 시간(노드 사이 RTT)과 같은 연결로 보낸 gRPC health 확인(`grpc.health.v1.Health/Check`) 응답을 함께 잽니다. 다른 Agent의 위치는 Kubernetes API의 Agent Pod 목록으로 찾고, 결과는 Pod가 아니라 노드 이름을 기준으로 기록합니다. 노드가 N개면 주기마다 N×(N-1)번 측정합니다.
- **측정용 연결**: 측정할 때마다 TCP 연결을 새로 열고, 측정이 끝나면 닫습니다. 연결을 계속 열어 두면 주기마다 TCP 연결 시간을 잴 수 없고, 연결이 끊긴 뒤 gRPC가 다시 연결하는 간격이 점점 길어져 복구를 늦게 알아채기 때문입니다.
- **노드 사이 결과 해석**: TCP 연결이 시간 안에 안 되면 노드나 경로에 닿지 않는 것이고, 연결이 거부되면 노드에는 닿지만 Agent가 떠 있지 않은 것입니다. TCP 연결은 되는데 gRPC health 확인이 실패하면 노드 네트워크는 정상이고 상대 Agent에 문제가 있는 것입니다. gRPC health 응답 시간에는 상대 Agent의 처리 시간이 섞이므로 RTT로 쓰지 않습니다.
- **Agent 종료와 노드 사이 측정**: Agent는 종료 신호를 받으면 `NOT_SERVING`으로 바꾼 뒤 일부러 기다리지 않고 종료합니다. 그래서 다른 Agent는 `grpc_not_serving` 대신 `refused`만 볼 수도 있습니다.
- **두 결과의 조합**: 서비스 상태는 헬스체크로 정하고, 그 서비스가 놓인 노드의 네트워크가 나쁘면 함께 표시합니다. 한 노드와 오가는 측정이 모두 나쁘면 그 노드의 문제이고, 한 쌍만 나쁘면 그 경로의 문제입니다. 구체적인 판정 규칙은 Detection Engine에서 정합니다.

다른 노드의 Pod를 하나하나 측정하지 않는 이유는, 측정 횟수가 노드 수 × Pod 수로 늘어나고 같은 서비스에 값이 여러 개 생겨 저장과 화면 표시가 어려워지기 때문입니다.

TCP 연결 응답은 커널이 처리하므로 앱이 멈춰 있어도 TCP Probe는 성공할 수 있습니다. 그래서 헬스체크는 gRPC health나 HTTP처럼 애플리케이션까지 닿는 확인을 우선합니다. 다만 gRPC health 응답도 서비스가 직접 구현한 것이라, `SERVING`이어도 실제 요청 처리는 실패할 수 있습니다.

## 6. Heartbeat와 전송

### Heartbeat

일정 주기(기본 5s)로 Agent ID, 노드, 순번(`seq`), 시작 시각, 누적 전송 실패 수, 버린 보고 수를 보냅니다. 시작하자마자 한 번 보내고, 메트릭과는 **별도 gRPC 호출**로 보내 메트릭 처리가 늦어져도 Heartbeat가 밀리지 않게 합니다.

- **재시도 없음**: 실패한 Heartbeat는 다시 보내지 않고, `seq`는 성공 여부와 관계없이 1씩 늘립니다. 그래서 Collector가 처음 받은 `seq`가 0이 아닐 수 있습니다.
- **재시작 구분**: Agent가 재시작하면 `seq`가 0부터 다시 시작하고 시작 시각(`started_at`)이 바뀝니다. 받는 쪽은 `started_at`이 바뀐 것으로 "재시작"을, Heartbeat가 끊긴 것으로 "연락 두절"을 구분합니다.
- **`send_failures`**: 실패로 끝난 `Report`·`Heartbeat` 호출 수입니다. 종료 중에 취소된 호출은 세지 않습니다.

### 전송

- 보고는 먼저 **크기가 정해진 큐**(기본 120건)에 넣습니다. 큐가 가득 차면 오래된 보고부터 버리고, 버린 수를 Heartbeat에 기록합니다.
- 전송 주기(기본 5s)마다 큐 앞에서부터 최대 20건씩 묶어 gRPC로 Collector에 보내고, 큐에 보고가 남아 있으면 이어서 보냅니다. 묶음 하나를 보내고 성공 여부를 응답으로 받는 단순 호출(unary RPC)을 씁니다. 메시지 형식은 Agent와 Collector가 함께 쓰는 protobuf 정의(`.proto`)로 정합니다.
- 전송에 실패하면 묶음을 큐에 둔 채 재시도 간격을 두 배씩 늘려(최대 30s) 다시 보냅니다.
- Collector에 연결할 수 없거나(`UNAVAILABLE`) 제한 시간(기본 3s)을 넘긴(`DEADLINE_EXCEEDED`) 경우에만 재시도합니다. 형식 오류처럼 다시 보내도 실패할 오류는 재시도하지 않고 버린 수에 더합니다.
- 제한 시간 초과도 재시도하므로, Collector가 이미 저장했지만 응답만 늦었던 묶음이 다시 갈 수 있습니다. Collector는 (`agent_id`, `seq`, `observed_at`)으로 중복을 거릅니다. `agent_id`는 Pod 이름이고 컨테이너만 재시작하면 `seq`가 0부터 다시 시작하므로, `seq`만으로는 보고를 구분할 수 없습니다.
- 종료 신호를 받으면 진행 중인 수집을 마친 뒤 남은 보고를 한 번 더 보냅니다.
- 연결 유지(keepalive)를 위해 10초마다 연결 확인을 보내고, 3초 안에 응답이 없으면 연결을 끊습니다. Collector는 이 확인을 5초 간격까지, 진행 중인 호출이 없을 때도 허용합니다.
- protobuf는 값이 없는 숫자 필드를 0으로 읽습니다. 그래서 측정값 필드는 값의 유무를 구분할 수 있게(`optional`) 정의하고, 값이 없을 때는 사유를 함께 보냅니다.
- Probe와 Collector 호출에는 제한 시간을 둡니다. Kubernetes API는 시작할 때 첫 동기화를 기다리는 시간(기본 10s)만 제한합니다. 그 뒤 끊긴 연결은 watch가 스스로 다시 연결하며, 요청마다 제한 시간을 두지는 않습니다.
- Heartbeat와 보고 전송은 Kubernetes API 첫 동기화를 기다리지 않고 먼저 시작합니다. 동기화 전의 보고는 Pod 관련 목록을 비우고 `missing`에 `kubernetes_api` 사유를 남깁니다.
- 시각은 UTC로 기록하고, 전송률 계산에는 시스템 시계 변경의 영향을 받지 않는 단조 시계를 씁니다.

### 데이터 구성

Agent와 Collector가 주고받는 메시지의 구성입니다. 실제 정의는 protobuf(`.proto`)로 하고, 여기서는 읽기 쉽게 YAML로 나타냅니다.

- **타입**: `string`, `uint32`, `uint64`, `double`, `bool`, `timestamp`는 protobuf 타입입니다. `[Report]`처럼 대괄호로 적거나 `-`로 시작하는 항목은 여러 개를 담는 목록이고, `enum(...)`은 가질 수 있는 값입니다.
- **`optional`**: 값이 없을 수 있는 필드입니다. 값이 없으면 0으로 채우지 않고 비운 뒤, `missing`에 사유를 남깁니다. Probe 실패는 `result`로 구분합니다.
- **출처**: 주석에 `Kubernetes API`라고 적은 필드는 Kubernetes가 알려 준 메타데이터이고, 측정값은 Agent가 직접 관측한 값입니다.

```yaml
# gRPC 서비스: agent.Collector (proto/agent/collector.proto)
rpc:
  Report:    { request: ReportBatch, response: Ack }  # 수집 결과 묶음
  Heartbeat: { request: Heartbeat,   response: Ack }  # 생존 신호, 보고와 별도 호출

Ack: {}                                  # 내용 없음. 실패는 gRPC 상태 코드로 받음

ReportBatch:
  reports: [Report]                      # 아직 보내지 못한 보고를 순서대로 묶음

Report:
  agent_id: string                       # Agent Pod 이름
  node: string                           # Agent가 실행 중인 노드 이름
  seq: uint64                            # 보고 순번, Agent 시작 시 0부터
  observed_at: timestamp                 # 수집 시각 (UTC)

  node_metrics:                          # 노드, /proc
    cpu_percent: optional double         # %, 노드 전체 코어 기준
    cpu_cores: optional uint32           # 개, /proc/stat의 cpuN 줄 수
    memory_bytes: optional uint64        # bytes, 사용량
    memory_total_bytes: optional uint64  # bytes, MemTotal
    memory_percent: optional double      # %
    network:                             # 인터페이스별 (lo, veth 등 제외)
      - iface: string
        rx_bytes: optional uint64        # bytes, 누적
        tx_bytes: optional uint64
        rx_bps: optional double          # bytes/s
        tx_bps: optional double
        rx_errors: optional uint64       # 개, 누적
        tx_errors: optional uint64
        rx_drops: optional uint64
        tx_drops: optional uint64

  pods:                                  # 이 노드의 Pod
    - namespace: string                  # Kubernetes API
      pod: string                        # Kubernetes API
      pod_uid: string                    # Kubernetes API
      service: string                    # 라벨로 정한 서비스 이름
      workload: string                   # 소속 워크로드 (예: Deployment/cartservice)
      phase: string                      # Kubernetes API
      ready: bool                        # Kubernetes API
      restarts: uint32                   # Kubernetes API
      network:                           # Pod 네트워크 namespace의 eth0
        rx_bytes: optional uint64        # bytes, 누적
        tx_bytes: optional uint64
        rx_bps: optional double          # bytes/s
        tx_bps: optional double
      containers:
        - name: string
          container_id: string
          cpu_millicores: optional double  # millicores, cgroup cpu.stat
          memory_bytes: optional uint64    # bytes, cgroup memory.current

  probes:                                # 헬스체크 (Agent → 자기 노드 Pod)
    - target_pod: string
      service: string
      source: string                     # 측정 출발지 (agent:<노드>)
      protocol: optional enum(grpc | http | tcp)  # 헬스체크 대상에서 빠진 Pod는 비움
      address: optional string           # Pod IP:port
      result: enum(ok | timeout | refused | http_error | grpc_not_serving | error | not_applicable)
      latency_ms: optional double        # ms, 실패하면 비움
      http_status: optional uint32       # HTTP Probe의 응답 상태 코드

  node_probes:                           # 노드 사이 측정 (Agent → 다른 노드 Agent)
    - target_node: string
      target_agent_pod: string
      address: string                    # 상대 Agent Pod IP:gRPC 포트
      tcp:
        result: enum(ok | timeout | refused | error)
        latency_ms: optional double      # ms, TCP 연결 시간 (RTT)
      grpc:                              # TCP 연결이 실패하면 비움
        result: enum(ok | timeout | grpc_not_serving | error)
        latency_ms: optional double      # ms, gRPC health 응답 시간 (RTT로 쓰지 않음)

  missing:                               # 값이 비어 있는 항목과 사유
    - source: enum(procfs | cgroup | pod_netns | kubernetes_api)
      target: string                     # 노드, Pod, 컨테이너 ID, 인터페이스 이름
      field: string                      # 비어 있는 필드 이름
      reason: enum(first_sample | counter_reset | cgroup_not_found | read_error)

Heartbeat:
  agent_id: string
  node: string
  seq: uint64                            # Heartbeat 순번, Agent 시작 시 0부터
  started_at: timestamp                  # Agent 시작 시각
  sent_at: timestamp                     # 보낸 시각
  send_failures: uint64                  # 누적 전송 실패 수
  dropped_reports: uint64                # 큐 초과 등으로 버린 보고 수
```

- **proto 파일**: `proto/agent/collector.proto`에 두고 버전을 나누지 않습니다. Agent와 Collector는 항상 같은 최신 정의를 씁니다. 필드 이름은 위 YAML과 같습니다.
- **enum 값**: proto에서는 `<enum 이름>_<값 대문자>`로 씁니다(예: `ok` → `PROBE_RESULT_OK`, `first_sample` → `MISSING_REASON_FIRST_SAMPLE`). 0번 값은 `*_UNSPECIFIED`이며 보내지 않습니다.
- **메시지 타입 이름**: YAML에 없는 타입 이름은 `NodeMetrics`, `InterfaceMetrics`, `PodMetrics`, `PodNetwork`, `ContainerMetrics`, `Probe`, `NodeProbe`, `ProbeOutcome`, `Missing`입니다. `node_probes[].tcp`와 `node_probes[].grpc`는 같은 `ProbeOutcome`(결과 + 지연)을 쓰고, 결과 값은 헬스체크와 같은 `ProbeResult`를 씁니다.
- **Pod 표기**: `target_pod`와 `missing.target`의 Pod는 `<namespace>/<pod>`로 적습니다. 컨테이너 ID가 아직 없는 컨테이너는 `<namespace>/<pod>/<컨테이너 이름>`입니다.
- **목록 전체를 못 읽은 경우**: `missing.field`에 상위 필드 이름(`network`, `pods`, `node_probes`)을 적습니다.

## 7. 설정과 배포 구성

### 설정

설정은 모두 환경 변수로 받고, 시작할 때 검증해 잘못된 값이 있으면 종료합니다. 괄호 안은 기본값입니다.

- **필수(기본값 없음)**: `NODE_NAME`, `POD_NAME`, `POD_NAMESPACE`, `COLLECTOR_ADDR`(`host:port`)
- **주기·제한 시간**: `COLLECT_INTERVAL`(5s), `PROBE_TIMEOUT`(2s), `HEARTBEAT_INTERVAL`(5s), `SEND_INTERVAL`(5s), `COLLECTOR_TIMEOUT`(3s), `SEND_BACKOFF_MAX`(30s), `K8S_SYNC_TIMEOUT`(10s)
- **전송 큐**: `QUEUE_CAPACITY`(120), `BATCH_MAX_REPORTS`(20)
- **대상 구분**: `SERVICE_LABEL`(`app`), `AGENT_SELECTOR`(`app.kubernetes.io/name=monitoring-agent`), `NODE_IFACE_EXCLUDE`(`lo,veth`)
- **포트·경로**: `HTTP_PORT`(8080), `GRPC_PORT`(9090), `HOST_PROC`(`/host/proc`), `HOST_CGROUP`(`/host/sys/fs/cgroup`)
- **값 검사**: 주기는 1s~5m입니다. `PROBE_TIMEOUT`은 `COLLECT_INTERVAL`보다, `COLLECTOR_TIMEOUT`은 `SEND_INTERVAL`·`HEARTBEAT_INTERVAL`보다 짧아야 합니다. 두 포트는 서로 달라야 하고, 경로는 절대 경로여야 합니다.
- **`NODE_IFACE_EXCLUDE`**: 빈 값이면 기본값 `lo,veth`를 씁니다. 아무것도 빼지 않으려면 `,`를 줍니다.

### 포트와 상태 확인

- **HTTP 8080**: 상태 확인(`/healthz`)과 진단(`/debug/sources`)을 받습니다. `/debug/sources`는 출처별 마지막 읽기 결과(`ok`, `last_success`, `last_error`, `last_error_at`)를 보여 줍니다.
- **gRPC 9090**: 다른 Agent의 노드 사이 측정(gRPC health)을 받습니다. Agent가 종료 신호를 받으면 health 상태를 먼저 `NOT_SERVING`으로 바꿉니다.
- **`kubernetes_api` 항목**: `/debug/sources`의 `kubernetes_api`는 첫 동기화가 끝났는지를 뜻합니다. 그 뒤의 연결 오류는 `last_error_at`으로 확인합니다.

### 배포 구성

> 상태: **설계**. 배포 파일(Dockerfile, Kubernetes 매니페스트)은 아직 없습니다. Web UI까지 구현한 뒤 전체 시스템 테스트를 준비하면서 아래 설계대로 작성합니다.

- **이미지**: 정적 바이너리 + distroless (셸 없는 최소 이미지)
- **배포 단위**: DaemonSet (control-plane을 포함해 노드마다 1개)
- **업데이트 방식**: 롤링 업데이트 기본값(기존 Pod를 지운 뒤 새 Pod 생성)을 유지해 한 노드에 Agent가 2개 뜨지 않게 합니다. 교체하는 동안 잠깐 Agent가 없는 노드는 장애가 아니라 관측 불가로 다룹니다.
- **마운트**: `/proc` → `/host/proc`, `/sys/fs/cgroup` → `/host/sys/fs/cgroup` (모두 읽기 전용)
- **프로세스 가시성**: `hostPID: true` (Pod 네트워크 통계 읽기용)
- **네트워크**: Pod 네트워크 사용 (Collector Service, Pod IP, 다른 노드 Agent에 접근)
- **권한**: root로 실행하되 privileged는 쓰지 않습니다. capability는 모두 제거한 뒤 실제로 필요한 것만 추가합니다.
- **Kubernetes 권한**: ServiceAccount + ClusterRole (`pods`: get, list, watch)
- **설정**: ConfigMap으로 위 환경 변수를 넣습니다. 노드 이름(`NODE_NAME`)은 Downward API로 받습니다.

## 8. 테스트

테스트는 빠르고 자주 돌리는 것부터 실제 환경에서 확인하는 것까지 네 층으로 나눕니다. 지금은 T1만 수행했습니다. T2는 수행하지 않고, T3·T4는 Web UI까지 구현한 뒤 전체 시스템으로 진행합니다.

1. **T1 단위 테스트**: 파서·계산·분류·큐를 확인합니다. `go test`로 코드를 바꿀 때마다 실행합니다.
2. **T2 로컬 통합**: 실제 커널 파일과 Docker 컨테이너로 수집값을 확인하고 `docker stats`와 비교합니다.
3. **T3 클러스터**: kind 3노드에 DaemonSet으로 배포해 배치·권한·정확도·장애 반응을 확인합니다.
4. **T4 교내 Solid Cloud 클러스터**: 교내 Solid Cloud(OpenStack)에서 VM으로 클러스터를 구성해, 실제와 비슷한 환경에서 노드 리소스 정확도, 노드 사이 지연, 노드 중지·격리를 확인하고 장시간 실행합니다.

### T1 단위 테스트

`go test -count=1 ./...`로 실행합니다. 실제 시스템에서 복사한 샘플 파일과 테스트용 가짜 디렉터리를 사용하고, 호스트의 실제 `/proc` 파일도 읽어 값의 범위를 확인합니다.

- **`/proc` 파서**: 실제 샘플, 필드 누락, 빈 파일
- **cgroup 파서**: `cpu.stat` 필드 순서 변화, 필드 누락
- **cgroup 경로 탐색**: systemd·cgroupfs 구조, QoS 등급별 경로, 존재하지 않는 컨테이너
- **전송률 계산**: 첫 샘플, 카운터 감소, 경과 시간 0
- **Probe 분류**: 테스트 HTTP·gRPC health 서버로 정상·오류 응답, `NOT_SERVING`, 닫힌 포트, 응답 지연에 의한 timeout
- **Probe 방식 선택**: readinessProbe 정의(gRPC, HTTP, TCP)별 선택, 정의가 없을 때 TCP, 포트가 없을 때 제외
- **다른 Agent 목록**: 자기 노드 제외, Pod 재생성 시 주소 교체, 교체 중 같은 노드에 Agent가 둘일 때 하나만 사용
- **전송 큐**: 테스트용 gRPC 서버로 Collector 연결 불가·응답 지연 시 보관·재시도, 형식 오류 시 재시도하지 않음, 큐 초과 시 오래된 데이터 버림
- **메시지 변환**: 값이 없는 필드와 0이 구분되어 전달됨
- **설정 검증**: 음수 주기, 주기보다 긴 제한 시간 등 잘못된 값 거부

### T2 로컬 통합

수행하지 않습니다. Kubernetes 없이 Docker 컨테이너를 관측하는 실행 모드를 만들지 않았기 때문입니다. 대신 다음과 같이 확인합니다.

- 노드 코어 수·총 메모리는 T3에서 노드 capacity와 비교합니다.
- 컨테이너 CPU·메모리는 T3의 정확도 시나리오로 비교합니다.
- 노드 CPU·메모리 사용량과 노드 네트워크는 아직 외부 도구와 비교하지 않았습니다.

### T3 클러스터 (kind 3노드)

Web UI까지 구현한 뒤 전체 시스템으로 진행합니다. 시나리오 스크립트와 30분 연속 실행도 이때 작성하고 수행합니다. 각 시나리오는 **준비 → 주입 → 확인 → 정리** 순서로 실행하고 통과 여부와 측정값을 출력합니다. Agent가 보낸 데이터는 Collector에 저장된 값으로 확인합니다.

- **DaemonSet 배치**: control-plane을 포함해 노드마다 Agent 정확히 1개가 Ready, 각 Agent가 자기 노드를 뺀 나머지 노드를 측정
- **권한·수집 출처**: `/proc`, cgroup, API 모두 읽기 성공, privileged 아님
- **노드별 Pod 매핑**: 보고된 Pod 목록이 `kubectl get pods -o wide`의 노드별 목록과 일치
- **노드 총량**: 보고된 코어 수·총 메모리가 `kubectl get node`의 `status.capacity`(`cpu`, `memory`)와 일치
- **CPU 정확도**: 1코어의 50% 부하 Pod → 500m ± 10%
- **메모리 정확도**: 200MiB 점유 Pod → 200MiB ± 10%
- **Pod 네트워크**: 두 Pod 사이 정해진 크기 전송 → 증가량 ± 10%
- **Pod 재생성**: 새 Pod로 수집되고 같은 서비스로 묶임
- **서비스 중단**: Probe가 `refused`/`timeout`, 복구 후 `ok`
- **네트워크 지연**: 대상 Pod에 `tc netem delay 200ms` → Probe 지연 약 +200ms
- **노드 사이 지연**: 한 노드의 `eth0`에 `tc netem delay 200ms` → 그 노드와 오가는 노드 사이 측정만 약 +200ms, 그 노드의 헬스체크는 그대로
- **Collector 중단**: 큐 보관·재전송, 초과 시 버린 수 기록
- **Agent 재시작**: Heartbeat `seq` 리셋과 시작 시각 변경, 다른 Agent가 새 Pod 주소로 다시 측정
- **노드 중단 (개발용)**: 그 노드의 Heartbeat가 끊기고, 다른 Agent의 그 노드 측정이 실패로 바뀌었다가 복구
- **연속 실행 30분**: 누락 샘플 비율과 Agent 자체 CPU·메모리 사용량

허용 오차 ±10%는 시작 기준이며, 실제 측정 후 조정하면 그 근거를 함께 기록합니다.

### T4 교내 Solid Cloud 클러스터

kind의 노드는 같은 호스트의 컨테이너라서 노드 단위 값이 사실상 호스트 전체 값이고, 노드 장애도 실제와 다릅니다. 그래서 교내 Solid Cloud(OpenStack)에 VM으로 Kubernetes 클러스터를 구성해, 실제와 비슷한 조건에서 다시 확인합니다. 노드 장애 실험(E5)도 이 클러스터에서 수행합니다.

- **클러스터 구성**: VM 3대 이상(가능하면 control-plane 1대 + worker 3대), kubeadm + containerd. kind와 같은 Agent 이미지·매니페스트·대상 앱 버전을 그대로 배포하고, 환경 차이는 설정값으로만 둡니다.
- **T3 시나리오 재실행**: kind에서 확인한 시나리오를 그대로 다시 실행합니다.
- **노드 리소스 정확도**: VM 안의 `top`, `free -b`, `nproc` 값, OpenStack에서 정한 VM 사양(vCPU, 메모리)과 비교합니다.
- **노드 사이 네트워크**: 실제 VM 사이 RTT를 `ping`과 비교하고, 한 VM의 NIC에 `tc netem delay`를 걸어 그 노드와 오가는 측정만 늘어나는지 확인합니다.
- **노드 중지**: OpenStack에서 VM을 멈춰 그 노드의 Heartbeat가 끊기고 다른 Agent의 측정이 실패로 바뀌는지, 다시 켰을 때 복구되는지 확인합니다.
- **노드 격리**: 보안 그룹 규칙이나 `iptables`로 노드는 켜져 있지만 통신만 끊긴 상태를 만들어, 노드 중지와 어떻게 다르게 보이는지 확인합니다.
- **장시간 실행**: 오래 연속 실행하면서 누락 샘플 비율과 Agent 자체 사용량을 기록합니다.

VM들이 같은 물리 서버에 놓일 수 있어 물리 서버 장애는 재현하지 않고, VM 중지·격리를 노드 장애로 봅니다.

## 9. 알려진 한계

- **서비스 간 경로**: Agent → Pod Probe는 "서비스 A → 서비스 B" 실제 호출 경로와 다르므로, 특정 서비스 간 연결 차단을 놓칠 수 있습니다. Probe 출발지를 함께 기록하고, 서비스 간 경로 측정 방식은 Detection Engine 설계 단계에서 보완합니다.
- **노드 단위 측정**: 노드 사이 측정은 노드 경로만 보므로, 다른 노드에서 특정 Pod로 들어오는 트래픽만 막힌 경우는 보이지 않습니다.
- **Agent만 멈춘 경우**: 다른 노드에서는 노드 장애와 비슷하게 보입니다. Kubernetes의 노드 상태와 Agent Pod 상태를 함께 보고, 구분이 안 되면 Suspected로 표시합니다.
- **kind 환경의 노드 사이 통신**: kind의 노드는 같은 호스트의 컨테이너라 노드 사이 RTT도 작습니다. kind에서는 측정 흐름만 확인하고, 실제 노드 사이 값은 다중 VM에서 확인합니다.
- **cgroup 경로 차이**: 경로가 런타임·드라이버마다 다릅니다. 실제 클러스터에서 경로를 확인하고, 찾지 못하면 오류로 보고합니다.
- **kind 환경의 노드 값**: kind에서는 노드 리소스 값이 호스트 전체 값입니다. 노드 대비 비율도 호스트 전체 기준이 됩니다. kind는 흐름 검증용으로 쓰고, 정확도는 다중 VM에서 확인합니다.
- **메모리 비율의 의미**: `memory.current`에는 컨테이너가 쓴 페이지 캐시가 포함됩니다. 그래서 컨테이너별 비율을 더한 값이 노드 메모리 사용률과 맞지 않을 수 있습니다.
- **Agent 자체 부하**: Agent의 부하가 측정값에 영향을 줄 수 있으므로 Agent 자신의 사용량을 함께 보고합니다.
- **hostNetwork Pod**: kube-proxy, CNI, control-plane static Pod는 헬스체크가 없습니다.
- **종료 중인 Pod**: 삭제가 시작된 Pod도 phase가 Running이라 헬스체크를 계속 보냅니다. 이때 나오는 실패는 일반 실패와 구분되지 않으며, 보고에 종료 중 표시가 없습니다. 처리는 Detection Engine에서 정합니다.
- **Kubernetes API 단절**: 첫 동기화 뒤 API 연결이 끊기면 마지막으로 받은 Pod 목록으로 계속 보고하며, `missing`을 남기지 않습니다.
- **노드 인터페이스 제외 기본값**: `lo,veth`는 kind(kindnet) 기준입니다. flannel, calico, cilium 같은 다른 CNI에서는 `cni0`, `cali`, `cilium_` 같은 접두어를 더해야 Pod 트래픽이 노드 네트워크에 이중으로 집계되지 않습니다.
- **버린 보고 수**: 큐가 가득 찬 상태에서 전송 중이던 보고가 버린 것으로 세어진 뒤 전송에 성공하면, 복구 직후 `dropped_reports`가 1~2건 많게 셀 수 있습니다.
