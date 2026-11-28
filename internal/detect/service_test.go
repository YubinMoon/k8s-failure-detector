package detect

import (
	"strings"
	"testing"
)

const cartID, cartTarget = "shop/cartservice", "service:shop/cartservice"

func cart(pod string, p podIn) podIn {
	p.pod, p.svc = pod, "cartservice"
	return p
}

// 결과와 ready 값으로 원인을 나누고, 인스턴스가 모두 실패하면 critical로 연다.
func TestServiceUnavailableCause(t *testing.T) {
	tests := []struct {
		name   string
		in     podIn
		title  string
		result string // 상태 이유에 들어갈 결과
	}{
		{"거부는 서비스 중단", podIn{result: refusedResult}, "cartservice 서비스 중단", "REFUSED"},
		{"timeout과 ready=false는 응답 없음", podIn{result: timeoutResult, notReady: true}, "cartservice 서비스 중단 (응답 없음)", "TIMEOUT"},
		{"timeout과 ready=true는 통신 실패", podIn{result: timeoutResult}, "cartservice 통신 실패", "TIMEOUT"},
		{"그 밖의 오류는 서비스 중단", podIn{result: errorResult}, "cartservice 서비스 중단", "ERROR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := NewEngine(testConfig(), nil, nil)
			var f fixture
			pod := cart("cart-1", tt.in)
			st := run(e, &f, 0, 5, nodeIn{name: "node-a", pods: []podIn{pod}})
			if findIncident(st, RuleServiceUnavailable, cartTarget) != nil {
				t.Fatal("실패 2회에 열렸다")
			}
			st = run(e, &f, 10, 10, nodeIn{name: "node-a", pods: []podIn{pod}})
			inc := findIncident(st, RuleServiceUnavailable, cartTarget)
			if inc == nil || inc.Severity != Critical || inc.Title != tt.title {
				t.Fatalf("장애 = %+v, 기대 critical %q", inc, tt.title)
			}
			if inc.Evidence.Source != "agent_probe" || inc.Evidence.Threshold != nil || inc.Evidence.Required != 3 {
				t.Errorf("근거가 다르다: %+v", inc.Evidence)
			}
			s := findService(st, cartID)
			if s.Status != StatusDown || !strings.Contains(s.Reason, tt.result) {
				t.Errorf("서비스 상태 = %s %q, 기대 DOWN과 %s", s.Status, s.Reason, tt.result)
			}
			if in := s.Instances[0]; in.State != InstanceFailing || in.ProbeResult != strings.ToLower(tt.result) {
				t.Errorf("인스턴스 = %+v", in)
			}
		})
	}
}

// 원인 분류는 주기마다 최신 샘플로 다시 정하고, 바뀌면 같은 장애에 변경 기록을 남긴다.
func TestServiceUnavailableCauseChanges(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	run(e, &f, 0, 10, nodeIn{name: "node-a", pods: []podIn{cart("cart-1", podIn{result: timeoutResult})}})
	st := run(e, &f, 15, 15, nodeIn{name: "node-a", pods: []podIn{cart("cart-1", podIn{result: timeoutResult, notReady: true})}})
	inc := findIncident(st, RuleServiceUnavailable, cartTarget)
	if inc.ID != 1 || inc.Title != "cartservice 서비스 중단 (응답 없음)" || len(inc.Changes) != 1 {
		t.Errorf("ready가 바뀌면 같은 장애의 원인이 바뀌어야 한다: %+v", inc)
	}
}

// 일부 인스턴스 실패는 warning, 전체 실패가 되면 같은 장애가 critical로 바뀌고, 모두 정상이면 닫힌다.
func TestServiceUnavailablePartialToFull(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	fail := podIn{result: timeoutResult}
	st := run(e, &f, 0, 10,
		nodeIn{name: "node-a", pods: []podIn{cart("cart-1", fail)}},
		nodeIn{name: "node-b", pods: []podIn{cart("cart-2", podIn{})}})
	inc := findIncident(st, RuleServiceUnavailable, cartTarget)
	if inc == nil || inc.Severity != Warning || inc.Title != "cartservice 일부 인스턴스 통신 실패" {
		t.Fatalf("일부 실패 장애 = %+v", inc)
	}
	if s := findService(st, cartID); s.Status != StatusWarn {
		t.Errorf("서비스 상태 = %s, 기대 WARN", s.Status)
	}

	// cart-2도 실패한다. 실패 2회까지는 pending이라 warning을 유지한다.
	st = run(e, &f, 15, 20,
		nodeIn{name: "node-a", pods: []podIn{cart("cart-1", fail)}},
		nodeIn{name: "node-b", pods: []podIn{cart("cart-2", fail)}})
	if inc = findIncident(st, RuleServiceUnavailable, cartTarget); inc.Severity != Warning {
		t.Fatalf("pending이 있는데 심각도가 바뀌었다: %+v", inc)
	}
	st = run(e, &f, 25, 25,
		nodeIn{name: "node-a", pods: []podIn{cart("cart-1", fail)}},
		nodeIn{name: "node-b", pods: []podIn{cart("cart-2", fail)}})
	inc = findIncident(st, RuleServiceUnavailable, cartTarget)
	if inc.ID != 1 || inc.Severity != Critical || len(inc.Changes) != 1 || inc.Changes[0].Severity != Critical {
		t.Fatalf("같은 장애가 critical로 바뀌어야 한다: %+v", inc)
	}
	if s := findService(st, cartID); s.Status != StatusDown {
		t.Errorf("서비스 상태 = %s, 기대 DOWN", s.Status)
	}

	st = run(e, &f, 30, 40,
		nodeIn{name: "node-a", pods: []podIn{cart("cart-1", podIn{})}},
		nodeIn{name: "node-b", pods: []podIn{cart("cart-2", podIn{})}})
	inc = findIncident(st, RuleServiceUnavailable, cartTarget)
	if inc.State != Resolved || !inc.RecoveredAt.Equal(at(40)) || inc.RecoveryEvidence == nil {
		t.Errorf("모두 정상인데 닫히지 않았다: %+v", inc)
	}
	if s := findService(st, cartID); s.Status != StatusUp {
		t.Errorf("서비스 상태 = %s, 기대 UP", s.Status)
	}
}

// 실패한 Pod가 새 Pod로 바뀌면, 새 Pod가 healthy가 될 때 닫힌다.
func TestServiceUnavailablePodRecreated(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	run(e, &f, 0, 10, nodeIn{name: "node-a", pods: []podIn{cart("cart-1", podIn{result: refusedResult})}})
	st := run(e, &f, 15, 20, nodeIn{name: "node-a", pods: []podIn{cart("cart-2", podIn{})}})
	if inc := findIncident(st, RuleServiceUnavailable, cartTarget); inc.State != Firing {
		t.Fatalf("새 Pod가 pending인데 닫혔다: %+v", inc)
	}
	s := findService(st, cartID)
	if len(s.Instances) != 1 || s.Instances[0].Pod != "shop/cart-2" || s.Instances[0].State != InstancePending {
		t.Errorf("인스턴스는 마지막 보고의 Pod여야 한다: %+v", s.Instances)
	}
	st = run(e, &f, 25, 25, nodeIn{name: "node-a", pods: []podIn{cart("cart-2", podIn{})}})
	if inc := findIncident(st, RuleServiceUnavailable, cartTarget); inc.State != Resolved {
		t.Errorf("새 Pod가 healthy인데 닫히지 않았다: %+v", inc)
	}
}

// 알려진 서비스가 STALE_AFTER 넘게 어느 보고에도 나오지 않으면 critical로 연다.
func TestServiceNoInstances(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	run(e, &f, 0, 10, nodeIn{name: "node-a", pods: []podIn{cart("cart-1", podIn{})}})
	st := run(e, &f, 15, 30, nodeIn{name: "node-a"}) // 마지막 관측 at(10)에서 20s: 아직 열지 않음
	if findIncident(st, RuleServiceUnavailable, cartTarget) != nil {
		t.Fatal("STALE_AFTER 안인데 열렸다")
	}
	st = run(e, &f, 35, 35, nodeIn{name: "node-a"})
	inc := findIncident(st, RuleServiceUnavailable, cartTarget)
	if inc == nil || inc.Severity != Critical || !strings.Contains(inc.Title, "실행 중인 인스턴스 없음") {
		t.Fatalf("인스턴스 없음 장애 = %+v", inc)
	}
	if s := findService(st, cartID); s.Status != StatusDown || len(s.Instances) != 0 {
		t.Errorf("서비스 = %+v, 기대 DOWN", s)
	}
	st = run(e, &f, 40, 50, nodeIn{name: "node-a", pods: []podIn{cart("cart-2", podIn{})}})
	if inc = findIncident(st, RuleServiceUnavailable, cartTarget); inc.State != Resolved {
		t.Errorf("인스턴스가 돌아와 healthy인데 닫히지 않았다: %+v", inc)
	}
}

// 헬스체크를 하지 않은 Pod(not_applicable)는 phase와 ready로 정하고, 근거 출처는 kubernetes_api다.
func TestServiceNotApplicable(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	pending := cart("cart-1", podIn{result: naResult, phase: "Pending", notReady: true})
	hostNet := podIn{pod: "proxy-1", svc: "kube-proxy", result: naResult}
	st := run(e, &f, 0, 10, nodeIn{name: "node-a", pods: []podIn{pending, hostNet}})

	inc := findIncident(st, RuleServiceUnavailable, cartTarget)
	if inc == nil || inc.Severity != Critical || inc.Evidence.Source != "kubernetes_api" || inc.Title != "cartservice 서비스 중단" {
		t.Fatalf("실행 중이 아닌 Pod 장애 = %+v", inc)
	}
	if s := findService(st, "shop/kube-proxy"); s.Status != StatusUp {
		t.Errorf("Running·ready인 not_applicable Pod는 정상이어야 한다: %+v", s)
	}
}

// 헬스체크 지연이 3회 연속 기준 이상이면 warning으로 열고, 실패한 헬스체크는 지연 판정에서 건너뛴다.
func TestLatencyHigh(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	slow := cart("cart-1", podIn{latency: f64(150)})
	run(e, &f, 0, 5, nodeIn{name: "node-a", pods: []podIn{slow}})
	run(e, &f, 10, 10, nodeIn{name: "node-a", pods: []podIn{cart("cart-1", podIn{result: timeoutResult})}})
	st := run(e, &f, 15, 15, nodeIn{name: "node-a", pods: []podIn{slow}})

	inc := findIncident(st, RuleLatencyHigh, cartTarget)
	if inc == nil || inc.Severity != Warning || *inc.Evidence.Threshold != 100 || inc.Evidence.Metric != "probe_latency_ms" {
		t.Fatalf("지연 장애 = %+v", inc)
	}
	if len(inc.Evidence.Samples) != 3 || inc.Evidence.Samples[2].Value == nil || *inc.Evidence.Samples[2].Value != 150 {
		t.Errorf("근거 샘플은 지연 값이 있는 3개여야 한다: %+v", inc.Evidence.Samples)
	}
	if s := findService(st, cartID); s.Status != StatusWarn {
		t.Errorf("서비스 상태 = %s, 기대 WARN", s.Status)
	}
	st = run(e, &f, 20, 30, nodeIn{name: "node-a", pods: []podIn{cart("cart-1", podIn{latency: f64(5)})}})
	if inc = findIncident(st, RuleLatencyHigh, cartTarget); inc.State != Resolved {
		t.Errorf("지연이 정상인데 닫히지 않았다: %+v", inc)
	}
}

// 새 서비스는 샘플이 부족한 동안 UNKNOWN이고, healthy가 되면 UP이다. 요약은 상태별 서비스 수다.
func TestServiceStatusUnknownThenUp(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	node := nodeIn{name: "node-a", pods: []podIn{cart("cart-1", podIn{})}}
	st := run(e, &f, 0, 5, node)
	if s := findService(st, cartID); s.Status != StatusUnknown || s.Instances[0].State != InstancePending {
		t.Errorf("샘플 2개 상태 = %+v, 기대 UNKNOWN", s)
	}
	if st.Summary.Unknown != 1 || st.Summary.Services != 1 || st.Summary.Nodes != 1 {
		t.Errorf("요약 = %+v", st.Summary)
	}
	st = run(e, &f, 10, 10, node)
	if s := findService(st, cartID); s.Status != StatusUp || s.Name != "cartservice" {
		t.Errorf("샘플 3개 상태 = %+v, 기대 UP", s)
	}
	if st.Summary.Up != 1 || st.Summary.Unknown != 0 || !st.Observation.OK {
		t.Errorf("요약 = %+v, 관측 = %+v", st.Summary, st.Observation)
	}
}
