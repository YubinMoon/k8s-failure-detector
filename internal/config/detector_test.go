package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// detectorEnv는 필수 값(COLLECTOR_ADDR)에 over를 덮어쓴 getenv를 만든다.
func detectorEnv(over map[string]string) func(string) string {
	m := map[string]string{"COLLECTOR_ADDR": "collector.monitoring.svc.cluster.local:9000"}
	for k, v := range over {
		m[k] = v
	}
	return func(k string) string { return m[k] }
}

func TestLoadDetectorDefaults(t *testing.T) {
	got, err := LoadDetector(detectorEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := DetectorConfig{
		CollectorAddr: "collector.monitoring.svc.cluster.local:9000",
		EvalInterval:  5 * time.Second, Lookback: 60 * time.Second,
		QueryTimeout: 3 * time.Second, StaleAfter: 20 * time.Second,
		FireCount: 3, RecoverCount: 3,
		NodeCPUHighPercent: 90, NodeMemoryHighPercent: 90, PodCPUHighPercent: 80,
		ProbeLatencyHighMs: 100, NodeRTTHighMs: 50,
		TargetNamespaces: nil,
		IncidentHistory:  100,
		GRPCPort:         9000,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestLoadDetectorValues(t *testing.T) {
	got, err := LoadDetector(detectorEnv(map[string]string{
		"EVAL_INTERVAL": "10s", "LOOKBACK": "2m", "QUERY_TIMEOUT": "9s", "STALE_AFTER": "30s",
		"FIRE_COUNT": "1", "RECOVER_COUNT": "20",
		"NODE_CPU_HIGH_PERCENT": "100", "NODE_MEMORY_HIGH_PERCENT": "1", "POD_CPU_HIGH_PERCENT": "75.5",
		"PROBE_LATENCY_HIGH_MS": "250", "NODE_RTT_HIGH_MS": "12.5",
		"TARGET_NAMESPACES": " online-boutique, default ,",
		"INCIDENT_HISTORY":  "5",
		"GRPC_PORT":         "9100",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := DetectorConfig{
		CollectorAddr: "collector.monitoring.svc.cluster.local:9000",
		EvalInterval:  10 * time.Second, Lookback: 2 * time.Minute,
		QueryTimeout: 9 * time.Second, StaleAfter: 30 * time.Second,
		FireCount: 1, RecoverCount: 20,
		NodeCPUHighPercent: 100, NodeMemoryHighPercent: 1, PodCPUHighPercent: 75.5,
		ProbeLatencyHighMs: 250, NodeRTTHighMs: 12.5,
		TargetNamespaces: []string{"online-boutique", "default"},
		IncidentHistory:  5,
		GRPCPort:         9100,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestLoadDetectorInvalid(t *testing.T) {
	tests := []struct {
		name string
		over map[string]string
		want []string // 오류에 들어 있어야 하는 환경 변수 이름
	}{
		{"필수 값 누락", map[string]string{"COLLECTOR_ADDR": ""}, []string{"COLLECTOR_ADDR"}},
		{"포트 없는 주소", map[string]string{"COLLECTOR_ADDR": "collector"}, []string{"COLLECTOR_ADDR"}},
		{"단위 없는 주기", map[string]string{"EVAL_INTERVAL": "5"}, []string{"EVAL_INTERVAL"}},
		{"주기 상한 초과", map[string]string{"EVAL_INTERVAL": "6m"}, []string{"EVAL_INTERVAL"}},
		// 조회가 다음 판정 주기를 넘기지 않아야 한다.
		{"조회 제한 시간 = 판정 주기", map[string]string{"QUERY_TIMEOUT": "5s"}, []string{"QUERY_TIMEOUT"}},
		{"조회 제한 시간 0", map[string]string{"QUERY_TIMEOUT": "0s"}, []string{"QUERY_TIMEOUT"}},
		{"오래된 샘플 기준 0", map[string]string{"STALE_AFTER": "0s"}, []string{"STALE_AFTER"}},
		{"조회 구간 = 오래된 샘플 기준", map[string]string{"LOOKBACK": "20s"}, []string{"LOOKBACK"}},
		{"연속 횟수 0", map[string]string{"FIRE_COUNT": "0"}, []string{"FIRE_COUNT"}},
		{"연속 횟수 상한 초과", map[string]string{"RECOVER_COUNT": "21"}, []string{"RECOVER_COUNT"}},
		{"백분율 0", map[string]string{"NODE_CPU_HIGH_PERCENT": "0"}, []string{"NODE_CPU_HIGH_PERCENT"}},
		{"백분율 상한 초과", map[string]string{"NODE_MEMORY_HIGH_PERCENT": "100.5"}, []string{"NODE_MEMORY_HIGH_PERCENT"}},
		{"숫자가 아닌 기준값", map[string]string{"POD_CPU_HIGH_PERCENT": "high"}, []string{"POD_CPU_HIGH_PERCENT"}},
		{"Pod CPU 백분율 상한 초과", map[string]string{"POD_CPU_HIGH_PERCENT": "101"}, []string{"POD_CPU_HIGH_PERCENT"}},
		{"기준값 0", map[string]string{"PROBE_LATENCY_HIGH_MS": "0"}, []string{"PROBE_LATENCY_HIGH_MS"}},
		{"기준값 음수", map[string]string{"NODE_RTT_HIGH_MS": "-1"}, []string{"NODE_RTT_HIGH_MS"}},
		{"기준값 무한대", map[string]string{"NODE_RTT_HIGH_MS": "Inf"}, []string{"NODE_RTT_HIGH_MS"}},
		{"보관 개수 0", map[string]string{"INCIDENT_HISTORY": "0"}, []string{"INCIDENT_HISTORY"}},
		{"포트 범위 초과", map[string]string{"GRPC_PORT": "70000"}, []string{"GRPC_PORT"}},
		{
			"여러 오류 함께 보고",
			map[string]string{"COLLECTOR_ADDR": "", "FIRE_COUNT": "x", "GRPC_PORT": "0"},
			[]string{"COLLECTOR_ADDR", "FIRE_COUNT", "GRPC_PORT"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadDetector(detectorEnv(tt.over))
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
