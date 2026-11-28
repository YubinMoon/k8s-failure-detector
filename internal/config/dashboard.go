package config

import (
	"errors"
	"net"
	"time"
)

// DashboardConfig는 Dashboard의 실행 설정이다.
type DashboardConfig struct {
	CollectorAddr string // Collector gRPC 주소 host:port (필수)
	DetectorAddr  string // Detection Engine gRPC 주소 host:port (필수)

	RefreshInterval time.Duration // 화면 자동 갱신 주기 (기본 5s, 초 단위)
	QueryTimeout    time.Duration // Detection Engine·Collector 조회 제한 시간, 각각 적용 (기본 2s)
	StateStaleAfter time.Duration // 판정 시각이 이보다 오래되면 "판정이 오래됨"을 알린다 (기본 15s)

	HTTPPort int // 브라우저가 접속하는 HTTP 포트 (기본 8080)
}

// LoadDashboard는 getenv(운영에서는 os.Getenv)로 환경 변수를 읽어 기본값을 적용하고 검증한다.
// 잘못된 항목을 모두 모아 하나의 error로 돌려준다.
func LoadDashboard(getenv func(string) string) (DashboardConfig, error) {
	l := &loader{getenv: getenv}
	c := DashboardConfig{
		CollectorAddr:   l.str("COLLECTOR_ADDR", ""),
		DetectorAddr:    l.str("DETECTOR_ADDR", ""),
		RefreshInterval: l.dur("REFRESH_INTERVAL", 5*time.Second),
		QueryTimeout:    l.dur("QUERY_TIMEOUT", 2*time.Second),
		StateStaleAfter: l.dur("STATE_STALE_AFTER", 15*time.Second),
		HTTPPort:        l.num("HTTP_PORT", 8080),
	}

	// 필수 값이 비어 있으면 str이 이미 오류를 남겼으므로 형식은 값이 있을 때만 본다.
	addrs := []struct{ name, value string }{{"COLLECTOR_ADDR", c.CollectorAddr}, {"DETECTOR_ADDR", c.DetectorAddr}}
	for _, a := range addrs {
		if a.value != "" {
			host, port, err := net.SplitHostPort(a.value)
			l.check(err == nil && host != "" && port != "", a.name, "host:port 형식이어야 한다")
		}
	}
	// HTML 자동 갱신(<meta http-equiv="refresh">)은 초 단위로만 적을 수 있다.
	r := c.RefreshInterval
	l.check(r >= time.Second && r <= 5*time.Minute && r%time.Second == 0, "REFRESH_INTERVAL", "1s~5m, 초 단위")
	// 두 조회를 차례로 하므로, 한 요청(최대 제한 시간 두 배)이 갱신 주기를 넘기지 않게 한다.
	l.check(c.QueryTimeout > 0 && 2*c.QueryTimeout < c.RefreshInterval, "QUERY_TIMEOUT", "0 초과, 두 배가 REFRESH_INTERVAL 미만")
	l.check(c.StateStaleAfter > 0, "STATE_STALE_AFTER", "0보다 커야 한다")
	l.check(c.HTTPPort >= 1 && c.HTTPPort <= 65535, "HTTP_PORT", "1~65535")
	return c, errors.Join(l.errs...)
}
