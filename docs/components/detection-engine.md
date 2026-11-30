# Detection Engine

> 상태: **구현**. 단위 테스트를 통과했고, kind와 학교 클라우드 클러스터에서 확인했습니다.
Detection Engine은 클러스터에 **하나만** 배포됩니다. 판정 주기마다 Metrics Collector에서 최근 관측값을 조회하고, 규칙에 따라 리소스 과부하, 서비스 중단, 통신 지연·실패, 노드 연락 두절을 판정합니다. 판정 결과(서비스·노드 상태, 장애 기록과 판정 근거)는 Dashboard가 gRPC로 가져갑니다. Detection Engine은 직접 측정하지 않고, 원본 관측값도 저장하지 않습니다.

## 목차

1. [역할과 범위](#1-역할과-범위)
2. [코드 구성](#2-코드-구성)
3. [판정 방식](#3-판정-방식)
4. [탐지 규칙](#4-탐지-규칙)
5. [상태와 장애 기록](#5-상태와-장애-기록)
6. [Dashboard에 주는 데이터](#6-dashboard에-주는-데이터)
7. [설정과 배포 구성](#7-설정과-배포-구성)
8. [구현 순서와 테스트](#8-구현-순서와-테스트)
9. [알려진 한계](#9-알려진-한계)

## 1. 역할과 범위

Detection Engine은 다음 경로로 데이터를 주고받습니다.

- **Collector → Detection Engine**: 판정 주기(기본 5s)마다 최근 구간(기본 60s)의 관측값을 gRPC `Query`로 가져옵니다.
- **Detection Engine 내부**: 가져온 행을 대상(서비스, 노드, 노드 사이 경로)별 샘플로 정리한 뒤, 규칙으로 상태를 정하고 장애를 열거나 닫습니다.
- **Detection Engine → Dashboard**: 현재 상태와 장애 기록을 gRPC `GetState`로 제공합니다. CPU·메모리·지연 같은 메트릭은 Dashboard가 Collector에서 직접 조회합니다.
- **Detection Engine → 로그**: 장애가 열리거나 바뀌거나 닫힐 때마다 근거를 담은 로그를 한 줄씩 남깁니다.

Detection Engine이 하는 일은 리소스 이상(Resource Anomaly), 서비스 장애(Service Failure), 통신 저하(Communication Degradation) 판정과 장애 이력(Incident History) 관리입니다.

Detection Engine이 하지 않는 일은 다음과 같습니다.

- **측정**: Probe나 리소스 수집을 하지 않습니다. 판정에 쓰는 값은 모두 Agent가 측정해 Collector에 저장한 값입니다.
- **원본 저장**: 관측값을 따로 저장하지 않고, 판정 주기마다 Collector에 다시 조회합니다.
- **Kubernetes API 조회**: Kubernetes API를 직접 부르지 않습니다. 판정에 필요한 Kubernetes 정보(phase, ready)는 Agent가 수집 데이터에 담아 보낸 값을 씁니다. 데이터 경로를 Agent → Collector → Detection Engine 하나로 유지하기 위해서입니다.
- **화면과 메트릭 제공**: 화면과 메트릭 그래프는 Dashboard가 맡고, Detection Engine은 판정 결과만 만듭니다.

## 2. 코드 구성

Detection Engine은 Go로 작성한 프로그램 하나이며, Agent·Collector와 같은 Go 모듈에서 빌드합니다. Collector 조회에는 이미 있는 `proto/detection/collector.proto`의 gRPC 클라이언트를 그대로 쓰고, Dashboard에 결과를 주는 계약은 같은 디렉터리의 `detector.proto`에 정의합니다.

### 패키지

- **`cmd/detector`**: 진입점입니다. `main.go`는 설정을 읽고, Collector에 연결하고, 판정 루프와 gRPC 서버를 돌리고, 종료를 처리합니다. `grpc.go`는 `GetState` 호출을 받아 판정 결과를 protobuf 메시지로 바꿔 돌려줍니다. 변환을 여기에 두어 `internal/detect`가 Dashboard 응답 형식에 묶이지 않게 합니다.
- **`internal/config`**: `detector.go`에서 환경 변수를 읽고 검증합니다(7절).
- **`internal/detect`**: 판정 로직입니다. Collector 조회 응답과 현재 시각을 받아 상태와 장애 기록을 만듭니다. 네트워크와 시계에 기대지 않으므로, 테스트에서 조회 응답과 시각을 직접 만들어 넣을 수 있습니다.
  - `sample.go`: 조회 응답을 대상별 샘플 목록으로 정리합니다(3절).
  - `rule.go`: 탐지 규칙입니다(4절).
  - `status.go`: 서비스·노드 상태를 정합니다(5절).
  - `incident.go`: 장애 기록, 중복 억제, 복구를 맡습니다(5절).
  - `engine.go`: 한 판정 주기를 차례로 실행하고 결과를 보관합니다.

### 시작과 종료

1. 설정을 읽고 검증합니다. 잘못된 값이 있으면 바로 종료합니다.
2. Collector gRPC 연결을 만듭니다. 연결은 첫 호출 때 맺어지므로 Collector가 아직 없어도 시작할 수 있습니다. 연결이 끊기면 1초 간격부터 시작해 최대 5초 간격으로 다시 시도하므로, Collector가 돌아오면 판정 주기 하나 안팎에서 다시 붙습니다.
3. gRPC 서버를 열고 `Detector` 서비스와 gRPC 표준 health 서비스를 등록합니다.
4. 판정 루프를 시작합니다. 시작하자마자 한 번 판정하고, 그 뒤로 판정 주기마다 반복합니다.
5. 종료 신호를 받으면 health를 `NOT_SERVING`으로 바꾸고, 지금 하던 판정을 마친 뒤 루프를 멈춥니다. 그다음 gRPC 서버를 닫고(최대 5초 대기), Collector 연결을 닫습니다.

판정 루프는 주기마다 결과(그 시점의 상태와 장애 기록)를 새로 만들어 통째로 교체하고, `GetState` 처리는 잠금(`sync.Mutex`)을 잡고 마지막 결과를 읽습니다. 한 번 만든 결과는 고치지 않으므로, 잠금은 결과를 교체하고 읽는 순간에만 필요합니다.

### 한 판정 주기

1. 현재 시각(`now`)을 정하고, Collector에 `from = now − LOOKBACK`, `to` 없이 조회합니다(제한 시간 `QUERY_TIMEOUT`).
2. 조회가 실패하면 이번 판정을 건너뛰고 상태와 장애를 바꾸지 않습니다(5절 "관측 실패").
3. 응답을 대상별 샘플로 정리합니다.
4. Heartbeat로 노드 연락 상태를 먼저 정합니다. 연락이 끊긴 노드의 Pod는 이후 단계에서 관측 불가로 다룹니다.
5. 규칙을 평가해 대상마다 발생, 복구, 유지 중 하나로 정합니다.
6. 장애 기록을 갱신합니다. 새 장애를 열고, 열린 장애의 근거를 갱신하고, 복구된 장애를 닫습니다.
7. 서비스·노드 상태와 요약을 만든 뒤 결과를 교체합니다.

## 3. 판정 방식

### 매 주기 다시 읽기

판정 주기마다 최근 구간(`LOOKBACK`, 기본 60s)을 통째로 다시 조회합니다. 지난 조회 이후의 새 행만 가져오지 않는 이유는 다음과 같습니다.

- **늦게 온 데이터**: Collector는 늦게 도착한 수집 데이터도 관측 시각 위치에 저장합니다. 새 행만 가져오면 이미 지나간 구간에 끼어든 데이터를 놓치지만, 구간을 다시 읽으면 다음 판정에 들어갑니다.
- **연속 횟수를 따로 들고 있지 않음**: "최근 N개 샘플"을 매번 데이터에서 다시 셉니다. 그래서 대상마다 횟수를 보관하지 않아도 되고, Detection Engine이 다시 시작해도 횟수가 0으로 돌아가지 않습니다.
- **조회량**: 노드 4개, Pod 30개 정도면 60초 구간은 약 1,500행으로, gRPC 응답 한도(4MiB)보다 훨씬 작습니다.

### 샘플

Agent 수집 데이터 1건(한 노드, 한 관측 시각)은 그 노드에 있는 대상마다 샘플 1개가 됩니다.

- **Pod 샘플**: 같은 수집 데이터의 `pods`, `containers`, `probes` 행을 (`node`, `observed_at`, Pod)로 묶습니다. phase, ready, 헬스체크 결과와 지연, Pod CPU 사용률(limit 대비 %)을 담습니다.
  - **Pod CPU 사용률**: CPU limit이 있는 컨테이너마다 `cpu_millicores ÷ cpu_limit_millicores × 100`을 구하고 가장 높은 값을 씁니다. limit은 컨테이너마다 걸리므로, 한 컨테이너가 limit에 닿으면 같은 Pod의 다른 컨테이너가 한가해도 그 컨테이너는 느려지기 때문입니다.
  - **limit이 없는 컨테이너**: 비율을 낼 수 없으므로 뺍니다. limit 값이 0 이하여도 같습니다.
  - **비우는 경우**: limit이 있는 컨테이너 중 하나라도 CPU 값이 비어 있거나, limit이 있는 컨테이너가 없으면 Pod CPU 사용률을 비웁니다. 일부 컨테이너만 보고 정한 값은 실제보다 작을 수 있기 때문입니다.
- **노드 샘플**: `reports` 행의 CPU 사용률과 메모리 사용률입니다.
- **노드 사이 경로 샘플**: `node_probes` 행의 TCP 결과와 연결 시간입니다(출발 노드 → 대상 노드).
- **Heartbeat**: 샘플로 세지 않고, 노드별 마지막 수신 시각(`received_at`)과 Agent 시작 시각(`started_at`)만 씁니다.

### 식별자와 판정 대상

- **Pod**: `<namespace>/<pod>`입니다. Agent 수집 데이터의 표기와 같습니다.
- **서비스**: `<namespace>/<service>`입니다. 서비스 이름은 Agent 수집 데이터의 `service` 값을 그대로 쓰고, 다른 namespace의 같은 이름 서비스가 섞이지 않게 namespace를 붙입니다. 화면에는 서비스 이름만 보여 줍니다.
- **장애 대상**: 장애 기록의 `target`은 `service:<namespace>/<service>`, `node:<노드>`, `path:<출발 노드>-><대상 노드>` 중 하나입니다.
- **판정 대상 namespace**: `TARGET_NAMESPACES`에 적은 namespace의 Pod만 서비스로 판정합니다. 비우면 모든 namespace를 판정합니다. `kube-system` 같은 시스템 Pod를 서비스 목록에서 빼기 위한 설정이며, 노드 판정에는 영향을 주지 않습니다.

### 발생과 복구

측정값 규칙은 모두 같은 틀로 판정합니다.

- **발생**: 대상의 최근 N개 샘플(`FIRE_COUNT`, 기본 3)이 모두 조건을 위반하면 장애를 엽니다.
- **복구**: 열린 장애의 대상이 최근 M개 샘플(`RECOVER_COUNT`, 기본 3)에서 모두 정상이면 장애를 닫습니다.
- **유지**: 위반과 정상이 섞여 있으면 아무것도 바꾸지 않습니다. 열린 장애는 열린 채로, 정상은 정상으로 둡니다. 값이 기준 근처에서 오르내려도 장애가 열렸다 닫히기를 반복하지 않게 하기 위해서입니다.
- **값이 없는 샘플**: 값이 비어 있는 샘플(`first_sample`, `cgroup_not_found` 등)은 위반으로도 정상으로도 세지 않고 건너뜁니다. 누락을 0이나 정상으로 보지 않기 위해서입니다.
- **오래된 샘플**: 값이 있는 가장 최근 샘플이 `STALE_AFTER`(기본 20s)보다 오래되었으면 그 대상은 관측 불가로 보고 판정을 보류합니다. 새 장애를 열지도, 열린 장애를 닫지도 않습니다.

Heartbeat 규칙만 샘플 개수 대신 시간(`STALE_AFTER`)으로 판정합니다. Heartbeat가 끊기면 셀 샘플 자체가 없기 때문입니다.

### 예상 탐지 지연

기본값(Agent 수집 주기 5s, 판정 주기 5s, N = M = 3)으로 계산한 값입니다. 실제 지연은 장애 실험에서 측정합니다.

- **측정값 규칙**: 장애가 시작된 뒤 위반 샘플 3개가 쌓이기까지 10~15초, 마지막 샘플이 다음 판정에 들어가기까지 최대 5초가 더 걸립니다. 따라서 약 10~20초입니다.
- **Heartbeat 규칙**: 마지막 Heartbeat는 장애 직전 0~5초 사이에 도착했으므로, `STALE_AFTER`(20s)를 넘기까지 15~20초가 걸립니다. 판정 주기까지 더하면 약 15~25초입니다.
- **복구**: 측정값 규칙은 정상 샘플 M개로 같은 방식으로 계산합니다(약 10~20초). Heartbeat 규칙은 Heartbeat가 다시 도착한 뒤 다음 판정에서 닫으므로 최대 5초입니다.

## 4. 탐지 규칙

기준값은 모두 설정값이며(7절), 기본값은 초기값입니다. 정상 상태의 측정값을 확인한 뒤 조정합니다.

### 4.1 리소스 과부하

CPU 부하 실험에 대응합니다.

- **`cpu_high` (서비스)**: Pod CPU 사용률(limit 대비 %, 3절 "샘플")이 `POD_CPU_HIGH_PERCENT`(기본 80%) 이상입니다.
- **`cpu_high` (노드)**: 노드 CPU 사용률이 `NODE_CPU_HIGH_PERCENT`(기본 90%) 이상입니다.
- **`memory_high` (노드)**: 노드 메모리 사용률이 `NODE_MEMORY_HIGH_PERCENT`(기본 90%) 이상입니다.
- **서비스 단위 장애**: Pod CPU 규칙은 Pod가 아니라 서비스 단위로 장애를 엽니다. 서비스의 인스턴스 중 하나라도 발생 조건을 만족하면 열고, 지금 수집 데이터에 나오는 모든 인스턴스가 복구 조건을 만족하면 닫습니다. 근거에는 해당 Pod와 노드를 적습니다. Pod 단위로 열면 Pod가 다시 만들어질 때 이름이 바뀌어, 옛 Pod의 장애를 닫을 근거가 사라지기 때문입니다.
- **Pod CPU 기준값**: Online Boutique(v0.10.7) 매니페스트는 컨테이너마다 CPU limit을 두지만 값은 서비스마다 다릅니다(대부분 200m, adservice·cartservice 300m, redis-cart 125m). limit 대비 비율로 판정하면 서비스마다 기준을 따로 두지 않아도 됩니다. 부하를 걸어도 사용량은 limit을 넘지 못해 100% 가까이에서 멈추므로, 기준값은 100%보다 낮고 정상 사용률보다 높아야 합니다. 기본값 80%는 초기값이며 정상 상태 측정값을 보고 조정합니다.
- **심각도**: warning입니다. 서비스·노드 상태는 WARN이 됩니다.

### 4.2 서비스 중단과 통신 실패

Pod·프로세스 중지 실험과 서비스 간 연결 차단 실험에 대응합니다. 규칙 이름은 `service_unavailable`이며 서비스마다 판정합니다.

**인스턴스(Pod) 샘플 분류**

- **정상**: 헬스체크 결과가 `ok`입니다.
- **실패**: 헬스체크 결과가 `timeout`, `refused`, `http_error`, `grpc_not_serving`, `error` 중 하나입니다.
- **`not_applicable`**: 헬스체크를 하지 않은 Pod(실행 중이 아님, IP 없음, 포트 없음, hostNetwork)는 Kubernetes가 알려 준 phase와 ready로 정합니다. phase가 Running이고 ready이면 정상, 아니면 실패입니다. 근거의 출처는 `kubernetes_api`로 적습니다.

**인스턴스 상태**

- **failing**: 최근 N개 샘플이 모두 실패입니다.
- **healthy**: 최근 M개 샘플이 모두 정상입니다.
- **pending**: 정상과 실패가 섞여 있거나 샘플이 부족합니다. 새로 만들어진 Pod가 여기에 해당합니다.
- **unobservable**: Pod가 Heartbeat가 끊긴 노드에 있거나(4.5절), 최근 샘플이 오래되었습니다(3절 "오래된 샘플").

**서비스 판정**

- **발생 (critical)**: 인스턴스가 모두 failing입니다(전체 인스턴스 실패).
- **발생 (warning)**: failing 인스턴스와 healthy 인스턴스가 함께 있습니다(일부 인스턴스 실패).
- **심각도 변경**: 장애가 열린 동안 일부 실패와 전체 실패 사이를 오가면, 새 장애를 만들지 않고 같은 장애의 심각도를 바꿉니다.
- **복구**: failing 인스턴스가 없고 healthy 인스턴스가 하나 이상입니다.
- **유지**: failing 인스턴스가 있지만 healthy 인스턴스 없이 pending이나 unobservable 인스턴스와 섞여 있으면, 판정할 근거가 부족하므로 바꾸지 않습니다.
- **인스턴스 없음**: 알려진 서비스가 `STALE_AFTER` 넘게 어느 수집 데이터에도 나오지 않고, 관측 불가 노드에 남은 인스턴스도 없으면 critical로 엽니다. 근거는 "실행 중인 인스턴스 없음"입니다.

**원인 분류**

실패 샘플의 결과와 ready 값으로 원인을 나누고, 장애 제목과 근거에 적습니다. 분류는 판정 주기마다 최신 샘플로 다시 정합니다.

- **서비스 중단**: 결과가 `refused`, `grpc_not_serving`, `http_error`, `error`이거나 Pod가 실행 중이 아닙니다. 프로세스가 연결을 거부하거나 오류로 응답하므로 서비스 자체의 문제입니다.
- **서비스 중단 (응답 없음)**: 결과가 `timeout`이고 ready가 false입니다. kubelet의 readiness 확인도 실패했으므로 프로세스 정지나 과부하로 봅니다.
- **통신 실패**: 결과가 `timeout`이고 ready가 true입니다. kubelet은 준비 상태로 보지만 Agent는 Pod 네트워크로 응답을 받지 못했으므로, 원인을 단정하지 않고 네트워크 차단을 의심합니다. 대상 서비스로 들어오는 연결을 막는 방식에 따라, 노드에서 출발하는 kubelet의 확인은 계속 성공하고 Agent Pod에서 출발하는 헬스체크만 막힐 수 있기 때문입니다.

서비스 상태는 원인과 관계없이 심각도로 정합니다(critical이면 DOWN, warning이면 WARN). 화면의 상태 이유에는 `REFUSED`, `TIMEOUT`처럼 결과를 함께 적습니다.

### 4.3 응답 지연

네트워크 지연 실험 중 Pod에 지연을 거는 경우에 대응합니다.

- **`latency_high` (서비스)**: 인스턴스의 최근 N개 헬스체크 지연이 모두 `PROBE_LATENCY_HIGH_MS`(기본 100ms) 이상입니다.
- **지연이 있는 샘플만 사용**: 결과가 `ok`인 샘플의 지연만 씁니다. 실패한 헬스체크는 지연 값이 없으므로 건너뛰며, 4.2절에서 판정합니다.
- **서비스 단위 장애**: 4.1절의 Pod CPU 규칙과 같이, 인스턴스 중 하나라도 발생 조건을 만족하면 열고 모든 인스턴스가 복구 조건을 만족하면 닫습니다.
- **측정 경로**: 헬스체크는 Agent와 같은 노드의 Pod 사이라 정상 지연이 수 ms입니다. 대상 Pod의 네트워크 인터페이스에 `tc netem delay`를 걸면 이 값이 늘어납니다.
- **심각도**: warning입니다.

### 4.4 노드 사이 통신

네트워크 지연 실험 중 노드에 지연을 거는 경우와 노드 장애 실험에 대응합니다. 규칙 이름은 `node_network_degraded`입니다.

- **경로 샘플의 위반**: TCP 결과가 `timeout`이나 `error`이거나, TCP 연결 시간이 `NODE_RTT_HIGH_MS`(기본 50ms) 이상입니다.
- **`refused`는 세지 않음**: 노드에는 닿았지만 상대 Agent가 없다는 뜻이므로, 위반으로도 정상으로도 세지 않고 건너뜁니다.
- **경로별 판정**: 출발 → 대상 경로마다 최근 N개가 위반이면 발생, 최근 M개가 정상이면 복구로 봅니다.

판정된 경로는 다음 순서로 장애에 묶어, 원인 하나에 장애가 여러 개 생기지 않게 합니다.

1. **연락 두절 노드 제외**: Heartbeat가 끊긴 노드(4.5절)로 가는 경로의 실패는 노드 연락 두절 장애에 이미 포함되므로 따로 열지 않습니다. 위반이 시작된 뒤로 대상 노드의 Heartbeat가 한 번도 오지 않았으면 노드가 멈췄을 수 있으므로, 이때도 열지 않고 Heartbeat 규칙의 판정을 기다립니다. 측정값 규칙(약 10~20초)이 Heartbeat 규칙(약 15~25초)보다 먼저 판정되기 때문입니다.
2. **노드 문제**: 노드 X로 들어오는 경로가 측정한 출발 노드 모두(2개 이상)에서 발생 조건을 만족하면, 노드 X의 네트워크 문제로 보고 노드 X에 장애 하나를 엽니다. 노드 X에서 나가는 경로의 위반도 이 장애에 묶습니다.
3. **경로 문제**: 앞에서 묶이지 않은 위반 경로는 경로마다 장애를 엽니다. 대상은 `path:<출발 노드>-><대상 노드>`입니다. 노드가 2개뿐이라 출발 노드가 하나인 경우도 여기에 해당합니다.

- **노드 문제로 번지는 중**: 노드 X로 들어오는 경로(2개 이상)의 마지막 샘플이 모두 위반인데 아직 모두 N회에 이르지는 않았다면, X와 오가는 경로의 장애는 이번 판정에서 열지 않고 기다립니다. Agent마다 측정 시각이 달라 경로별 위반 횟수가 한 주기씩 어긋날 수 있어, 노드 하나의 문제가 먼저 N회에 이른 경로의 장애로 따로 열리는 것을 막기 위해서입니다. 기다림은 최대 N−1주기이고, 다른 경로가 정상으로 돌아오면 바로 경로 장애를 엽니다.

- **영향 서비스**: 노드 네트워크 장애가 열린 노드에 인스턴스가 있는 서비스는 WARN으로 표시하고, 상태 이유에 그 노드 장애를 적습니다. 서비스마다 장애를 따로 열지는 않습니다.
- **심각도**: warning입니다.

### 4.5 노드 연락 두절

노드 장애 실험에 대응합니다. 규칙 이름은 `node_unreachable`입니다.

- **발생**: 노드의 마지막 Heartbeat 수신 시각(`received_at`)이 `now − STALE_AFTER`보다 이전입니다.
- **원인 분류**: 다른 노드의 Agent가 이 노드로 측정한 최근 TCP 결과로 나눕니다.
  - **UNREACHABLE (critical)**: 다른 노드의 측정이 모두 `timeout`이나 `error`입니다. 노드가 멈췄거나 노드로 가는 네트워크가 끊긴 경우입니다.
  - **SUSPECTED (warning)**: 다른 노드의 측정 중 `ok`나 `refused`가 있습니다. 노드에는 닿으므로 Agent가 멈췄거나(`refused`), Agent는 떠 있지만 Collector로 보내지 못하는(`ok`) 경우로 의심합니다.
  - **SUSPECTED (warning)**: 다른 노드의 측정이 없습니다. 노드가 하나뿐이거나 Agent Pod가 측정 대상 목록에서 빠진 경우로, 판단할 근거가 부족합니다.
- **영향 서비스**: 그 노드의 마지막 수집 데이터에 있던 Pod는 상태를 확인할 수 없으므로 unobservable로 둡니다. 서비스의 모든 인스턴스가 unobservable이면 서비스 상태는 SUSPECTED, 일부만 그렇다면 WARN입니다. 장애는 노드에만 하나 열고, 근거에 영향 서비스 목록을 적습니다.
- **시각**: `started_at`은 마지막 Heartbeat 수신 시각이고, `last_violation_at`은 끊김을 확인한 마지막 판정 시각입니다.
- **분류 유지**: UNREACHABLE로 연 장애는 노드가 네트워크에 다시 붙어 TCP 측정이 Heartbeat보다 먼저 회복돼도 닫힐 때까지 UNREACHABLE(critical)로 둡니다(5절 "장애의 상태 전이"). 노드 상태도 열린 장애를 따르므로 그동안 UNREACHABLE이고, 근거에는 최신 측정을 적습니다.
- **복구**: 마지막 Heartbeat 수신 시각이 다시 `STALE_AFTER` 안에 들어오면 닫습니다. Agent의 `started_at`이 바뀌었으면 Agent가 다시 시작했다는 사실을 복구 근거에 적습니다.
- **전체 두절**: 알려진 모든 노드의 Heartbeat가 한꺼번에 끊기면 노드 장애가 아니라 Collector나 Detection Engine 쪽 관측 문제로 봅니다. 노드 장애를 열지 않고 결과의 관측 상태에 "모든 Agent의 Heartbeat 수신 중단"을 표시하며, 열린 장애도 그대로 둡니다.
- **관측이 돌아온 직후**: Collector 조회 실패나 전체 두절이 끝난 판정부터 `STALE_AFTER` 동안은 연락 두절 장애를 새로 열지 않습니다. 관측이 끊긴 동안에는 Collector가 Heartbeat를 받지 못했고, 돌아온 뒤 Agent가 다시 연결하기까지 노드마다 몇 초씩 차이가 나서, 늦게 붙는 노드를 연락 두절로 잘못 볼 수 있기 때문입니다. 그동안 Heartbeat가 끊긴 노드의 Pod는 관측 불가로 두고, 이미 열린 장애는 그대로 이어 갑니다. 이 시간이 지나도 Heartbeat가 오지 않으면 그때 엽니다.
- **노드 목록**: Detection Engine이 시작한 뒤 Heartbeat나 수집 데이터를 한 번이라도 받은 노드입니다.

## 5. 상태와 장애 기록

### 상태 값

**서비스**

- **UP**: healthy 인스턴스가 있고, 서비스에 열린 장애가 없습니다.
- **WARN**: 서비스에 warning 장애가 열려 있거나, 인스턴스가 있는 노드에 네트워크 장애가 열려 있거나, 일부 인스턴스가 관측 불가입니다.
- **DOWN**: 서비스에 critical 장애가 열려 있습니다.
- **SUSPECTED**: 모든 인스턴스가 관측 불가라 원인을 단정할 수 없습니다.
- **UNKNOWN**: 위 어느 것에도 해당하지 않습니다. 시작 직후나 새 인스턴스만 있을 때처럼 판정할 샘플이 부족한 경우입니다.
- **우선순위**: 조건이 겹치면 DOWN, SUSPECTED, WARN, UP 순으로 앞선 것을 씁니다.

**노드**

- **UP**: 열린 장애가 없습니다.
- **WARN**: CPU·메모리 과부하나 네트워크 저하 장애가 열려 있습니다.
- **UNREACHABLE**: Heartbeat가 끊겼고 다른 노드에서도 닿지 않습니다.
- **SUSPECTED**: Heartbeat가 끊겼지만 원인을 단정할 수 없습니다.
- **우선순위**: UNREACHABLE, SUSPECTED, WARN, UP 순입니다.

### 장애의 상태 전이

장애는 (규칙, 대상)마다 다음과 같이 바뀝니다.

1. **정상**: 열린 장애가 없습니다.
2. **발생**: 발생 조건을 만족하면 새 장애를 엽니다. `started_at`은 연속 위반의 첫 샘플 관측 시각이고, `detected_at`은 발생으로 판정한 시각입니다.
3. **진행 중**: 장애가 열린 동안 조건이 계속 만족돼도 새 장애를 만들지 않습니다(중복 억제). 대신 최신 근거와 마지막 위반 시각을 갱신합니다. 심각도나 원인 분류가 바뀌면 같은 장애에서 바꾸고, 바뀐 시각과 이유를 변경 기록에 남깁니다. 단, 심각도는 높아질 때만 바꿉니다. 낮은 심각도로 판정되면 제목과 심각도는 그대로 두고 근거만 최신으로 바꿉니다. 복구 직전에 일부 근거가 먼저 회복될 때(예: 노드가 네트워크에 다시 붙었지만 Heartbeat는 아직 오지 않음) 장애 기록이 낮은 심각도로 남지 않게 하기 위해서입니다.
4. **복구**: 복구 조건을 만족하면 `recovered_at`(복구로 판정한 시각)과 복구 근거를 기록하고 장애를 닫습니다.
5. **재발**: 닫힌 뒤 같은 조건이 다시 만족되면 새 번호의 장애를 엽니다. 발생과 복구에 각각 N개, M개의 연속 샘플이 필요하므로 짧게 오르내리는 값으로는 재발하지 않습니다.

대상이 관측 불가이거나 Collector 조회가 실패한 주기에는 어느 단계로도 넘어가지 않습니다.

### 장애 기록의 구성

Dashboard와 로그에 같은 구성으로 내보냅니다. 타입 표기는 [Monitoring Agent](monitoring-agent.md) 6절 "데이터 구성"과 같습니다.

```yaml
Incident:
  id: uint64                      # Detection Engine 시작 후 1부터 증가
  rule: enum(cpu_high | memory_high | service_unavailable | latency_high | node_network_degraded | node_unreachable)
  target: string                  # service:<namespace>/<service>, node:<노드>, path:<출발 노드>-><대상 노드>
  severity: enum(warning | critical)
  state: enum(firing | resolved)
  title: string                   # 화면용 한 줄 요약, 예: "cartservice 통신 실패"
  started_at: timestamp           # 연속 위반의 첫 샘플 관측 시각
  detected_at: timestamp          # 발생으로 판정한 시각 (Detection Engine 시계, UTC)
  last_violation_at: timestamp    # 마지막으로 위반한 샘플의 관측 시각
  recovered_at: optional timestamp  # 복구로 판정한 시각, 열려 있으면 비움
  affected: [string]              # 영향받는 서비스·노드
  evidence: Evidence              # 발생 근거, 진행 중에는 최신 근거로 갱신
  recovery_evidence: optional Evidence
  changes:                        # 심각도·원인 분류 변경 기록
    - at: timestamp
      severity: enum(warning | critical)
      note: string                # 예: "일부 인스턴스 실패 → 전체 인스턴스 실패"

Evidence:
  source: string                  # 값의 출처: agent_probe, cgroup, procfs, kubernetes_api, heartbeat, node_probe
  metric: string                  # 예: pod_cpu_limit_percent, probe_result, probe_latency_ms, tcp_latency_ms
  threshold: optional double      # 기준값, 결과 분류로 판정하는 규칙은 비움
  required: optional uint32       # 필요한 연속 샘플 수 (N 또는 M), 시간으로 판정하는 Heartbeat 규칙은 비움
  note: string                    # 판정 이유, 예: "timeout 3회 연속, ready=true → 통신 실패"
  samples:                        # 판정에 쓴 최근 샘플
    - observed_at: timestamp
      target: string              # Pod, 노드, 경로
      value: optional double      # 측정값 (ms, %, s)
      result: optional string     # 결과 분류 (ok, timeout, refused 등)
```

### 보관

- **메모리**: 열린 장애는 모두, 닫힌 장애는 최근 `INCIDENT_HISTORY`(기본 100)개를 메모리에 둡니다.
- **로그**: 장애가 열리고, 바뀌고, 닫힐 때마다 위 구성의 JSON 로그를 한 줄씩 남깁니다(`log/slog`). 장애 실험의 탐지·복구 시각은 이 로그와 화면으로 확인하고, 장애 주입·해제 시각은 실험을 실행하는 쪽에서 기록합니다.
- **파일·DB에 저장하지 않음**: 판정에 필요한 원본은 Collector에 있습니다. 장애 기록까지 저장하면 Detection Engine에도 저장 공간(볼륨)과 표 관리가 필요하므로 메모리와 로그로만 남깁니다. 다시 시작하면 장애 기록이 비워지고, 원인이 남아 있으면 다시 열립니다.

### 메모리에 두는 것

원본은 매 주기 다시 읽으므로, Detection Engine이 주기 사이에 들고 있는 것은 다음뿐입니다.

- 열린 장애와 최근 닫힌 장애
- 알려진 노드·서비스 목록과 노드별 마지막 Pod 목록: Heartbeat가 끊긴 노드에 있던 인스턴스를 찾기 위해서입니다.
- 노드별 마지막 Heartbeat 수신 시각과 Agent 시작 시각: `LOOKBACK`보다 오래 끊긴 노드도 계속 알기 위해서입니다.
- 마지막 판정 결과: `GetState`가 돌려주는 값입니다.

### 관측 실패

관측 실패는 대상 서비스의 장애와 구분해 표시하고, 장애로 기록하지 않습니다.

- **Collector 조회 실패**: 연결 불가, 제한 시간 초과, 오류 응답이면 그 주기의 판정을 건너뛰고 상태와 장애를 바꾸지 않습니다. 결과의 관측 상태(`observation`)만 실패로 바꿔 마지막으로 성공한 판정 시각과 실패 이유를 적고, 화면이 오래된 상태라는 것을 알립니다.
- **모든 Heartbeat 두절**: 4.5절 "전체 두절"을 따릅니다.
- **대상 하나의 데이터 없음**: 3절 "오래된 샘플"을 따릅니다.

## 6. Dashboard에 주는 데이터

- **gRPC 서버**: 포트 하나(`GRPC_PORT`, 기본 9000)를 엽니다.
- **`Detector.GetState`**: 마지막 판정 결과를 한 번에 돌려주는 단순 호출(unary RPC)입니다. Dashboard 서버는 화면 요청을 받을 때마다 호출합니다. 스트리밍은 쓰지 않습니다.
- **상태 확인**: gRPC 표준 health 서비스(`grpc.health.v1.Health`)를 등록합니다.
- **메트릭 제외**: CPU·메모리·지연의 현재값과 시계열은 담지 않습니다. Dashboard가 Collector에서 직접 조회합니다. 장애 근거의 샘플 값은 판정 당시의 기록이므로 장애 기록에 남깁니다.
- **기준값 포함**: Dashboard가 메트릭 그래프에 기준선을 그릴 수 있게, 메트릭 판정에 쓰는 기준값(7절 "설정")을 함께 담습니다. Dashboard에 같은 값을 따로 설정하면 한쪽만 바뀌었을 때 화면의 기준선과 실제 판정이 어긋나기 때문입니다. 아직 판정하지 않았거나 Collector 조회에 실패한 주기에도 담습니다.
- **화면 파일**: HTML 화면은 제공하지 않습니다.

```yaml
# gRPC 서비스: detection.Detector (Dashboard → Detection Engine)
rpc:
  GetState: { request: GetStateRequest, response: State }

GetStateRequest: {}               # 조건 없이 마지막 결과 전체를 요청

State:
  generated_at: timestamp         # 이 결과를 만든 판정 시각
  observation:                    # 관측 상태 (5절 "관측 실패")
    ok: bool
    last_success_at: optional timestamp  # 마지막으로 조회에 성공한 판정 시각
    message: string               # 예: "Collector 조회 실패: deadline exceeded"
  thresholds:                     # 메트릭 판정 기준값 (7절 "설정"), 그래프 기준선용
    node_cpu_percent: double      # NODE_CPU_HIGH_PERCENT
    node_memory_percent: double   # NODE_MEMORY_HIGH_PERCENT
    pod_cpu_limit_percent: double # POD_CPU_HIGH_PERCENT
    probe_latency_ms: double      # PROBE_LATENCY_HIGH_MS
  summary:
    nodes: uint32
    services: uint32
    up: uint32                    # 상태별 서비스 수
    warn: uint32
    down: uint32
    suspected: uint32
    unknown: uint32
  services:
    - id: string                  # <namespace>/<service>
      name: string
      status: enum(UP | WARN | DOWN | SUSPECTED | UNKNOWN)
      reason: string              # 상태 이유 한 줄, 예: "TIMEOUT 3회 연속"
      instances:
        - pod: string
          node: string
          state: enum(healthy | failing | pending | unobservable)
          probe_result: optional string
  nodes:
    - name: string
      status: enum(UP | WARN | UNREACHABLE | SUSPECTED)
      reason: string
      last_heartbeat_at: optional timestamp
      agent_started_at: optional timestamp
  incidents: [Incident]           # 5절 "장애 기록의 구성". 열린 장애 전부와 최근 닫힌 장애, 최근 것부터
```

- **값이 없으면 비움**: 값이 없는 항목은 0으로 채우지 않습니다.

## 7. 설정과 배포 구성

### 설정

설정은 모두 환경 변수로 받고, 시작할 때 검증해 잘못된 값이 있으면 종료합니다. 괄호 안은 기본값입니다.

- **필수(기본값 없음)**: `COLLECTOR_ADDR`(`host:port`)
- **주기·조회**: `EVAL_INTERVAL`(5s), `LOOKBACK`(60s), `QUERY_TIMEOUT`(3s), `STALE_AFTER`(20s)
- **연속 횟수**: `FIRE_COUNT`(3), `RECOVER_COUNT`(3)
- **리소스 기준**: `NODE_CPU_HIGH_PERCENT`(90), `NODE_MEMORY_HIGH_PERCENT`(90), `POD_CPU_HIGH_PERCENT`(80)
- **통신 기준**: `PROBE_LATENCY_HIGH_MS`(100), `NODE_RTT_HIGH_MS`(50)
- **판정 대상**: `TARGET_NAMESPACES`(빈 값이면 모든 namespace, 쉼표로 구분)
- **보관**: `INCIDENT_HISTORY`(100)
- **포트**: `GRPC_PORT`(9000)
- **값 검사**:
  - `QUERY_TIMEOUT`은 `EVAL_INTERVAL`보다 짧아야 합니다. 조회가 다음 판정 주기를 넘기지 않게 하기 위해서입니다.
  - `LOOKBACK`은 `STALE_AFTER`보다 길어야 합니다.
  - 연속 횟수는 1~20, 백분율은 1~100, 나머지 기준값은 0보다 커야 합니다.
- **Agent 설정과 맞출 값**: Detection Engine은 Agent의 설정을 모르므로 다음 관계는 배포 설정에서 맞춥니다.
  - `LOOKBACK`은 Agent 수집 주기 × (N, M 중 큰 값 + 1)보다 길어야 최근 N개, M개 샘플이 구간 안에 들어옵니다.
  - `STALE_AFTER`는 Agent의 수집 주기와 Heartbeat 주기보다 충분히 길어야 합니다(기본 4배). 수집 데이터나 Heartbeat가 한두 번 늦어도 관측 불가나 장애로 판정하지 않기 위해서입니다.

### 배포 구성

> 상태: **구현**. 배포 파일은 `Dockerfile`과 `deploy/k8s/detector.yaml`입니다.

- **이미지**: 정적 바이너리 + distroless (셸 없는 최소 이미지)
- **배포 단위**: Deployment, 복제본 1개. 장애 기록이 메모리에 있어 둘 이상 띄우면 기록이 나뉩니다.
- **업데이트 방식**: 기존 Pod를 먼저 종료한 뒤 새 Pod를 만듭니다(`Recreate`). 두 Detection Engine이 동시에 응답해 화면이 엇갈리지 않게 하기 위해서입니다.
- **Service**: ClusterIP Service로 gRPC 포트를 엽니다. Dashboard가 클러스터 안에서 접속하므로 밖으로는 열지 않습니다.
- **상태 확인**: Kubernetes의 gRPC probe로 health 서비스를 확인합니다(liveness·readiness).
- **권한**: Kubernetes API를 쓰지 않으므로 ServiceAccount 토큰을 마운트하지 않습니다. root가 아닌 사용자로 실행하고, capability를 모두 제거하고, 파일 시스템은 읽기 전용으로 둡니다.
- **배치 노드**: 노드 장애 실험 대상 노드(라벨 `failure-detector/node-fault-target`)에는 두지 않고, 그 밖에는 제한하지 않습니다. 그 노드에 있으면 실험 중 판정이 멈추고 메모리의 장애 기록도 사라지기 때문입니다. 방법은 [Metrics Collector 문서](metrics-collector.md#노드-장애-실험-대상-노드)와 같습니다. 실험 기록에는 이 구성 요소의 위치를 남깁니다.
- **설정**: ConfigMap으로 위 환경 변수를 넣습니다.

## 8. 구현 순서와 테스트

단계마다 테스트를 먼저 쓰고 실패를 확인한 뒤 구현합니다. 현재 시각은 함수(`now func() time.Time`)로 받아 테스트에서 고정하고, Collector 응답은 테스트에서 직접 만듭니다. 각 단계가 끝나면 `gofmt -l .`, `go vet ./...`, `golangci-lint run ./...`, `go test -count=1 ./...`를 차례로 통과시킵니다. 아래 1~9단계의 단위 테스트는 모두 작성했고 통과했습니다. 클러스터에서의 확인은 [kind 테스트](../tests/kind-test.md)와 [학교 클라우드 테스트](../tests/cloudstack-test.md)에서 했습니다.

1. **설정** (`internal/config/detector.go`): 기본값, 필수값 누락, 범위와 값 사이 관계 검사
2. **샘플 정리** (`sample.go`): 같은 수집 데이터의 Pod·컨테이너·헬스체크 묶기, Pod CPU 사용률(컨테이너 중 가장 높은 limit 대비 비율), limit 없는 컨테이너 제외, 일부 값이 비었을 때 Pod CPU 비움, 판정 대상 namespace 거르기, 관측 시각 순서
3. **연속 판정** (`rule.go`): 최근 N개 위반이면 발생, N−1개면 발생하지 않음, 위반·정상이 섞이면 유지, 값 없는 샘플 건너뜀, 오래된 샘플이면 보류
4. **장애 기록** (`incident.go`): 같은 (규칙, 대상)의 중복 억제, 심각도 변경 기록, 심각도를 낮추지 않음, 변경 로그에 같은 판정의 근거, 복구 시각과 근거, 닫힌 장애 개수 제한, 재발 시 새 번호
5. **리소스 규칙** (`rule.go`): 노드 CPU·메모리, 서비스 CPU, Pod가 바뀌어도 서비스 장애가 유지되고 복구됨
6. **가용성·지연 규칙과 서비스 상태** (`rule.go`, `status.go`): 결과별 원인 분류(거부는 서비스 중단, timeout과 ready=true는 통신 실패), 일부·전체 인스턴스 실패의 심각도, Pod 재생성, 인스턴스 없음, `not_applicable` 처리, 지연 규칙
7. **노드 규칙과 노드 상태** (`rule.go`, `status.go`): Heartbeat 두절의 UNREACHABLE·SUSPECTED 분류, TCP가 먼저 회복돼도 닫힐 때까지 UNREACHABLE 유지, 전체 두절 시 장애를 열지 않음, 영향 서비스의 SUSPECTED, Agent 재시작 기록, 노드 사이 경로의 노드·경로 묶기, 경로별 위반 시작이 어긋날 때 노드 장애 하나로 묶기
8. **판정 주기** (`engine.go`): 조회 실패 시 상태 유지와 관측 실패 표시, 조회 실패나 전체 두절이 끝난 직후 `STALE_AFTER` 동안 연락 두절을 새로 열지 않음
9. **진입점과 gRPC** (`cmd/detector`): `detector.proto` 작성과 코드 생성, 메모리 안 gRPC 연결(`bufconn`)의 가짜 Collector로 판정 루프 실행, `GetState` 응답 변환(값 없는 항목 비움, 기준값 포함), health 상태 변화, 종료 신호 처리

## 9. 알려진 한계

- **서비스 한 쌍만 막힌 경우**: Agent는 자기 노드의 Pod와 다른 노드의 Agent만 측정합니다. 그래서 "서비스 A → 서비스 B"처럼 한 쌍의 호출만 막히면 보지 못하고, 대상 서비스로 들어오는 연결이 Agent의 헬스체크까지 막혀야 통신 실패로 탐지합니다. Agent가 Pod의 실제 TCP 연결을 읽어 [서비스 토폴로지](bonus-topology.md)에 그리므로 막힌 호출은 그 화면에서 실패한 선으로 보이지만, Detection Engine은 이 연결 관측을 판정에 쓰지 않아 장애로 열지 않습니다.
- **관련 서비스 표시**: 서비스 사이의 호출 관계를 판정에 쓰지 않으므로, 통신 실패가 난 서비스를 부르는 쪽은 영향 대상(`affected`)에 넣지 못하고 실패한 서비스와 그 노드만 표시합니다. 부르는 쪽은 서비스 토폴로지에서 볼 수 있습니다.
- **짧은 장애**: 위반 샘플 N개가 쌓이기 전에 끝나는 장애(기본값에서 약 10~15초보다 짧은 장애)는 탐지하지 않습니다. 오탐을 줄이기 위한 선택입니다.
- **ready의 늦은 반영**: 통신 실패와 서비스 중단을 ready 값으로 나누는데, kubelet이 ready를 바꾸기까지 시간이 걸립니다. 그래서 프로세스가 멈춘 직후 얼마 동안은 통신 실패로 분류될 수 있습니다. 분류는 판정 주기마다 다시 정하므로 ready가 바뀌면 서비스 중단으로 바뀝니다.
- **종료 중인 Pod**: 수집 데이터에 종료 중 표시가 없습니다. 롤링 업데이트나 Pod 삭제 때 끝나 가는 Pod의 헬스체크 실패가 일부 인스턴스 실패(WARN)로 잡힐 수 있습니다.
- **CPU limit이 없는 컨테이너**: limit 대비 비율을 낼 수 없어 서비스 CPU 규칙에서 뺍니다. 그런 서비스의 CPU 부하는 노드 CPU 규칙(노드 전체 사용률)으로만 드러납니다.
- **Pod 메모리 규칙 없음**: 수집 데이터에 메모리 limit이 없어 기준을 정할 수 없으므로 두지 않습니다. 컨테이너가 메모리 limit을 넘으면 OOM으로 종료된 뒤 다시 시작하므로, 그동안의 헬스체크 실패로 드러납니다.
- **재시작 시 기록 초기화**: 장애 기록과 노드·서비스 목록이 메모리에만 있어 Detection Engine이 다시 시작하면 사라집니다. 시작 시점보다 `LOOKBACK` 넘게 전에 멈춘 노드나 사라진 서비스는 알지 못합니다.
- **사라진 대상**: 한 번 본 노드와 서비스는 Detection Engine이 다시 시작할 때까지 목록에 남습니다. 일부러 뺀 노드나 서비스도 장애로 남습니다.
- **시계 차이**: Heartbeat 두절은 Collector 시계(`received_at`)를, 샘플의 최근성은 노드 시계(`observed_at`)를 Detection Engine 시계와 비교합니다. 시계가 수 초 이상 어긋나면 판정이 늦거나 빨라질 수 있습니다.
- **Agent만 멈춘 경우**: Agent Pod가 사라져 다른 Agent의 측정 대상에서 빠지면 그 노드로 가는 측정이 없어 SUSPECTED로만 표시합니다. 노드가 살아 있는지는 확인하지 못합니다.
- **단일 인스턴스**: Detection Engine이 멈추면 판정도 멈춥니다. 관측값은 Collector에 계속 쌓이므로, 다시 시작하면 최근 구간부터 다시 판정합니다.
