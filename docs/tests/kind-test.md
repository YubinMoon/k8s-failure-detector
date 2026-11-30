# kind 테스트 계획

> 상태: **실행**. 4~11절을 로컬 kind 클러스터에서 실행했고, 발견한 코드 문제는 고친 뒤 확인했습니다. 이때는 이미지를 직접 빌드해 노드에 넣었습니다.

로컬 kind 클러스터에 Online Boutique와 네 구성 요소(Monitoring Agent, Metrics Collector, Detection Engine, Dashboard)를 배포해 전체 흐름이 동작하는지 확인하고, 장애 실험을 미리 연습하는 계획입니다. 여기서 문제를 찾아 고친 뒤 교내 DKU Cloud(Apache CloudStack)의 다중 VM 클러스터에서 노드 장애를 포함한 본 실험을 합니다.

## 목차

1. [목적과 범위](#1-목적과-범위)
2. [진행 순서](#2-진행-순서)
3. [준비](#3-준비)
4. [클러스터 없이 화면 확인](#4-클러스터-없이-화면-확인)
5. [클러스터 만들기](#5-클러스터-만들기)
6. [이미지 빌드와 배포](#6-이미지-빌드와-배포)
7. [배포 확인](#7-배포-확인)
8. [정상 상태 측정](#8-정상-상태-측정)
9. [관측 쪽 장애 테스트](#9-관측-쪽-장애-테스트)
10. [장애 실험 예행 연습](#10-장애-실험-예행-연습)
11. [노드 장애 사전 점검](#11-노드-장애-사전-점검)
12. [기록 방법](#12-기록-방법)
13. [문제가 생겼을 때](#13-문제가-생겼을-때)

## 1. 목적과 범위

**kind에서 확인하는 것**

- **배포**: 이미지와 매니페스트만으로 네 구성 요소가 뜨고, Agent가 control-plane을 포함한 모든 노드에 하나씩 뜹니다.
- **수집**: Agent가 Online Boutique Pod의 CPU·메모리(cgroup), Pod 네트워크, 헬스체크, 노드 사이 측정을 빠짐없이 보냅니다.
- **판정과 화면**: 정상 상태에서 모든 서비스와 노드가 UP이고, Dashboard 한 화면에 요약·상태·그래프·장애가 보입니다.
- **관측 실패 구분**: Collector, Detection Engine, Agent가 멈췄을 때 이를 대상 서비스 장애로 표시하지 않습니다.
- **장애 실험 절차**: CPU 부하, Pod 중지, 네트워크 지연, 연결 차단 실험의 주입·해제 명령, 기대한 탐지 결과, 시각 기록 방법이 실제로 통하는지 확인합니다.

**kind로는 확인할 수 없어 다중 VM 클러스터로 넘기는 것**

- **노드 리소스 값**: kind의 노드는 같은 호스트의 컨테이너라 노드 CPU·메모리 사용률이 호스트 전체 값입니다.
- **노드 사이 지연**: 노드가 한 호스트에 있어 RTT가 매우 작습니다. 실제 값과 기준값(`NODE_RTT_HIGH_MS`)이 알맞은지는 다중 VM에서 봅니다.
- **노드 장애**: 실제 VM 정지나 네트워크 단절, 그때의 Kubernetes 동작(NotReady, Pod 재배치)은 다중 VM에서만 볼 수 있습니다. kind에서는 판정 흐름만 미리 점검합니다(11절).
- **Kubernetes 버전**: kind는 1.37, 다중 VM 클러스터는 1.32를 씁니다. 버전 차이로 생기는 문제는 다중 VM에서 다시 확인합니다.
- **탐지 지연 수치**: kind에서 잰 지연은 절차 확인용입니다. 실험 결과로는 다중 VM에서 잰 값을 씁니다.

## 2. 진행 순서

각 단계의 통과 기준을 모두 만족해야 다음 단계로 넘어갑니다.

1. **클러스터 없이 화면 확인**: Collector, Detection Engine, Dashboard를 로컬 프로세스로 띄워 빈 화면과 관측 실패 표시를 봅니다.
2. **클러스터 만들기**: kind 3노드(control-plane 1 + worker 2)와 Calico를 설치합니다.
3. **이미지 빌드와 배포**: 네 구성 요소 이미지, Online Boutique, 모니터링 매니페스트를 올립니다.
4. **배포 확인**: 수집, 저장, 판정, 화면을 차례로 확인합니다.
5. **정상 상태 측정**: 장애 없이 30분 돌려 오탐과 값의 분포를 봅니다.
6. **관측 쪽 장애 테스트**: Collector, Detection Engine, Dashboard, Agent를 멈췄다 살립니다.
7. **장애 실험 예행 연습**: 노드 장애를 뺀 네 실험을 한 번씩 해 봅니다.
8. **노드 장애 사전 점검(선택)**: 노드 장애 판정 흐름만 확인합니다.

## 3. 준비

**도구**

- **Docker, kind, kubectl**: kind v0.33.0, kubectl v1.37.2를 씁니다.
- **grpcurl, jq**: Collector와 Detection Engine에 직접 조회해 값을 확인합니다. `grpcurl`은 `~/go/bin`에 있습니다.
- **커널 설정**: kind 노드 3개를 띄우려면 inotify 한도를 올려 둡니다(`fs.inotify.max_user_watches=524288`, `fs.inotify.max_user_instances=512`).

**고정하는 버전**

- **kind 노드 이미지**: `kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5` (kind v0.33.0의 기본 이미지)
- **CNI**: Calico v3.33.1. 다중 VM 클러스터와 같은 CNI를 쓰고, 연결 차단 실험에서 NetworkPolicy로 연결을 막기 위해서입니다.
- **Online Boutique**: v0.10.7의 `release/kubernetes-manifests.yaml`

**배포 파일**

- **`Dockerfile`**: multi-stage 파일 하나에서 `--target`으로 구성 요소를 고릅니다. 정적 빌드(`CGO_ENABLED=0`)한 바이너리만 distroless 이미지에 넣습니다.
- **`deploy/kind/cluster.yaml`**: kind 클러스터 구성입니다.
- **`deploy/k8s/`**: namespace, Collector, Detection Engine, Dashboard, Agent 매니페스트입니다. 각 구성 요소 문서의 "배포 구성"을 따릅니다.

**기록 폴더**

명령 출력과 화면 캡처는 저장소 밖 폴더에 모읍니다. 아래 명령은 모두 `OUT`이 정해진 터미널에서 실행합니다.

```sh
OUT=~/kind-test/$(date -u +%Y%m%d)
mkdir -p "$OUT"
```

## 4. 클러스터 없이 화면 확인

클러스터를 만들기 전에 Dashboard의 화면과 실패 표시부터 브라우저로 확인합니다. Agent 없이 띄우므로 서비스와 노드는 비어 있습니다.

**빌드와 실행**

```sh
for c in agent collector detector dashboard; do
  CGO_ENABLED=0 go build -o "$OUT/bin/$c" "./cmd/$c"
done

# 터미널 1: Collector
DB_PATH="$OUT/smoke.db" "$OUT/bin/collector"
# 터미널 2: Detection Engine (Collector와 기본 포트가 9000으로 같아 9001을 씁니다)
COLLECTOR_ADDR=127.0.0.1:9000 GRPC_PORT=9001 "$OUT/bin/detector"
# 터미널 3: Dashboard
COLLECTOR_ADDR=127.0.0.1:9000 DETECTOR_ADDR=127.0.0.1:9001 "$OUT/bin/dashboard"
```

브라우저에서 `http://127.0.0.1:8080/`을 엽니다.

**통과 기준**

- **정상 연결**: 알림 없이 서비스 0개, 노드 0개로 표시되고 화면 배치가 깨지지 않습니다.
- **Detection Engine 중단**(터미널 2 중지): "판정 정보를 가져오지 못함" 알림과 함께 마지막 판정 결과가 흐리게 표시됩니다. 15초가 지나면 "판정이 N초 동안 갱신되지 않음" 알림이 더해집니다.
- **Detection Engine이 멈춘 채 Dashboard 재시작**: 받아 둔 판정이 없으므로 "판정 정보 없음"이 표시됩니다. `curl -i http://127.0.0.1:8080/healthz`는 200을 돌려줍니다.
- **Collector 중단**(Detection Engine을 다시 띄운 뒤 터미널 1 중지): "Detection Engine 관측 실패: Collector 조회 실패: …"와 "메트릭을 가져오지 못함: …" 알림이 뜹니다.
- **복구**: 멈춘 프로세스를 다시 띄우면 다음 자동 갱신(5초)에 알림이 사라집니다.
- **화면 조작**: 1분·5분·15분 범위 버튼과 자동 갱신 끄기·켜기가 동작하고, 선택한 값이 주소에 남습니다.

## 5. 클러스터 만들기

`deploy/kind/cluster.yaml`의 내용입니다.

```yaml
# kind 테스트용 클러스터 (docs/tests/kind-test.md 5절)
# kind(Docker 컨테이너를 노드로 쓰는 Kubernetes)로 노드 3개짜리 클러스터를 만듭니다.
#   - Cluster: control-plane 1개와 worker 2개, 네트워크 설정
# kubectl이 아니라 `kind create cluster --config`에 넘기는 파일입니다.
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
name: failure-detector
networking:
  disableDefaultCNI: true     # 기본 CNI(kindnet) 대신 Calico를 설치합니다
  podSubnet: 10.244.0.0/16    # 흔한 LAN 대역(192.168.x.x)과 겹치지 않게 kind 기본 대역을 씁니다
# 노드 목록입니다. 세 노드 모두 같은 버전을 쓰도록 이미지를 digest(@sha256)로 고정합니다.
nodes:
  - role: control-plane
    image: kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
  - role: worker
    image: kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
  - role: worker
    image: kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
```

```sh
kind create cluster --config deploy/kind/cluster.yaml
kubectl apply -f https://raw.githubusercontent.com/projectcalico/calico/v3.33.1/manifests/calico.yaml
kubectl wait -n kube-system --for=condition=ready pod -l k8s-app=calico-node --timeout=5m
kubectl get nodes -o wide
kubectl get storageclass

# 노드 안의 도구 확인 (네트워크 지연·노드 장애 실험에서 씁니다)
for n in failure-detector-control-plane failure-detector-worker failure-detector-worker2; do
  docker exec "$n" sh -c 'command -v tc nsenter crictl'
done
```

**통과 기준**

- **노드**: `failure-detector-control-plane`, `failure-detector-worker`, `failure-detector-worker2`가 모두 Ready입니다.
- **Calico**: `calico-node` Pod가 노드마다 Ready입니다. Calico는 kubeadm 설정에서 Pod 대역을 읽으므로, Pod IP가 `10.244.x.x`인지 `kubectl get pods -A -o wide`로 확인합니다. Ready가 되지 않고 로그에 RPF(`rp_filter`) 오류가 있으면 `kubectl -n kube-system set env daemonset/calico-node FELIX_IGNORELOOSERPF=true`를 적용합니다.
- **저장소 클래스**: `standard`가 있습니다. Collector의 PVC가 이것을 씁니다.
- **노드 도구**: 노드마다 `tc`, `nsenter`, `crictl`이 있습니다. `tc`가 없으면 `docker exec <노드> sh -c 'apt-get update && apt-get install -y iproute2'`로 설치합니다. 노드 컨테이너 안에만 설치되며 클러스터를 지우면 사라집니다.

테스트를 모두 마친 뒤에는 `kind delete cluster --name failure-detector`로 지웁니다.

## 6. 이미지 빌드와 배포

**이미지**

네 구성 요소의 이미지(`linux/amd64`)는 GitHub 컨테이너 레지스트리에 있고, `deploy/k8s/` 매니페스트에 `ghcr.io/yubinmoon/failure-detector/<이름>:v1.0`으로 적혀 있습니다. 노드가 직접 내려받으므로 빌드하지 않아도 됩니다. 매니페스트의 `imagePullPolicy`는 `IfNotPresent`라 노드에 같은 이름의 이미지가 있으면 그것을 쓰고, 없으면 레지스트리에서 받습니다.

**직접 빌드할 때 (선택)**

코드를 고쳤거나 레지스트리에서 이미지를 받을 수 없을 때만 따릅니다. 매니페스트에 적힌 이름과 태그로 빌드해 kind 노드에 넣습니다.

```sh
docker build --target agent -t ghcr.io/yubinmoon/failure-detector/agent:v1.0 .
docker build --target collector -t ghcr.io/yubinmoon/failure-detector/collector:v1.0 .
docker build --target detector -t ghcr.io/yubinmoon/failure-detector/detector:v1.0 .
docker build --target dashboard -t ghcr.io/yubinmoon/failure-detector/dashboard:v1.0 .

kind load docker-image --name failure-detector ghcr.io/yubinmoon/failure-detector/agent:v1.0
kind load docker-image --name failure-detector ghcr.io/yubinmoon/failure-detector/collector:v1.0
kind load docker-image --name failure-detector ghcr.io/yubinmoon/failure-detector/detector:v1.0
kind load docker-image --name failure-detector ghcr.io/yubinmoon/failure-detector/dashboard:v1.0
```

모니터링을 이미 배포했다면 Pod를 다시 만들어야 새로 넣은 이미지를 씁니다.

```sh
kubectl rollout restart -n monitoring ds/monitoring-agent
kubectl rollout restart -n monitoring deploy/metrics-collector
kubectl rollout restart -n monitoring deploy/detection-engine
kubectl rollout restart -n monitoring deploy/dashboard
```

**Online Boutique**

```sh
kubectl create namespace boutique
kubectl apply -n boutique -f https://raw.githubusercontent.com/GoogleCloudPlatform/microservices-demo/v0.10.7/release/kubernetes-manifests.yaml
kubectl wait -n boutique --for=condition=available deploy --all --timeout=10m
```

- **앱 파일**: 공식 매니페스트를 그대로 쓰고 바꾸지 않습니다. `frontend-external`(LoadBalancer)은 kind에서 외부 IP를 받지 못해 Pending으로 남지만 테스트에 쓰지 않습니다.
- **판정 대상**: Deployment 12개(서비스 11개와 `loadgenerator`)입니다. `loadgenerator`는 포트와 readinessProbe가 없어 헬스체크 대신 Pod 상태(phase, ready)로 판정합니다.

**모니터링 구성 요소**

노드 지연 실험과 노드 장애 사전 점검은 worker2에서 합니다. 배포 전에 worker2에 라벨을 붙여 Collector, Detection Engine, Dashboard가 worker2에 놓이지 않게 합니다([Metrics Collector 문서](../components/metrics-collector.md#노드-장애-실험-대상-노드)). Agent와 Online Boutique는 worker2에도 뜹니다.

```sh
kubectl label node failure-detector-worker2 failure-detector/node-fault-target=true
kubectl apply -f deploy/k8s/
kubectl rollout status -n monitoring deploy/metrics-collector
kubectl rollout status -n monitoring deploy/detection-engine
kubectl rollout status -n monitoring deploy/dashboard
kubectl rollout status -n monitoring ds/monitoring-agent
```

ConfigMap에 넣는 값입니다. 적지 않은 값은 코드 기본값을 씁니다.

- **Agent**:
  - `COLLECTOR_ADDR=metrics-collector.monitoring.svc.cluster.local:9000`
  - `NODE_IFACE_EXCLUDE=lo,veth,cali,tunl,vxlan`: 기본값 `lo,veth`는 kindnet 기준입니다. Calico의 Pod 인터페이스(`cali…`)와 터널 인터페이스(`tunl0`)를 빼야 Pod 트래픽이 노드 네트워크에 이중으로 집계되지 않습니다.
  - `NODE_NAME`, `POD_NAME`, `POD_NAMESPACE`: Downward API로 넣습니다.
  - Pod 라벨 `app.kubernetes.io/name: monitoring-agent`는 `AGENT_SELECTOR` 기본값과 맞춥니다. control-plane에도 뜨도록 `node-role.kubernetes.io/control-plane` taint를 허용합니다.
- **Collector**: 기본값(`DB_PATH=/data/collector.db`, `GRPC_PORT=9000`, `RETENTION=24h`)을 쓰고 `/data`에 PVC `collector-data`를 붙입니다. kind의 기본 저장소 클래스 `standard`가 볼륨을 만듭니다.
- **Detection Engine**: `COLLECTOR_ADDR`는 Agent와 같고, `TARGET_NAMESPACES=boutique`로 Online Boutique만 판정합니다. 기준값과 연속 횟수는 기본값으로 시작합니다.
- **Dashboard**: `COLLECTOR_ADDR`와 `DETECTOR_ADDR=detection-engine.monitoring.svc.cluster.local:9000`을 넣고, 서비스 토폴로지가 처음 보여 줄 namespace로 `TOPOLOGY_NAMESPACE=boutique`를 둡니다. 화면은 `kubectl port-forward`로만 엽니다.

## 7. 배포 확인

조회용 port-forward를 터미널 하나씩 열어 둡니다. Collector와 Detection Engine이 둘 다 9000을 쓰므로 Detection Engine은 로컬 9001로 엽니다.

```sh
kubectl port-forward -n monitoring svc/metrics-collector 9000:9000
kubectl port-forward -n monitoring svc/detection-engine 9001:9000
kubectl port-forward -n monitoring svc/dashboard 8080:8080
```

### 7.1 Pod 배치

```sh
kubectl get pods -n monitoring -o wide
kubectl get pods -n boutique -o wide
kubectl logs -n monitoring -l app.kubernetes.io/name=monitoring-agent --prefix --tail=20
```

**통과 기준**

- **Agent**: 노드 3개(control-plane 포함)에 하나씩 Running·Ready입니다.
- **나머지 구성 요소**: Collector, Detection Engine, Dashboard가 하나씩 Running·Ready이고, 모두 worker2가 아닌 노드에 있습니다.
- **Online Boutique**: Pod 12개가 Running·Ready입니다.
- **Agent 로그**: `report send failed`, `list node pods failed`, `cgroup scan failed`가 반복되지 않습니다.

### 7.2 Collector에 쌓인 값

최근 30초를 조회해 파일로 저장한 뒤 항목별로 봅니다. 각 명령은 항목마다 가장 최근 값을 보여 줍니다.

```sh
FROM=$(date -u -d '30 seconds ago' +%Y-%m-%dT%H:%M:%SZ)
grpcurl -plaintext -emit-defaults -import-path proto -proto detection/collector.proto \
  -d "{\"from\":\"$FROM\"}" 127.0.0.1:9000 detection.Collector/Query > "$OUT/query-30s.json"
Q="$OUT/query-30s.json"

# 노드 수집 데이터
jq '.reports | group_by(.node) | map({node: .[0].node, count: length, cpu: .[-1].cpuPercent, mem: .[-1].memoryPercent})' "$Q"
# 노드 인터페이스
jq '[.interfaces[].iface] | unique' "$Q"
# Online Boutique 컨테이너 CPU·메모리·CPU limit
jq '[.containers[] | select(.namespace == "boutique")] | group_by(.pod) | map(.[-1] | {pod, cpu: .cpuMillicores, limit: .cpuLimitMillicores, mem: .memoryBytes})' "$Q"
# Online Boutique Pod 상태와 네트워크
jq '[.pods[] | select(.namespace == "boutique")] | group_by(.pod) | map(.[-1] | {pod, ready, rx: .rxBps, tx: .txBps})' "$Q"
# 누락 사유
jq '.missing | group_by(.source + " " + .reason) | map({source: .[0].source, reason: .[0].reason, count: length, example: .[0].target})' "$Q"
# 헬스체크
jq '[.probes[] | select(.targetPod | startswith("boutique/"))] | group_by(.service) | map(.[-1] | {service, protocol, result, latencyMs, httpStatus})' "$Q"
# 노드 사이 측정
jq '.nodeProbes | group_by(.node + ">" + .targetNode) | map(.[-1] | {from: .node, to: .targetNode, tcp: .tcpResult, rtt: .tcpLatencyMs, grpc: .grpcResult})' "$Q"
# Heartbeat
jq '.heartbeats | group_by(.node) | map(.[-1] | {node, seq, sendFailures, droppedReports})' "$Q"
```

**통과 기준**

- **노드 수집 데이터**: 노드 3개 모두 30초에 5~6건씩 있고 CPU·메모리 값이 채워져 있습니다.
- **노드 인터페이스**: `eth0`처럼 노드의 실제 인터페이스만 남고 `lo`, `cali…`, `tunl0`은 없습니다.
- **컨테이너**: Online Boutique Pod 12개 모두 CPU·메모리·CPU limit 값이 있습니다.
- **Pod 네트워크**: 12개 모두 `ready`가 true이고 `rxBps`·`txBps` 값이 있습니다. 비어 있으면 누락 사유의 `MISSING_SOURCE_POD_NETNS`를 보고 Agent 권한(`hostPID`, capability)을 확인합니다.
- **누락 사유**: `MISSING_REASON_CGROUP_NOT_FOUND`와 `MISSING_REASON_READ_ERROR`가 없습니다. `MISSING_REASON_FIRST_SAMPLE`은 Agent가 시작한 첫 주기에만 나옵니다.
- **헬스체크**:
  - gRPC 서비스 9개는 `PROBE_PROTOCOL_GRPC`, `PROBE_RESULT_OK`입니다.
  - `frontend`는 `PROBE_PROTOCOL_HTTP`, `httpStatus` 200입니다. readinessProbe에는 Cookie 헤더가 있지만 Agent는 헤더 없이 요청하므로, 이때도 200이 나오는지 여기서 확인합니다.
  - `redis-cart`는 `PROBE_PROTOCOL_TCP`, `PROBE_RESULT_OK`입니다.
  - `loadgenerator`는 `PROBE_RESULT_NOT_APPLICABLE`입니다.
- **노드 사이 측정**: 경로 6개(노드 3개 × 다른 노드 2개) 모두 TCP와 gRPC가 `PROBE_RESULT_OK`입니다.
- **Heartbeat**: 노드 3개 모두 있고 `sendFailures`, `droppedReports`가 0입니다.

### 7.3 Detection Engine 판정

```sh
grpcurl -plaintext -emit-defaults -import-path proto -proto detection/detector.proto \
  127.0.0.1:9001 detection.Detector/GetState > "$OUT/state.json"
jq '{generatedAt, observation, summary, thresholds,
     nodes: [.nodes[] | {name, status}],
     services: [.services[] | {id, status, reason}],
     firing: [.incidents[] | select(.state == "INCIDENT_STATE_FIRING")]}' "$OUT/state.json"
kubectl logs -n monitoring deploy/detection-engine --tail=20
```

**통과 기준**

- **관측 상태**: `observation.ok`가 true입니다.
- **요약**: 노드 3개, 서비스 12개이고 12개 모두 UP입니다.
- **노드**: 모두 `NODE_STATUS_UP`입니다.
- **장애**: 열린 장애(`firing`)가 없습니다.
- **기준값**: `thresholds`가 설정값(노드 CPU 90, 노드 메모리 90, Pod CPU 80, 응답 지연 100)과 같습니다.
- **로그**: JSON 한 줄 형식이고 `collector query failed`가 없습니다.

### 7.4 Dashboard 화면

1920×1080 창에서 `http://127.0.0.1:8080/`을 엽니다.

**통과 기준**

- **요약**: 알림 줄이 없고 서비스 12개, 노드 3개가 모두 UP으로 표시됩니다.
- **한 화면**: 서비스 카드 12개, 노드 카드 3개, 오른쪽 장애 영역이 스크롤 없이 보이고, 겹치거나 잘린 글자가 없습니다.
- **서비스 카드**: CPU(limit 대비 %), 응답 지연(ms), 메모리, 정상 인스턴스 수(1/1), 그래프와 회색 점선 기준선(CPU 80, 응답 지연 100)이 보입니다. `loadgenerator`는 응답 지연이 `-`, 그래프가 "데이터 없음"입니다.
- **노드 카드**: CPU·메모리 %, Heartbeat 지난 시간(5초 안팎), 기준선 90이 보입니다.
- **화면 조작**: 범위 버튼과 자동 갱신 끄기·켜기가 동작하고, 켜 두면 5초마다 갱신됩니다.
- **응답 시간**: 아래 명령이 200을 돌려주고, 시간이 `QUERY_TIMEOUT`(2s)보다 충분히 짧습니다.

```sh
curl -s -o /dev/null -w '%{http_code} %{time_total}s\n' 'http://127.0.0.1:8080/?range=15m'
```

### 7.5 Collector 재시작 뒤 기록 유지

```sh
kubectl rollout restart -n monitoring deploy/metrics-collector
kubectl rollout status -n monitoring deploy/metrics-collector
```

**통과 기준**

- **기록 유지**: 새 Collector가 Ready가 된 뒤 Dashboard의 15분 그래프에 재시작 전 구간이 남아 있습니다.
- **오판 없음**: 재시작하는 동안 새 장애가 열리지 않습니다. Agent 로그의 전송 실패는 재시작하는 동안에만 나옵니다.

## 8. 정상 상태 측정

`loadgenerator`의 기본 부하만 둔 채 장애 없이 30분 둡니다. 기준값을 바꿀지는 이 측정을 보고 정합니다.

**오탐**

```sh
kubectl logs -n monitoring deploy/detection-engine \
  | jq -c 'select(.msg == "incident opened") | .incident | {rule, target, title, detected_at}'
```

열린 장애가 0건이어야 합니다. 나오면 규칙, 대상, 판정 근거를 기록합니다.

**값의 분포**

최근 15분을 조회해 서비스별 중앙값, p95, 최댓값을 봅니다.

```sh
FROM=$(date -u -d '15 minutes ago' +%Y-%m-%dT%H:%M:%SZ)
grpcurl -plaintext -max-msg-sz 67108864 -import-path proto -proto detection/collector.proto \
  -d "{\"from\":\"$FROM\"}" 127.0.0.1:9000 detection.Collector/Query > "$OUT/query-15m.json"
Q="$OUT/query-15m.json"

# 서비스별 헬스체크 응답 지연(ms)
jq -r '[.probes[] | select((.targetPod | startswith("boutique/")) and .latencyMs != null) | {k: .service, v: .latencyMs}]
  | group_by(.k)[] | (map(.v) | sort) as $v
  | "\(.[0].k)\tmedian=\($v[$v|length/2|floor])\tp95=\($v[$v|length*0.95|floor])\tmax=\($v[-1])"' "$Q"

# 서비스별 CPU limit 대비 %
jq -r '[.containers[] | select(.namespace == "boutique" and .cpuMillicores != null and .cpuLimitMillicores != null)
  | {k: .service, v: (.cpuMillicores / .cpuLimitMillicores * 100)}]
  | group_by(.k)[] | (map(.v) | sort) as $v
  | "\(.[0].k)\tmedian=\($v[$v|length/2|floor])\tp95=\($v[$v|length*0.95|floor])\tmax=\($v[-1])"' "$Q"
```

- **서비스 값**: 위 두 명령의 결과를 저장합니다. CPU limit이 작은 `redis-cart`(125m)와 요청을 많이 받는 `frontend`(200m)를 특히 봅니다.
- **노드 값**: 같은 방식으로 `.reports`의 `cpuPercent`·`memoryPercent`와 `.nodeProbes`의 `tcpLatencyMs`를 봅니다. kind에서는 호스트 전체 값이므로 기록만 합니다.
- **시스템 자체 부하**: `.containers`에서 `namespace == "monitoring"`인 컨테이너의 CPU·메모리를 봅니다.
- **Dashboard 응답 시간**: 15분 범위 화면의 응답 시간(7.4절 명령)을 5번 잽니다.
- **DB 크기**: Collector가 놓인 노드에서 `docker exec <노드> sh -c 'du -sh /var/local-path-provisioner/*'`로 확인합니다.

**기준값 조정 원칙**

- **그대로 진행**: 오탐이 없고 정상 값이 기준값과 충분히 떨어져 있으면 기본값으로 장애 실험을 진행합니다.
- **조정**: 정상 상태의 p95가 기준값에 가깝거나 오탐이 나면, 측정한 분포를 근거로 ConfigMap의 기준값이나 `FIRE_COUNT`를 바꾸고 그 이유를 기록합니다.
- **노드 기준**: kind의 노드 값은 호스트 전체 값이므로 노드 CPU·메모리·RTT 기준은 kind 결과로 바꾸지 않습니다.
- **조회 시간**: 15분 범위 응답이 2초에 가까우면 Collector 조회 시간을 먼저 원인으로 보고 기록합니다.

## 9. 관측 쪽 장애 테스트

관측 구성 요소가 멈췄을 때 이를 대상 서비스 장애로 표시하지 않는지 확인합니다. 테스트마다 시작 전과 끝난 뒤에 모든 서비스·노드가 UP이고 열린 장애가 없는지 확인합니다.

### 9.1 Collector 중단

```sh
kubectl scale -n monitoring deploy/metrics-collector --replicas=0
# 60초 기다린 뒤
kubectl scale -n monitoring deploy/metrics-collector --replicas=1
```

**중단 중**

- **Agent**: 로그에 `report send failed`와 `heartbeat send failed`가 나오고 `queued` 값이 주기마다 늘어납니다. 큐는 120건(약 10분)까지 보관합니다.
- **Detection Engine**: 로그에 `collector query failed`가 나오고 `observation.ok`가 false입니다. 서비스·노드 상태는 직전 값(UP)을 유지하고 새 장애가 열리지 않습니다.
- **Dashboard**: "Detection Engine 관측 실패: Collector 조회 실패: …"와 "메트릭을 가져오지 못함: …" 알림이 뜹니다. 서비스 상태는 UP으로 남고 현재값은 `-`, 그래프는 "데이터 없음"이 됩니다.

**복구 뒤**

- **재전송**: Agent가 쌓아 둔 수집 데이터를 다시 보내 큐가 비고, Heartbeat의 `sendFailures`는 늘었지만 `droppedReports`는 0입니다.
- **화면**: `observation.ok`가 true로 돌아오고 알림이 사라집니다. 중단 구간 그래프가 늦게 도착한 데이터로 채워집니다.
- **오판 없음**: 중단부터 복구까지 새 장애가 열리지 않습니다.

### 9.2 Detection Engine 중단

Dashboard를 열어 둔 상태에서 시작합니다.

```sh
kubectl scale -n monitoring deploy/detection-engine --replicas=0
# 30초 기다린 뒤 Dashboard 재시작도 확인
kubectl rollout restart -n monitoring deploy/dashboard
# 확인을 마치면
kubectl scale -n monitoring deploy/detection-engine --replicas=1
```

- **중단 중**: 화면이 흐려지고 "판정 정보를 가져오지 못함 … 마지막으로 받은 판정 결과를 흐리게 표시합니다." 알림이 뜹니다. 15초가 지나면 "판정이 N초 동안 갱신되지 않음"이 더해집니다. 그래프는 Collector에서 계속 받아 그립니다.
- **Dashboard 재시작 뒤**: 받아 둔 판정이 없어 "판정 정보 없음"이 표시되고, `/healthz`는 200을 유지합니다.
- **복구 뒤**: Detection Engine이 최근 60초(`LOOKBACK`)를 다시 읽어 판정하므로 첫 판정부터 모두 UP이고 흐림과 알림이 사라집니다. 이전 장애 기록이 비는 것은 메모리에만 보관하는 설계대로의 동작입니다.

### 9.3 Agent 재시작과 Agent 부재

**Agent Pod 삭제**

```sh
kubectl get pods -n monitoring -l app.kubernetes.io/name=monitoring-agent -o wide
kubectl delete pod -n monitoring <worker2의 Agent Pod>
```

- **기대 결과**: DaemonSet이 몇 초 안에 새 Pod를 만들어 Heartbeat 공백이 `STALE_AFTER`(20s)보다 짧으므로 장애가 열리지 않습니다. GetState에서 그 노드의 `agentStartedAt`이 새 시각으로 바뀝니다.

**한 노드에서 Agent를 20초 넘게 빼기**

Online Boutique Pod는 그대로 두고 Agent만 worker2에서 뺍니다. DaemonSet 템플릿이 바뀌므로 다른 노드의 Agent도 하나씩 다시 시작하지만, 공백이 짧아 장애로 잡히지 않아야 합니다.

```sh
kubectl patch ds -n monitoring monitoring-agent --type merge -p '{"spec":{"template":{"spec":{"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchExpressions":[{"key":"kubernetes.io/hostname","operator":"NotIn","values":["failure-detector-worker2"]}]}]}}}}}}}'
# 40초 기다린 뒤 원래대로
kubectl patch ds -n monitoring monitoring-agent --type json -p '[{"op":"remove","path":"/spec/template/spec/affinity"}]'
```

- **기대 결과**: worker2의 Heartbeat가 20초 넘게 끊겨 `node_unreachable`이 열립니다. worker2의 Agent가 측정 대상에서 빠져 다른 노드의 측정이 없으므로 UNREACHABLE이 아니라 SUSPECTED(warning)입니다. worker2에만 인스턴스가 있는 서비스는 SUSPECTED로 표시됩니다.
- **원복 뒤**: Heartbeat가 다시 오면 5초 안에 장애가 닫히고, 복구 근거에 "Agent 재시작 (started_at …)"이 남습니다.

## 10. 장애 실험 예행 연습

### 10.1 공통 기록 규칙

모든 시각은 UTC로 적습니다.

- **주입 시각(`injected_at`)**: 주입 명령 바로 앞에서 `date -u +%Y-%m-%dT%H:%M:%SZ`로 남깁니다.
- **해제 시각(`fault_cleared_at`)**: 해제 명령 바로 앞에서 같은 방법으로 남깁니다.
- **위반 시작·탐지·복구 시각(`started_at`, `detected_at`, `recovered_at`)**: Detection Engine 로그의 장애 기록에서 읽습니다.
- **탐지 지연**: `detected_at − injected_at`
- **복구 지연**: `recovered_at − fault_cleared_at`
- **예상 지연(기본값 기준)**: 측정값 규칙은 탐지와 복구 모두 약 10~20초, Heartbeat 규칙은 탐지 약 15~25초, 복구 5초 이내입니다.

장애 기록은 실험마다 아래처럼 저장합니다. `EXP`에는 각 실험의 주입 시각 앞에 붙인 이름(예: `cpu-load`)을 넣습니다.

```sh
EXP=cpu-load
kubectl logs -n monitoring deploy/detection-engine \
  | jq -c 'select(.msg | startswith("incident "))' > "$OUT/$EXP-incidents.jsonl"
jq -r '[.msg, .incident.id, .incident.rule, .incident.target, .incident.severity, .incident.title,
        .incident.started_at, .incident.detected_at, (.incident.recovered_at // "-")] | @tsv' "$OUT/$EXP-incidents.jsonl"
```

- **실험 전 기록**: 대상 Pod가 놓인 노드와 Collector·Detection Engine이 놓인 노드를 적습니다.
- **화면 캡처**: 장애가 열린 화면(자동 갱신을 끄고 판정 근거를 펼친 상태)과 복구 뒤 "최근 복구" 영역을 캡처합니다.
- **다음 실험**: 모든 서비스·노드가 UP으로 돌아와 30초 넘게 안정된 뒤 시작합니다.

### 10.2 서비스 CPU 부하

- **대상**: `frontend`(CPU limit 200m)
- **주입 방법**: Online Boutique 이미지는 바꾸지 않고, 밖에서 요청을 몰아 CPU를 올립니다. 부하 Pod는 판정 대상이 아닌 `default` namespace에 띄웁니다. 동시 요청 16개로 기준을 넘지 못하면 수를 늘립니다.

```sh
date -u +"cpu-load injected_at=%Y-%m-%dT%H:%M:%SZ"
kubectl run cpu-load -n default --image=busybox:1.36 --restart=Never --command -- sh -c \
  'for i in $(seq 1 16); do (while true; do wget -q -O /dev/null http://frontend.boutique.svc.cluster.local/; done) & done; wait'

# 해제
date -u +"cpu-load fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
kubectl delete pod -n default cpu-load
```

- **기대 결과**: `cpu_high`(warning)가 `service:boutique/frontend`에 열리고 서비스가 WARN이 됩니다. 근거는 출처 `cgroup`, 지표 `pod_cpu_limit_percent`, 기준 80, 연속 3회이고, CPU 그래프가 기준선 위로 올라갑니다.
- **복구 조건**: CPU limit 대비 80% 미만이 3회 이어지면 닫힙니다.
- **함께 볼 것**: `frontend`가 부르는 서비스(`productcatalogservice`, `currencyservice` 등)도 기준을 넘는지, `frontend` 응답이 느려져 `latency_high`가 함께 열리는지 기록합니다. 실제 부하 때문에 생긴 것이면 오탐이 아니라 함께 일어난 장애로 적습니다. 부하 Pod 자체도 CPU를 쓰므로 노드 CPU 규칙이 열리면 부하 Pod가 놓인 노드와 함께 기록합니다.

### 10.3 Pod 중지

기본값에서는 약 10~15초보다 짧은 중단을 탐지하지 않습니다. 오탐을 줄이려는 설계이므로 두 경우로 나누어 확인합니다.

**서비스 전체 중지(본 실험)**

```sh
date -u +"stop-all injected_at=%Y-%m-%dT%H:%M:%SZ"
kubectl scale -n boutique deploy/cartservice --replicas=0

# 해제
date -u +"stop-all fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
kubectl scale -n boutique deploy/cartservice --replicas=1
```

- **기대 결과**: Pod가 사라진 뒤 `STALE_AFTER`(20s)가 지나면 `service_unavailable`(critical) "cartservice 실행 중인 인스턴스 없음"이 열리고 서비스가 DOWN이 됩니다. 그 사이 잠시 UNKNOWN이 보일 수 있습니다. 종료가 오래 걸리면 헬스체크 실패로 "cartservice 서비스 중단"이 먼저 열릴 수도 있습니다.
- **복구 조건**: 새 Pod의 헬스체크가 3회 이어서 성공하면 닫힙니다.

**Pod 삭제(재시작 시간에 따른 차이 확인)**

```sh
date -u +"pod-delete injected_at=%Y-%m-%dT%H:%M:%SZ"
kubectl delete pod -n boutique -l app=adservice
```

- **기대 결과**: 시작이 느린 Java 서비스 `adservice`는 새 Pod가 뜨는 동안 실패 샘플이 3회 넘게 쌓여 "adservice 서비스 중단"이 열리고, 기동을 마치면 스스로 닫힙니다. 해제 시각은 새 Pod가 Ready가 된 시각으로 적습니다.
- **짧은 중단**: 빨리 다시 뜨는 Go 서비스(예: `productcatalogservice`)로 같은 명령을 실행해, 15초 안에 돌아와 탐지되지 않는지도 확인합니다. 이 결과는 한계 분석 자료로 남깁니다.

### 10.4 네트워크 지연

5절에서 노드마다 `tc`가 있는지 확인한 뒤 진행합니다.

**서비스 지연**

대상 Pod의 네트워크 namespace에만 지연을 겁니다. 기준(100ms)보다 크고 헬스체크 제한 시간(2s)보다 작은 150ms를 씁니다.

```sh
NODE=$(kubectl get pod -n boutique -l app=productcatalogservice -o jsonpath='{.items[0].spec.nodeName}')
POD_ID=$(docker exec "$NODE" crictl pods --namespace boutique --label app=productcatalogservice --state ready -q)
PID=$(docker exec "$NODE" crictl inspectp "$POD_ID" | jq -r .info.pid)

date -u +"pod-delay injected_at=%Y-%m-%dT%H:%M:%SZ"
docker exec "$NODE" nsenter -t "$PID" -n tc qdisc add dev eth0 root netem delay 150ms

# 해제
date -u +"pod-delay fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
docker exec "$NODE" nsenter -t "$PID" -n tc qdisc del dev eth0 root
```

- **기대 결과**: `latency_high`(warning)가 `service:boutique/productcatalogservice`에 열리고 서비스가 WARN이 됩니다. 근거는 출처 `agent_probe`, 지표 `probe_latency_ms`, 기준 100, 연속 3회이고, 응답 지연 그래프가 150ms 안팎으로 올라갑니다.
- **복구 조건**: 응답 지연이 100ms 미만으로 3회 이어지면 닫힙니다.

**노드 지연**

6절에서 라벨을 붙인 worker2에 지연을 겁니다. Collector, Detection Engine, Dashboard가 없는 노드입니다. 기준(50ms)보다 크면서 Heartbeat와 API 호출은 깨지지 않는 80ms를 씁니다.

```sh
date -u +"node-delay injected_at=%Y-%m-%dT%H:%M:%SZ"
docker exec failure-detector-worker2 tc qdisc add dev eth0 root netem delay 80ms

# 해제
date -u +"node-delay fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
docker exec failure-detector-worker2 tc qdisc del dev eth0 root
```

- **기대 결과**: 다른 두 노드에서 worker2로 가는 경로의 TCP 연결 시간이 3회 이어서 50ms를 넘습니다. 경로마다 따로 열지 않고 `node:failure-detector-worker2`에 `node_network_degraded`(warning) 하나로 묶습니다. 근거는 출처 `node_probe`, 지표 `tcp_latency_ms`, 기준 50, 연속 3회입니다.
- **화면**: worker2 노드 카드와 worker2에 인스턴스가 있는 서비스 카드가 WARN이 되고, 서비스의 상태 이유에 worker2의 네트워크 저하가 적힙니다.
- **중복 없음**: Heartbeat는 계속 오므로 `node_unreachable`은 열리지 않습니다.
- **복구 조건**: worker2와 오가는 모든 경로가 50ms 미만으로 3회 이어지면 닫힙니다.

### 10.5 서비스 간 연결 차단

**현재 구조에서 탐지하는 범위**

- **탐지하는 경우**: Agent는 같은 노드의 Agent Pod에서 대상 Pod로 헬스체크를 보냅니다. 대상 서비스로 들어오는 연결이 막혀 이 헬스체크까지 막히면 "통신 실패"로 탐지합니다.
- **탐지하지 못하는 경우**: "서비스 A → 서비스 B"처럼 호출 한 쌍만 막히면 Agent의 헬스체크는 계속 성공하므로 탐지하지 못합니다. 관련 서비스 표시도 실패한 서비스와 그 노드까지만 합니다. 두 한계는 Detection Engine 문서의 "알려진 한계"에 적혀 있습니다.
- **실험 구성**: 그래서 이 실험은 대상 서비스로 들어오는 연결을 모두 막는 본 실험(수신 차단)과 한 쌍만 막는 한계 확인(한 쌍 차단)으로 나눕니다.

**NetworkPolicy의 동작**

- **노드에서 오는 연결**: NetworkPolicy가 Pod를 고르더라도 그 Pod가 놓인 노드에서 오는 연결은 계속 허용됩니다. 그래서 kubelet의 readiness 확인은 성공해 ready가 true로 남고, Agent의 헬스체크만 시간 초과가 됩니다. 이 조합을 "통신 실패"로 분류합니다.
- **이미 맺어진 연결(확인 필요)**: Calico는 정책을 적용하기 전에 맺어진 연결을 끊지 않을 수 있습니다. Agent는 헬스체크마다 새 연결을 만들므로 바로 막히지만, 서비스끼리 열어 둔 gRPC 연결은 계속 동작할 수 있습니다. 앱 요청이 실제로 실패하는지 호출하는 쪽 로그로 확인하고, 실패하지 않으면 그 사실을 적은 뒤 호출하는 쪽 Deployment를 다시 시작해 새 연결을 맺게 합니다.

**수신 차단: cartservice로 들어오는 연결 차단(본 실험)**

```sh
date -u +"block-cart injected_at=%Y-%m-%dT%H:%M:%SZ"
kubectl apply -f - <<'EOF'
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: block-cart
  namespace: boutique
spec:
  podSelector:
    matchLabels:
      app: cartservice
  policyTypes: [Ingress]   # 허용 규칙이 없으므로 노드에서 오는 연결 말고는 모두 막힙니다
EOF

# 실제 장애 확인
kubectl logs -n boutique deploy/frontend --since=2m | grep -i cart | tail -5

# 해제
date -u +"block-cart fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
kubectl delete networkpolicy -n boutique block-cart
```

- **기대 결과**: Agent의 헬스체크가 3회 이어서 시간 초과이고 ready는 true로 남아 `service_unavailable`(critical) "cartservice 통신 실패"가 열리고 서비스가 DOWN이 됩니다. 근거는 출처 `agent_probe`, 지표 `probe_result`, 연속 3회입니다.
- **화면**: cartservice와 그 노드만 표시되고, cartservice를 부르는 `frontend`와 `checkoutservice`는 관련 서비스로 표시되지 않습니다.
- **복구 조건**: 헬스체크가 3회 이어서 성공하면 닫힙니다.

**한 쌍 차단: checkoutservice → cartservice만 차단(한계 확인)**

`checkoutservice`를 뺀 Online Boutique Pod와 Agent(`monitoring` namespace)의 연결은 허용하고, `checkoutservice`에서 오는 연결만 막습니다.

```sh
date -u +"block-pair injected_at=%Y-%m-%dT%H:%M:%SZ"
kubectl apply -f - <<'EOF'
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: block-checkout-to-cart
  namespace: boutique
spec:
  podSelector:
    matchLabels:
      app: cartservice
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector:          # checkoutservice를 뺀 boutique의 Pod
            matchExpressions:
              - {key: app, operator: NotIn, values: [checkoutservice]}
        - namespaceSelector:    # Agent의 헬스체크
            matchLabels:
              kubernetes.io/metadata.name: monitoring
EOF

# 실제 장애 확인 (주문 요청의 cart 호출 실패)
kubectl logs -n boutique deploy/checkoutservice --since=2m | grep -i cart | tail -5

# 해제
date -u +"block-pair fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
kubectl delete networkpolicy -n boutique block-checkout-to-cart
```

- **기대 결과**: 주문 요청은 실패하지만 Agent의 cartservice 헬스체크와 checkoutservice 자신의 헬스체크는 모두 성공하므로 장애가 열리지 않습니다(미탐).
- **기록**: 실제 장애가 있었다는 근거로 checkoutservice 로그의 cart 호출 오류와, 같은 시간 Dashboard가 모두 UP인 화면을 함께 남깁니다. 호출하는 쪽을 다시 시작했다면 그 재시작으로 생긴 변화는 차단과 구분해 적습니다.

## 11. 노드 장애 사전 점검

선택 단계입니다. 노드 장애 실험은 다중 VM에서 하고, kind에서는 `node_unreachable` 판정과 영향 서비스 표시가 동작하는지만 봅니다.

- **대상**: 6절에서 라벨을 붙인 worker2입니다. Agent 말고 모니터링 구성 요소가 없는지 `kubectl get pods -n monitoring -o wide`로 확인합니다.
- **주입 방법**: 노드 컨테이너에서 나가는 패킷을 모두 버려 노드를 네트워크에서 떼어 냅니다.

```sh
date -u +"node-isolate injected_at=%Y-%m-%dT%H:%M:%SZ"
docker exec failure-detector-worker2 tc qdisc add dev eth0 root netem loss 100%

# 해제 (2분 안에)
date -u +"node-isolate fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
docker exec failure-detector-worker2 tc qdisc del dev eth0 root
```

- **기대 결과**: worker2의 Heartbeat가 `STALE_AFTER`(20s)를 넘겨 `node_unreachable`이 열립니다. 다른 두 노드에서 worker2로 보낸 TCP 측정이 모두 실패하므로 UNREACHABLE(critical)입니다. worker2에만 인스턴스가 있는 서비스는 SUSPECTED이고, 장애는 노드에 하나만 열립니다. `node_network_degraded`가 따로 열리지 않습니다.
- **복구 조건**: Heartbeat가 다시 오면 다음 판정(5초 안)에 닫힙니다.
- **시간 제한**: Kubernetes는 약 40~50초 뒤 노드를 NotReady로 바꾸고 5분 뒤 Pod를 내보내기 시작하므로 2분 안에 해제합니다.
- **kind의 한계**: 노드가 같은 호스트 커널을 쓰므로 실제 VM 정지와 다릅니다. `docker pause`는 프로세스만 멈추고 커널은 TCP 연결을 계속 받아 주므로, TCP 측정이 성공해 SUSPECTED로 보일 수 있습니다. 여기서 얻은 수치는 참고용이며 실험 결과로는 다중 VM에서 잰 값을 씁니다.

## 12. 기록 방법

- **보관 위치**: 원본 로그, 조회 결과, 캡처는 `$OUT`에 둡니다. 정리한 결과만 문서로 옮깁니다.
- **실험별 기록 묶음**:
  - **환경**: 노드 목록, Collector·Detection Engine 위치, 대상 Pod 위치, ConfigMap 설정값
  - **시각과 지연**: 주입·위반 시작·탐지·해제·복구 시각, 탐지 지연, 복구 지연
  - **증빙**: 주입·해제 명령 전문, 장애 로그(JSON), 필요하면 Collector 조회 결과
  - **분석**: 오탐·미탐 여부, 예상 지연과의 차이, 드러난 한계
- **화면 캡처**(1920×1080, 결과용 캡처는 다중 VM에서 다시 찍습니다):
  - 정상 상태 전체 화면
  - 실험마다 장애가 열린 화면과 판정 근거를 펼친 화면
  - 복구 뒤 "최근 복구" 영역
  - 관측 실패 화면(Collector 중단, Detection Engine 중단)
- **비밀값**: 로그나 `kubectl describe` 출력을 저장할 때 토큰이나 키가 섞이지 않았는지 확인합니다.

## 13. 문제가 생겼을 때

1. **기록**: 실패한 단계, 명령, 관련 로그, Collector 조회와 GetState 출력을 `$OUT`에 남기고, 코드 문제인지 배포 설정 문제인지 나눕니다.
2. **코드 문제**: 문제를 재현하는 단위 테스트를 먼저 쓰고 실패하는지 확인한 뒤 코드를 고칩니다. 그다음 저장소 루트에서 아래 검사를 차례로 통과시킵니다. `.proto`를 바꿨으면 코드도 다시 생성합니다.

   ```sh
   gofmt -l .
   go vet ./...
   golangci-lint run ./...
   go test -count=1 ./...
   ```

3. **배포 설정 문제**: `deploy/` 매니페스트의 권한, 환경 변수, 마운트, probe 설정을 고칩니다. 구성 요소 문서의 "배포 구성"과 달라지면 문서도 함께 고칩니다.
4. **다시 배포**: 6절의 "직접 빌드할 때"대로 이미지를 다시 빌드해 넣고 `kubectl rollout restart`로 바꾼 뒤, 실패한 단계의 통과 기준부터 다시 확인합니다.
