package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// env는 필수 4개에 over를 덮어쓴 getenv를 만든다.
func env(over map[string]string) func(string) string {
	m := map[string]string{
		"NODE_NAME":      "node-a",
		"POD_NAME":       "agent-x",
		"POD_NAMESPACE":  "monitoring",
		"COLLECTOR_ADDR": "collector.monitoring.svc.cluster.local:9000",
	}
	for k, v := range over {
		m[k] = v
	}
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	got, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		NodeName: "node-a", PodName: "agent-x", PodNamespace: "monitoring",
		CollectorAddr:   "collector.monitoring.svc.cluster.local:9000",
		CollectInterval: 5 * time.Second, ProbeTimeout: 2 * time.Second,
		HeartbeatInterval: 5 * time.Second, SendInterval: 5 * time.Second,
		CollectorTimeout: 3 * time.Second, SendBackoffMax: 30 * time.Second, K8sSyncTimeout: 10 * time.Second,
		QueueCapacity: 120, BatchMaxReports: 20,
		ServiceLabel: "app", AgentSelector: "app.kubernetes.io/name=monitoring-agent",
		NodeIfaceExclude: []string{"lo", "veth"},
		HTTPPort:         8080, GRPCPort: 9090,
		HostProc: "/host/proc", HostCgroup: "/host/sys/fs/cgroup",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestLoadInvalid(t *testing.T) {
	tests := []struct {
		name string
		over map[string]string
		want []string // 오류에 들어 있어야 하는 환경 변수 이름
	}{
		{"필수 값 누락", map[string]string{"NODE_NAME": "", "COLLECTOR_ADDR": ""}, []string{"NODE_NAME", "COLLECTOR_ADDR"}},
		{"단위 없는 주기", map[string]string{"COLLECT_INTERVAL": "5"}, []string{"COLLECT_INTERVAL"}},
		// 주기에 기대는 항목(COLLECTOR_TIMEOUT)도 함께 보고된다.
		{"음수 주기", map[string]string{"HEARTBEAT_INTERVAL": "-5s"}, []string{"HEARTBEAT_INTERVAL", "COLLECTOR_TIMEOUT"}},
		{"주기 상한 초과", map[string]string{"SEND_INTERVAL": "6m", "SEND_BACKOFF_MAX": "6m"}, []string{"SEND_INTERVAL"}},
		{"Probe 제한 시간 = 주기", map[string]string{"PROBE_TIMEOUT": "5s"}, []string{"PROBE_TIMEOUT"}},
		{"Probe 제한 시간 0", map[string]string{"PROBE_TIMEOUT": "0s"}, []string{"PROBE_TIMEOUT"}},
		{"Collector 제한 시간 = 전송 주기", map[string]string{"COLLECTOR_TIMEOUT": "5s"}, []string{"COLLECTOR_TIMEOUT"}},
		{"Collector 제한 시간 ≥ Heartbeat 주기", map[string]string{"HEARTBEAT_INTERVAL": "2s"}, []string{"COLLECTOR_TIMEOUT"}},
		{"재시도 상한 < 전송 주기", map[string]string{"SEND_BACKOFF_MAX": "4s"}, []string{"SEND_BACKOFF_MAX"}},
		{"묶음 > 큐", map[string]string{"QUEUE_CAPACITY": "10"}, []string{"BATCH_MAX_REPORTS"}},
		{"큐 0", map[string]string{"QUEUE_CAPACITY": "0"}, []string{"QUEUE_CAPACITY", "BATCH_MAX_REPORTS"}},
		{"정수가 아닌 수", map[string]string{"QUEUE_CAPACITY": "many"}, []string{"QUEUE_CAPACITY"}},
		{"같은 포트", map[string]string{"GRPC_PORT": "8080"}, []string{"GRPC_PORT"}},
		{"포트 범위 초과", map[string]string{"HTTP_PORT": "70000"}, []string{"HTTP_PORT"}},
		{"포트 없는 주소", map[string]string{"COLLECTOR_ADDR": "collector"}, []string{"COLLECTOR_ADDR"}},
		{"host 없는 주소", map[string]string{"COLLECTOR_ADDR": ":9000"}, []string{"COLLECTOR_ADDR"}},
		{"상대 경로", map[string]string{"HOST_PROC": "proc", "HOST_CGROUP": "./cgroup"}, []string{"HOST_PROC", "HOST_CGROUP"}},
		{"동기화 대기 상한 초과", map[string]string{"K8S_SYNC_TIMEOUT": "6m"}, []string{"K8S_SYNC_TIMEOUT"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(env(tt.over))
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

func TestLoadNodeIfaceExclude(t *testing.T) {
	for value, want := range map[string][]string{
		"lo, veth ,": {"lo", "veth"},
		",":          nil,
	} {
		c, err := Load(env(map[string]string{"NODE_IFACE_EXCLUDE": value}))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(c.NodeIfaceExclude, want) {
			t.Errorf("%q → %v, 기대 %v", value, c.NodeIfaceExclude, want)
		}
	}
}
