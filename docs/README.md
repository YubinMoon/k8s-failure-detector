# 개발 과정 정리 문서

프로젝트 소개는 [루트 README](../README.md)를 참고하세요.

## 구성 요소

[Monitoring Agent](components/monitoring-agent.md) : 노드별 Agent의 코드 구성, 수집 항목과 수집 방법, 전송, 설정·배포 구성, 테스트

[Metrics Collector](components/metrics-collector.md) : 중앙 Collector의 코드 구성, 수신 검사, 저장 구조, 조회 API, 설정·배포 구성, 테스트

[Detection Engine](components/detection-engine.md) : 장애 판정 엔진의 판정 방식, 탐지 규칙, 상태 전이와 장애 기록, Dashboard에 주는 데이터, 설정·배포 구성, 구현 순서

[Dashboard](components/dashboard.md) : 화면 서버의 요청 처리, 메트릭 계산, 화면 구성, 최신성과 실패 표시, 설정·배포 구성, 구현 순서

[보너스 구현: 서비스 토폴로지](components/bonus-topology.md) : 실제 TCP 연결에서 서비스 사이 호출 관계를 찾아 방향이 있는 선으로 그리는 화면의 구현, 관계를 얻는 방법, 연결 수집, 저장, 화면 구성, 구현 순서와 테스트, 클러스터 확인 계획

## 테스트

[kind 테스트 계획](tests/kind-test.md) : 로컬 kind 클러스터 구성, 이미지 빌드와 배포, 구성 요소별 확인, 정상 상태 측정, 관측 쪽 장애 테스트, 장애 실험 예행 연습

[학교 클라우드 테스트 계획](tests/cloudstack-test.md) : DKU Cloud(Apache CloudStack) CKS 클러스터 생성, 이미지 배포, kind와 달라지는 설정, 장애 실험, 기록과 정리
