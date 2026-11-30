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

- Kubernetes 클러스터: 노드가 cgroup v2와 containerd를 쓰는 클러스터에서 확인했습니다. 로컬에서는 kind로 만들 수 있습니다.
- 도구: Docker, kubectl. 직접 빌드하거나 단위 테스트를 돌리려면 Go 1.27 이상이 필요합니다.

### 1. 이미지 빌드

`Dockerfile` 하나에서 `--target`으로 구성 요소를 고릅니다. 매니페스트(`deploy/k8s/`)는 아래 이름과 태그를 씁니다.

```sh
for c in agent collector detector dashboard; do
  docker build --target "$c" -t "failure-detector/$c:kind-dev" .
done
```

이미지를 레지스트리에 올리지 않으므로 클러스터 노드에 직접 넣습니다.

- kind: `kind load docker-image --name failure-detector failure-detector/agent:kind-dev failure-detector/collector:kind-dev failure-detector/detector:kind-dev failure-detector/dashboard:kind-dev`
- 그 밖의 클러스터: `docker save`로 만든 파일을 각 노드에 복사해 `sudo ctr -n k8s.io images import <파일>`로 넣습니다.

### 2. 클러스터 만들기 (kind)

```sh
kind create cluster --config deploy/kind/cluster.yaml
kubectl apply -f https://raw.githubusercontent.com/projectcalico/calico/v3.33.1/manifests/calico.yaml
kubectl wait -n kube-system --for=condition=ready pod -l k8s-app=calico-node --timeout=5m
```

학교 클라우드(DKU Cloud, Apache CloudStack)에서 클러스터를 만든 방법과 kind와 달라지는 설정은 [학교 클라우드 테스트 계획](docs/tests/cloudstack-test.md)에 정리했습니다.

### 3. 대상 앱 배포 (Online Boutique)

공식 매니페스트를 수정하지 않고 그대로 씁니다.

```sh
kubectl create namespace boutique
kubectl apply -n boutique -f https://raw.githubusercontent.com/GoogleCloudPlatform/microservices-demo/v0.10.7/release/kubernetes-manifests.yaml
kubectl wait -n boutique --for=condition=available deploy --all --timeout=10m
```

### 4. 모니터링 배포

```sh
# 노드 장애 실험에 쓸 노드가 있으면 먼저 라벨을 붙입니다.
# Collector·Detection Engine·Dashboard가 그 노드에 놓이지 않습니다.
kubectl label node <노드 이름> failure-detector/node-fault-target=true

kubectl apply -f deploy/k8s/
kubectl rollout status -n monitoring ds/monitoring-agent
kubectl rollout status -n monitoring deploy/metrics-collector
kubectl rollout status -n monitoring deploy/detection-engine
kubectl rollout status -n monitoring deploy/dashboard
```

- **Agent**: DaemonSet으로 control-plane을 포함한 모든 노드에 하나씩 뜹니다.
- **Collector 저장소**: PVC `collector-data`(2Gi)를 씁니다. 기본 저장소 클래스가 없는 클러스터는 `local` PV를 먼저 만듭니다([Metrics Collector 문서](docs/components/metrics-collector.md) 7절).
- **설정**: 판정 기준값, 연속 횟수, 주기 같은 설정은 `deploy/k8s/`의 ConfigMap에서 바꿉니다. 항목은 구성 요소별 문서의 7절에 있습니다.

### 5. 화면 열기

```sh
kubectl port-forward -n monitoring svc/dashboard 8080:8080
```

브라우저에서 `http://127.0.0.1:8080/`을 엽니다. 1440×900 이상의 화면에서 스크롤 없이 보이도록 만들었습니다.

### 단위 테스트

```sh
go test ./...
```

### 저장소 구성

- **`cmd/`**: 네 구성 요소의 진입점(`agent`, `collector`, `detector`, `dashboard`)
- **`internal/`**: 수집, 저장, 판정, 화면 로직
- **`proto/`**: 구성 요소 사이 gRPC 메시지 정의
- **`deploy/`**: Kubernetes 매니페스트(`k8s/`)와 kind 클러스터 설정(`kind/`)
- **`docs/`**: 구성 요소별 설계와 테스트 문서
