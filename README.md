# 분산 시스템 모니터링 및 장애 탐지 프레임워크

단국대학교 2026학년도 2학기 분산처리 수업의 과제 프로젝트입니다. 수업 내용을 복습하고, 실제 분산 환경에서 동작하는 모니터링 시스템을 직접 구성해 보는 것을 목표로 합니다.

## 과제 개요

- **Kubernetes 환경**에서 동작하는 독립적인 모니터링 및 장애 탐지 프레임워크 구현
- 노드별 **Monitoring Agent**의 시스템·컨테이너 리소스, 서비스 상태, 통신 성능 수집
- 중앙 **Metrics Collector**와 **Detection Engine**의 데이터 관리 및 장애 탐지
- **Web UI 대시보드**를 통한 전체 서비스 상태, 핵심 메트릭, 장애 이벤트의 단일 화면 확인

## 시스템 구성

```text
기존 마이크로서비스 애플리케이션 (최소 10개 서비스, Kubernetes)
    ↓
Monitoring Agent (DaemonSet)
    ↓ Metrics · Health · RTT / Timeout · Heartbeats
Metrics Collector (수신 · 정규화 · 저장 · 조회 · 보존)
    ↓
Detection Engine (리소스 이상 · 서비스 장애 · 통신 저하 · 장애 이력)
    ↓
Web UI 대시보드 (서비스 상태 · 리소스/통신 차트 · 장애 패널)
```

## 구현 목표

### 개발

- 노드별 `Metrics · Health · RTT/Timeout · Heartbeat`를 측정하는 Monitoring Agent
- 여러 Agent에서 전달받은 데이터를 통합·저장하는 Metrics Collector
- 수집된 데이터를 분석해 장애를 탐지하고 근거를 기록하는 Detection Engine
- Detection Engine의 결과와 핵심 메트릭을 보여 주는 Web UI 대시보드

### 분석

- 정상 상태와 5가지 장애(CPU 과부하, 컨테이너/Pod 또는 프로세스 중지, `tc netem delay` 네트워크 지연, 서비스 간 연결 차단, 노드 중지 또는 격리)를 재현합니다.
- 실험마다 장애 주입·탐지·복구 시점과 오탐 여부를 기록합니다.
- 탐지 지연, 오탐·미탐, 한계를 분석합니다.
- 원인을 단정할 수 없는 경우 `Unreachable` 또는 `Suspected` 상태로 표현합니다.

## 구현 요구사항

### Monitoring Agent

- Kubernetes **DaemonSet**으로 노드별로 배포합니다.
- 노드와 컨테이너/Pod의 **CPU·메모리·네트워크 I/O**를 수집합니다.
- **서비스 상태**와 **Heartbeat**를 수집합니다.
- **TCP/HTTP Probe** 지연 또는 RTT, Timeout 등 통신 품질을 측정합니다.

### Metrics Collector

- 여러 Agent의 데이터를 수신하고 정규화합니다.
- 노드·서비스를 식별하고 **타임스탬프 기반으로 저장·조회**합니다.

### Detection Engine

- **리소스 과부하, 서비스 중단, 통신 지연·실패**를 탐지합니다.
- 임계값·규칙에 따라 판정하고 상태 전이와 **중복 억제**를 처리합니다.
- 장애/복구 이벤트와 **판정 근거**를 기록합니다.

### Web UI 대시보드

- 전체 상태 요약과 서비스별 `UP / WARN / DOWN` 상태를 표시합니다.
- 주요 리소스·통신 지표의 최근 추이(핵심 시계열)를 보여 줍니다.
- 현재 및 최근 장애 목록과 발생/복구 시각, 심각도, 판정 근거를 표시합니다.
- 자동으로 갱신되며, 상태 색상을 일관되게 쓰고, 스크롤 없이 한 화면에서 핵심 정보를 확인할 수 있게 구성합니다.

## 실행 방법

### 준비

- **Kubernetes 클러스터**: 노드가 cgroup v2(리눅스의 자원 사용량 관리 기능)와 containerd(컨테이너 실행 프로그램)를 쓰는 클러스터에서 확인했습니다. 로컬에서는 kind(Docker 컨테이너를 노드로 쓰는 도구)로 만들 수 있습니다.
- **도구**: kubectl(Kubernetes 명령줄 도구)이 필요합니다. 로컬에서 kind로 클러스터를 만들 때는 Docker와 kind도 필요합니다. 이미지를 직접 빌드할 때는 Docker, 단위 테스트를 돌릴 때는 Go 1.27.3 이상이 필요합니다.
- **이미지**: 네 구성 요소의 Docker 이미지(`linux/amd64`)는 GitHub 컨테이너 레지스트리(`ghcr.io`, 이미지를 올리고 내려받는 저장 서버)에 있습니다. 클러스터 노드가 직접 내려받으므로 노드에서 외부 인터넷에 접속할 수 있어야 합니다.

### 1. 클러스터 만들기 (kind)

kind를 쓰지 않고 이미 만든 클러스터가 있으면 이 단계를 건너뜁니다.

kind 클러스터를 만들고 Calico(클러스터 네트워크를 담당하는 플러그인)를 설치합니다. 마지막 명령은 Calico의 Pod(Kubernetes가 컨테이너를 실행하는 기본 단위)가 준비될 때까지 최대 5분 기다립니다.

```sh
# 설정 파일대로 클러스터 만들기
kind create cluster --config deploy/kind/cluster.yaml

# Calico 설치
kubectl apply -f https://raw.githubusercontent.com/projectcalico/calico/v3.33.1/manifests/calico.yaml

# Calico가 준비될 때까지 기다리기
kubectl wait -n kube-system --for=condition=ready pod -l k8s-app=calico-node --timeout=5m
```

학교 클라우드(DKU Cloud, Apache CloudStack)에서 클러스터를 만든 방법과 kind와 달라지는 설정은 [학교 클라우드 테스트 계획](docs/tests/cloudstack-test.md)에 정리했습니다.

### 2. 대상 앱 배포 (Online Boutique)

모니터링할 대상 앱을 `boutique` 네임스페이스(클러스터 안에서 리소스를 나누어 담는 공간)에 배포합니다. 공식 매니페스트(Kubernetes에 무엇을 띄울지 적은 파일)를 수정하지 않고 그대로 씁니다.

```sh
# 네임스페이스 만들기
kubectl create namespace boutique

# 대상 앱 배포
kubectl apply -n boutique -f https://raw.githubusercontent.com/GoogleCloudPlatform/microservices-demo/v0.10.7/release/kubernetes-manifests.yaml

# 모든 서비스가 사용 가능해질 때까지 최대 10분 기다리기
kubectl wait -n boutique --for=condition=available deploy --all --timeout=10m
```

### 3. 모니터링 배포

노드 장애 실험에 쓸 노드가 있으면 먼저 라벨(리소스에 붙이는 이름표)을 붙입니다. 그러면 Collector·Detection Engine·Dashboard가 그 노드에 놓이지 않습니다. 그런 노드가 없으면 건너뜁니다.

```sh
kubectl label node <노드 이름> failure-detector/node-fault-target=true
```

`deploy/k8s/` 폴더의 매니페스트를 모두 적용해 네 구성 요소를 배포합니다. 매니페스트에 레지스트리의 이미지 이름이 적혀 있어 따로 빌드하지 않아도 됩니다.

```sh
kubectl apply -f deploy/k8s/
```

`rollout status`(배포가 끝날 때까지 진행 상태를 보여 주는 명령)로 구성 요소가 하나씩 준비되는지 확인합니다.

```sh
# Monitoring Agent
kubectl rollout status -n monitoring ds/monitoring-agent

# Metrics Collector
kubectl rollout status -n monitoring deploy/metrics-collector

# Detection Engine
kubectl rollout status -n monitoring deploy/detection-engine

# Dashboard
kubectl rollout status -n monitoring deploy/dashboard
```

- **Agent**: DaemonSet(노드마다 Pod를 하나씩 띄우는 배포 방식)으로 control-plane(클러스터를 관리하는 노드)을 포함한 모든 노드에 하나씩 뜹니다.
- **Collector 저장소**: PVC(저장 공간을 요청하는 리소스) `collector-data`(2Gi)를 씁니다. 기본 저장소 클래스(저장 공간을 자동으로 만들어 주는 설정)가 없는 클러스터는 `local` PV(노드의 디스크를 쓰는 저장 공간)를 먼저 만듭니다([Metrics Collector 문서](docs/components/metrics-collector.md) 7절).
- **설정**: 판정 기준값, 연속 횟수, 주기 같은 설정은 `deploy/k8s/`의 ConfigMap(설정값을 담는 리소스)에서 바꿉니다. 항목은 구성 요소별 문서의 7절에 있습니다.

### 4. 화면 열기

port-forward(클러스터 안의 서비스를 내 PC의 포트로 연결하는 기능)로 Dashboard를 8080 포트에 연결합니다. 이 명령이 실행되는 동안에만 접속할 수 있습니다.

```sh
kubectl port-forward -n monitoring svc/dashboard 8080:8080
```

브라우저에서 `http://127.0.0.1:8080/`을 엽니다. 1440×900 이상의 화면에서 스크롤 없이 보이도록 만들었습니다.

### 직접 빌드할 때 (선택)

코드를 고쳤거나 레지스트리에서 이미지를 받을 수 없을 때만 따릅니다. 레지스트리 이미지를 그대로 쓰면 건너뜁니다.

#### 이미지 빌드

`Dockerfile`은 하나이고, `--target`은 그 안에서 어떤 구성 요소의 이미지를 만들지 고르는 옵션입니다. 아래처럼 매니페스트(`deploy/k8s/`)에 적힌 이름과 태그로 만들면 매니페스트를 고치지 않아도 됩니다.

저장소 루트에서 한 줄씩 실행합니다. `-t`는 이미지 이름과 태그를 정하는 옵션이고, 마지막의 `.`은 현재 폴더를 뜻합니다.

```sh
# Monitoring Agent 이미지
docker build --target agent -t ghcr.io/yubinmoon/failure-detector/agent:v1.0 .

# Metrics Collector 이미지
docker build --target collector -t ghcr.io/yubinmoon/failure-detector/collector:v1.0 .

# Detection Engine 이미지
docker build --target detector -t ghcr.io/yubinmoon/failure-detector/detector:v1.0 .

# Dashboard 이미지
docker build --target dashboard -t ghcr.io/yubinmoon/failure-detector/dashboard:v1.0 .
```

만든 이미지는 클러스터의 모든 노드에 직접 넣습니다. 노드에 같은 이름의 이미지가 있으면 그것을 쓰고, 없으면 레지스트리에서 내려받습니다. 클러스터 종류에 맞는 방법 하나를 따릅니다.

#### kind

만든 이미지 4개를 `failure-detector`라는 이름의 kind 클러스터 노드에 하나씩 넣습니다.

```sh
kind load docker-image --name failure-detector ghcr.io/yubinmoon/failure-detector/agent:v1.0
kind load docker-image --name failure-detector ghcr.io/yubinmoon/failure-detector/collector:v1.0
kind load docker-image --name failure-detector ghcr.io/yubinmoon/failure-detector/detector:v1.0
kind load docker-image --name failure-detector ghcr.io/yubinmoon/failure-detector/dashboard:v1.0
```

#### 그 밖의 클러스터

아래는 Agent 이미지를 노드 하나에 넣는 예시입니다. 먼저 이미지를 만든 PC에서 이미지를 파일로 저장하고 노드에 복사한 뒤, 노드에 접속합니다.

```sh
# 이미지를 파일로 저장
docker save -o agent.tar ghcr.io/yubinmoon/failure-detector/agent:v1.0

# 파일을 노드의 홈 디렉터리에 복사
scp agent.tar <사용자>@<노드 주소>:

# 노드에 접속
ssh <사용자>@<노드 주소>
```

접속한 노드 안에서 파일을 containerd에 넣습니다.

```sh
sudo ctr -n k8s.io images import agent.tar
```

나머지 이미지 3개도 같은 방법으로 넣고, 모든 노드에 반복합니다.

#### 이미 배포한 경우

모니터링을 이미 배포했다면 Pod를 다시 만들어야 새로 넣은 이미지를 씁니다.

```sh
# Monitoring Agent
kubectl rollout restart -n monitoring ds/monitoring-agent

# Metrics Collector
kubectl rollout restart -n monitoring deploy/metrics-collector

# Detection Engine
kubectl rollout restart -n monitoring deploy/detection-engine

# Dashboard
kubectl rollout restart -n monitoring deploy/dashboard
```

### 단위 테스트

저장소의 모든 Go 테스트를 실행합니다.

```sh
go test ./...
```

### 저장소 구성

- **`cmd/`**: 네 구성 요소의 진입점(`agent`, `collector`, `detector`, `dashboard`)
- **`internal/`**: 수집, 저장, 판정, 화면 로직
- **`proto/`**: 구성 요소 사이 gRPC 메시지 정의
- **`deploy/`**: Kubernetes 매니페스트(`k8s/`), kind 클러스터 설정(`kind/`), 학교 클라우드 클러스터 Terraform 설정과 Collector용 `local` PV(`cloudstack/`)
- **`docs/`**: 구성 요소별 설계와 테스트 문서
