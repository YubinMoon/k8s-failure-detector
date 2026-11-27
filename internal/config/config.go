// Package config는 환경 변수에서 Agent 설정을 읽고 검증한다.
package config

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	NodeName, PodName, PodNamespace string
	CollectorAddr                   string

	CollectInterval, ProbeTimeout       time.Duration
	HeartbeatInterval, CollectorTimeout time.Duration

	QueueCapacity int

	ServiceLabel, AgentSelector string
	NodeIfaceExclude            []string

	GRPCPort             int
	HostProc, HostCgroup string
}

type loader struct {
	getenv func(string) string
	errs   []error
}

// check는 ok가 아니면 name의 오류를 기록한다.
func (l *loader) check(ok bool, name, want string) {
	if !ok {
		l.errs = append(l.errs, fmt.Errorf("%s=%q: %s", name, l.getenv(name), want))
	}
}

// str은 값이 비어 있으면 def를 쓴다. def도 비어 있으면 필수 항목이다.
func (l *loader) str(name, def string) string {
	v := l.getenv(name)
	if v == "" {
		v = def
	}
	l.check(v != "", name, "비어 있으면 안 된다")
	return v
}

// 아래 두 함수는 해석에 실패하면 오류를 기록하고 def를 돌려준다(뒤따르는 범위 검사가 같은 항목을 다시 보고하지 않게).
func (l *loader) dur(name string, def time.Duration) time.Duration {
	v := l.getenv(name)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	l.check(err == nil, name, "단위가 있는 시간이어야 한다(예: 5s, 500ms)")
	if err != nil {
		return def
	}
	return d
}

func (l *loader) num(name string, def int) int {
	v := l.getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	l.check(err == nil, name, "정수여야 한다")
	if err != nil {
		return def
	}
	return n
}

// Load는 getenv(운영에서는 os.Getenv)로 환경 변수를 읽어 기본값을 적용하고 검증한다.
// 잘못된 항목을 모두 모아 하나의 error로 돌려준다.
func Load(getenv func(string) string) (Config, error) {
	l := &loader{getenv: getenv}
	c := Config{
		NodeName:          l.str("NODE_NAME", ""),
		PodName:           l.str("POD_NAME", ""),
		PodNamespace:      l.str("POD_NAMESPACE", ""),
		CollectorAddr:     l.str("COLLECTOR_ADDR", ""),
		CollectInterval:   l.dur("COLLECT_INTERVAL", 5*time.Second),
		ProbeTimeout:      l.dur("PROBE_TIMEOUT", 2*time.Second),
		HeartbeatInterval: l.dur("HEARTBEAT_INTERVAL", 5*time.Second),
		CollectorTimeout:  l.dur("COLLECTOR_TIMEOUT", 3*time.Second),
		QueueCapacity:     l.num("QUEUE_CAPACITY", 120),
		ServiceLabel:      l.str("SERVICE_LABEL", "app"),
		AgentSelector:     l.str("AGENT_SELECTOR", "app.kubernetes.io/name=monitoring-agent"),
		GRPCPort:          l.num("GRPC_PORT", 9090),
		HostProc:          l.str("HOST_PROC", "/host/proc"),
		HostCgroup:        l.str("HOST_CGROUP", "/host/sys/fs/cgroup"),
	}
	// 빈 목록은 ","처럼 구분자만 적어 지정한다. getenv로는 빈 값과 미설정을 구분할 수 없어 빈 값에는 기본값을 쓴다.
	for _, p := range strings.Split(l.str("NODE_IFACE_EXCLUDE", "lo,veth"), ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			c.NodeIfaceExclude = append(c.NodeIfaceExclude, p)
		}
	}

	if c.CollectorAddr != "" {
		host, port, err := net.SplitHostPort(c.CollectorAddr)
		l.check(err == nil && host != "" && port != "", "COLLECTOR_ADDR", "host:port 형식이어야 한다")
	}
	interval := func(d time.Duration) bool { return d >= time.Second && d <= 5*time.Minute }
	l.check(interval(c.CollectInterval), "COLLECT_INTERVAL", "1s~5m")
	l.check(interval(c.HeartbeatInterval), "HEARTBEAT_INTERVAL", "1s~5m")
	l.check(c.ProbeTimeout > 0 && c.ProbeTimeout < c.CollectInterval, "PROBE_TIMEOUT", "0 초과, COLLECT_INTERVAL 미만")
	// 보고는 수집 루프 안에서 보내므로, Collector 호출이 수집 주기보다 길면 주기가 계속 밀린다.
	l.check(c.CollectorTimeout > 0 && c.CollectorTimeout < c.CollectInterval && c.CollectorTimeout < c.HeartbeatInterval,
		"COLLECTOR_TIMEOUT", "0 초과, COLLECT_INTERVAL·HEARTBEAT_INTERVAL 미만")
	l.check(c.QueueCapacity >= 1 && c.QueueCapacity <= 10000, "QUEUE_CAPACITY", "1~10000")
	l.check(c.GRPCPort >= 1 && c.GRPCPort <= 65535, "GRPC_PORT", "1~65535")
	l.check(filepath.IsAbs(c.HostProc), "HOST_PROC", "절대 경로여야 한다")
	l.check(filepath.IsAbs(c.HostCgroup), "HOST_CGROUP", "절대 경로여야 한다")
	return c, errors.Join(l.errs...)
}
