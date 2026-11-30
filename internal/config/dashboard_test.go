package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// dashboardEnv는 필수 값(COLLECTOR_ADDR, DETECTOR_ADDR)에 over를 덮어쓴 getenv를 만든다.
func dashboardEnv(over map[string]string) func(string) string {
	m := map[string]string{"COLLECTOR_ADDR": "collector:9000", "DETECTOR_ADDR": "detector:9000"}
	for k, v := range over {
		m[k] = v
	}
	return func(k string) string { return m[k] }
}

func TestLoadDashboardDefaults(t *testing.T) {
	got, err := LoadDashboard(dashboardEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := DashboardConfig{
		CollectorAddr: "collector:9000", DetectorAddr: "detector:9000",
		RefreshInterval: 5 * time.Second, QueryTimeout: 2 * time.Second, StateStaleAfter: 15 * time.Second,
		HTTPPort:  8080,
		EdgeRTTMs: 100, EdgeConsecutive: 3, EdgeStaleAfter: 20 * time.Second, TopologyNamespace: "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestLoadDashboardValues(t *testing.T) {
	got, err := LoadDashboard(dashboardEnv(map[string]string{
		"REFRESH_INTERVAL": "10s", "QUERY_TIMEOUT": "4s", "STATE_STALE_AFTER": "1m", "HTTP_PORT": "9090",
		"EDGE_RTT_MS": "150.5", "EDGE_CONSECUTIVE": "5", "EDGE_STALE_AFTER": "30s", "TOPOLOGY_NAMESPACE": " boutique ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := DashboardConfig{
		CollectorAddr: "collector:9000", DetectorAddr: "detector:9000",
		RefreshInterval: 10 * time.Second, QueryTimeout: 4 * time.Second, StateStaleAfter: time.Minute,
		HTTPPort:  9090,
		EdgeRTTMs: 150.5, EdgeConsecutive: 5, EdgeStaleAfter: 30 * time.Second, TopologyNamespace: "boutique",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestLoadDashboardInvalid(t *testing.T) {
	tests := []struct {
		name string
		over map[string]string
		want []string // 오류에 들어 있어야 하는 환경 변수 이름
	}{
		{"필수 값 누락", map[string]string{"COLLECTOR_ADDR": "", "DETECTOR_ADDR": ""}, []string{"COLLECTOR_ADDR", "DETECTOR_ADDR"}},
		{"포트 없는 주소", map[string]string{"DETECTOR_ADDR": "detector"}, []string{"DETECTOR_ADDR"}},
		// HTML 자동 갱신은 초 단위로만 적을 수 있다.
		{"초 단위가 아닌 갱신 주기", map[string]string{"REFRESH_INTERVAL": "5500ms"}, []string{"REFRESH_INTERVAL"}},
		{"갱신 주기 상한 초과", map[string]string{"REFRESH_INTERVAL": "6m"}, []string{"REFRESH_INTERVAL"}},
		// 두 조회를 차례로 하므로 제한 시간의 두 배가 갱신 주기보다 짧아야 한다.
		{"조회 제한 시간 두 배 = 갱신 주기", map[string]string{"QUERY_TIMEOUT": "2500ms"}, []string{"QUERY_TIMEOUT"}},
		{"조회 제한 시간 0", map[string]string{"QUERY_TIMEOUT": "0s"}, []string{"QUERY_TIMEOUT"}},
		{"오래된 판정 기준 0", map[string]string{"STATE_STALE_AFTER": "0s"}, []string{"STATE_STALE_AFTER"}},
		{"포트 범위 초과", map[string]string{"HTTP_PORT": "70000"}, []string{"HTTP_PORT"}},
		// 서비스 토폴로지 선 판정
		{"지연 기준 0", map[string]string{"EDGE_RTT_MS": "0"}, []string{"EDGE_RTT_MS"}},
		{"지연 기준이 숫자가 아님", map[string]string{"EDGE_RTT_MS": "NaN"}, []string{"EDGE_RTT_MS"}},
		{"연속 횟수 0", map[string]string{"EDGE_CONSECUTIVE": "0"}, []string{"EDGE_CONSECUTIVE"}},
		{"연속 횟수 상한 초과", map[string]string{"EDGE_CONSECUTIVE": "21"}, []string{"EDGE_CONSECUTIVE"}},
		{"관측 없음 기준 0", map[string]string{"EDGE_STALE_AFTER": "0s"}, []string{"EDGE_STALE_AFTER"}},
		{"관측 없음 기준에 단위 없음", map[string]string{"EDGE_STALE_AFTER": "20"}, []string{"EDGE_STALE_AFTER"}},
		// namespace는 하나만, Kubernetes 이름 형식으로 적는다.
		{"namespace 대문자", map[string]string{"TOPOLOGY_NAMESPACE": "Boutique"}, []string{"TOPOLOGY_NAMESPACE"}},
		{"namespace 여러 개", map[string]string{"TOPOLOGY_NAMESPACE": "a,b"}, []string{"TOPOLOGY_NAMESPACE"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadDashboard(dashboardEnv(tt.over))
			if err == nil {
				t.Fatal("오류가 없다")
			}
			lines := strings.Split(err.Error(), "\n")
			if len(lines) != len(tt.want) {
				t.Errorf("오류 %d건, 기대 %d건:\n%v", len(lines), len(tt.want), err)
			}
			for _, name := range tt.want {
				if !strings.Contains(err.Error(), name+"=") {
					t.Errorf("%s 오류가 없다:\n%v", name, err)
				}
			}
		})
	}
}
