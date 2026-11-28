# 개발 과정 정리 문서

프로젝트 소개는 [루트 README](../README.md)를 참고하세요.

## 구성 요소

[Monitoring Agent](components/monitoring-agent.md) : 노드별 Agent의 코드 구성, 수집 항목과 수집 방법, 전송, 설정·배포 구성, 테스트

[Metrics Collector](components/metrics-collector.md) : 중앙 Collector의 코드 구성, 수신 검사, 저장 구조, 조회 API, 설정·배포 구성, 테스트

[Detection Engine](components/detection-engine.md) : 장애 판정 엔진의 판정 방식, 탐지 규칙, 상태 전이와 장애 기록, Dashboard에 주는 데이터, 설정·배포 구성, 구현 순서

[Dashboard](components/dashboard.md) : 화면 서버의 요청 처리, 메트릭 계산, 화면 구성, 최신성과 실패 표시, 설정·배포 구성, 구현 순서
