package config

import (
	"errors"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
)

// DetectorConfig는 Detection Engine의 실행 설정이다.
type DetectorConfig struct {
	CollectorAddr string // Collector gRPC 주소 host:port (필수)

	EvalInterval time.Duration // 판정 주기 (기본 5s)
	Lookback     time.Duration // 판정마다 다시 조회하는 최근 구간 (기본 60s)
	QueryTimeout time.Duration // Collector 조회 제한 시간 (기본 3s)
	StaleAfter   time.Duration // 이보다 오래된 샘플·Heartbeat는 관측 불가로 본다 (기본 20s)

	FireCount    int // 발생에 필요한 연속 위반 샘플 수 N (기본 3)
	RecoverCount int // 복구에 필요한 연속 정상 샘플 수 M (기본 3)

	NodeCPUHighPercent    float64 // 노드 CPU 사용률 기준 % (기본 90)
	NodeMemoryHighPercent float64 // 노드 메모리 사용률 기준 % (기본 90)
	PodCPUHighMillicores  float64 // Pod CPU(컨테이너 합) 기준 millicores (기본 150)
	ProbeLatencyHighMs    float64 // 헬스체크 지연 기준 ms (기본 100)
	NodeRTTHighMs         float64 // 노드 사이 TCP 연결 시간 기준 ms (기본 50)

	TargetNamespaces []string // 서비스로 판정할 namespace. 비어 있으면 모든 namespace
	IncidentHistory  int      // 메모리에 두는 닫힌 장애 수 (기본 100)
	GRPCPort         int      // Dashboard가 접속하는 gRPC 포트 (기본 9000)
}

// float는 실수 환경 변수를 읽는다. 해석에 실패하거나 NaN·무한대이면 오류를 기록하고 def를 돌려준다.
func (l *loader) float(name string, def float64) float64 {
	v := l.getenv(name)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	ok := err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	l.check(ok, name, "숫자여야 한다")
	if !ok {
		return def
	}
	return f
}

// LoadDetector는 getenv(운영에서는 os.Getenv)로 환경 변수를 읽어 기본값을 적용하고 검증한다.
// 잘못된 항목을 모두 모아 하나의 error로 돌려준다.
func LoadDetector(getenv func(string) string) (DetectorConfig, error) {
	l := &loader{getenv: getenv}
	c := DetectorConfig{
		CollectorAddr:         l.str("COLLECTOR_ADDR", ""),
		EvalInterval:          l.dur("EVAL_INTERVAL", 5*time.Second),
		Lookback:              l.dur("LOOKBACK", 60*time.Second),
		QueryTimeout:          l.dur("QUERY_TIMEOUT", 3*time.Second),
		StaleAfter:            l.dur("STALE_AFTER", 20*time.Second),
		FireCount:             l.num("FIRE_COUNT", 3),
		RecoverCount:          l.num("RECOVER_COUNT", 3),
		NodeCPUHighPercent:    l.float("NODE_CPU_HIGH_PERCENT", 90),
		NodeMemoryHighPercent: l.float("NODE_MEMORY_HIGH_PERCENT", 90),
		PodCPUHighMillicores:  l.float("POD_CPU_HIGH_MILLICORES", 150),
		ProbeLatencyHighMs:    l.float("PROBE_LATENCY_HIGH_MS", 100),
		NodeRTTHighMs:         l.float("NODE_RTT_HIGH_MS", 50),
		IncidentHistory:       l.num("INCIDENT_HISTORY", 100),
		GRPCPort:              l.num("GRPC_PORT", 9000),
	}
	// 빈 값이면 모든 namespace를 판정한다.
	for _, ns := range strings.Split(getenv("TARGET_NAMESPACES"), ",") {
		ns = strings.TrimSpace(ns)
		if ns != "" {
			c.TargetNamespaces = append(c.TargetNamespaces, ns)
		}
	}

	if c.CollectorAddr != "" {
		host, port, err := net.SplitHostPort(c.CollectorAddr)
		l.check(err == nil && host != "" && port != "", "COLLECTOR_ADDR", "host:port 형식이어야 한다")
	}
	l.check(c.EvalInterval >= time.Second && c.EvalInterval <= 5*time.Minute, "EVAL_INTERVAL", "1s~5m")
	// 조회가 다음 판정 주기를 넘기지 않게 한다.
	l.check(c.QueryTimeout > 0 && c.QueryTimeout < c.EvalInterval, "QUERY_TIMEOUT", "0 초과, EVAL_INTERVAL 미만")
	l.check(c.StaleAfter > 0, "STALE_AFTER", "0보다 커야 한다")
	// 조회 구간 안에 "오래되지 않은" 샘플이 들어올 수 있어야 한다.
	l.check(c.Lookback > c.StaleAfter, "LOOKBACK", "STALE_AFTER보다 길어야 한다")
	count := func(n int) bool { return n >= 1 && n <= 20 }
	l.check(count(c.FireCount), "FIRE_COUNT", "1~20")
	l.check(count(c.RecoverCount), "RECOVER_COUNT", "1~20")
	percent := func(f float64) bool { return f >= 1 && f <= 100 }
	l.check(percent(c.NodeCPUHighPercent), "NODE_CPU_HIGH_PERCENT", "1~100")
	l.check(percent(c.NodeMemoryHighPercent), "NODE_MEMORY_HIGH_PERCENT", "1~100")
	l.check(c.PodCPUHighMillicores > 0, "POD_CPU_HIGH_MILLICORES", "0보다 커야 한다")
	l.check(c.ProbeLatencyHighMs > 0, "PROBE_LATENCY_HIGH_MS", "0보다 커야 한다")
	l.check(c.NodeRTTHighMs > 0, "NODE_RTT_HIGH_MS", "0보다 커야 한다")
	l.check(c.IncidentHistory >= 1 && c.IncidentHistory <= 10000, "INCIDENT_HISTORY", "1~10000")
	l.check(c.GRPCPort >= 1 && c.GRPCPort <= 65535, "GRPC_PORT", "1~65535")
	return c, errors.Join(l.errs...)
}
