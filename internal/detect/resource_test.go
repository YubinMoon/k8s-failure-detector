package detect

import (
	"slices"
	"testing"
)

// 노드 CPU가 3회 연속 기준 이상이면 열고, 3회 연속 정상이면 닫는다.
func TestNodeCPUHigh(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	cpu := []float64{95, 95, 95, 20, 20, 20} // 0s~25s
	var st State
	for i, v := range cpu {
		sec := i * 5
		f.cycle(sec, nodeIn{name: "node-a", cpu: f64(v)}, nodeIn{name: "node-b"})
		st = e.evaluate(&f.resp, at(sec))
		inc := findIncident(st, RuleCPUHigh, "node:node-a")
		switch sec {
		case 5:
			if inc != nil {
				t.Fatalf("위반 2회에 열렸다: %+v", inc)
			}
		case 10:
			if inc == nil || inc.State != Firing || inc.Severity != Warning {
				t.Fatalf("위반 3회에 열리지 않았다: %+v", inc)
			}
			if !inc.StartedAt.Equal(at(0)) || !inc.DetectedAt.Equal(at(10)) {
				t.Errorf("started_at = %v, detected_at = %v", inc.StartedAt, inc.DetectedAt)
			}
			if inc.Evidence.Source != "procfs" || inc.Evidence.Required != 3 || *inc.Evidence.Threshold != 90 || len(inc.Evidence.Samples) != 3 {
				t.Errorf("근거가 다르다: %+v", inc.Evidence)
			}
			if n := findNode(st, "node-a"); n.Status != StatusWarn {
				t.Errorf("노드 상태 = %s, 기대 WARN", n.Status)
			}
		case 20:
			if inc.State != Firing {
				t.Errorf("정상 2회에 닫혔다")
			}
		case 25:
			if inc.State != Resolved || !inc.RecoveredAt.Equal(at(25)) || inc.RecoveryEvidence == nil {
				t.Errorf("정상 3회에 닫히지 않았다: %+v", inc)
			}
		}
	}
	if n := findNode(st, "node-a"); n.Status != StatusUp {
		t.Errorf("복구 뒤 노드 상태 = %s, 기대 UP", n.Status)
	}
	if findIncident(st, RuleCPUHigh, "node:node-b") != nil {
		t.Error("정상 노드에 장애가 열렸다")
	}
}

func TestNodeMemoryHigh(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	var st State
	for sec := 0; sec <= 10; sec += 5 {
		f.cycle(sec, nodeIn{name: "node-a", mem: f64(91)})
		st = e.evaluate(&f.resp, at(sec))
	}
	inc := findIncident(st, RuleMemoryHigh, "node:node-a")
	if inc == nil || inc.State != Firing || inc.Evidence.Metric != "node_memory_percent" {
		t.Fatalf("메모리 장애가 열리지 않았다: %+v", inc)
	}
}

// Pod CPU 장애는 서비스 단위로 열고, Pod가 다시 만들어져도 같은 장애가 유지되다가 새 Pod가 정상이면 닫힌다.
func TestServiceCPUHighSurvivesPodChange(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	// 180m/200m = 90% ≥ 80%. limit 없는 두 번째 컨테이너는 판정에서 빠진다.
	hot := podIn{pod: "cart-1", svc: "cartservice", ctrs: []ctrIn{{cpu: f64(180), limit: f64(200)}, {cpu: f64(5)}}}
	fresh := podIn{pod: "cart-2", svc: "cartservice"} // 10m/200m = 5%
	const target = "service:shop/cartservice"
	var st State
	for sec := 0; sec <= 10; sec += 5 {
		f.cycle(sec, nodeIn{name: "node-a", pods: []podIn{hot}})
		st = e.evaluate(&f.resp, at(sec))
	}
	inc := findIncident(st, RuleCPUHigh, target)
	if inc == nil || inc.State != Firing || inc.Evidence.Source != "cgroup" ||
		inc.Evidence.Metric != "pod_cpu_limit_percent" || *inc.Evidence.Threshold != 80 {
		t.Fatalf("서비스 CPU 장애가 열리지 않았다: %+v", inc)
	}
	if v := inc.Evidence.Samples[0].Value; v == nil || *v != 90 {
		t.Errorf("근거 샘플 값 = %v, 기대 90 (%%)", deref(v))
	}
	if !slices.Contains(inc.Affected, "node:node-a") || !slices.Contains(inc.Affected, target) {
		t.Errorf("영향 대상에 서비스와 노드가 있어야 한다: %v", inc.Affected)
	}
	if s := findService(st, "shop/cartservice"); s.Status != StatusWarn {
		t.Errorf("서비스 상태 = %s, 기대 WARN", s.Status)
	}

	// cart-1이 사라지고 cart-2가 생긴다. 정상 샘플이 3개 쌓이기 전에는 유지된다.
	for sec := 15; sec <= 25; sec += 5 {
		f.cycle(sec, nodeIn{name: "node-a", pods: []podIn{fresh}})
		st = e.evaluate(&f.resp, at(sec))
		inc = findIncident(st, RuleCPUHigh, target)
		if sec < 25 && inc.State != Firing {
			t.Fatalf("%ds: 새 Pod 정상 샘플이 부족한데 닫혔다", sec)
		}
	}
	if inc.State != Resolved {
		t.Errorf("새 Pod가 3회 정상인데 닫히지 않았다: %+v", inc)
	}
	if n := len(st.Incidents); n != 1 {
		t.Errorf("장애 %d개, 기대 1개 (Pod별로 열지 않음)", n)
	}
}

// CPU limit이 없는 Pod는 사용량이 커도 서비스 CPU 규칙으로 판정하지 않는다.
func TestServiceCPUNoLimitNotJudged(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	busy := podIn{pod: "load-1", svc: "loadgenerator", ctrs: []ctrIn{{cpu: f64(2000)}}}
	st := run(e, &f, 0, 20, nodeIn{name: "node-a", pods: []podIn{busy}})
	if inc := findIncident(st, RuleCPUHigh, "service:shop/loadgenerator"); inc != nil {
		t.Errorf("limit 없는 Pod에 CPU 장애가 열렸다: %+v", inc)
	}
}
