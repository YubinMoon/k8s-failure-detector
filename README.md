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
