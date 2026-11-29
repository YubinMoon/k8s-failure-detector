package detect

import (
	"slices"
	"strings"
	"testing"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

// pathFn은 출발 → 대상 경로의 TCP 결과와 연결 시간을 정한다.
type pathFn func(from, to string) (pb.ProbeResult, *float64)

func allOK(string, string) (pb.ProbeResult, *float64) { return okResult, f64(1) }

// mesh는 from 노드들에서 all 노드(자기 제외)로 가는 노드 사이 측정을 넣는다.
func (f *fixture) mesh(sec int, from, all []string, fn pathFn) {
	for _, a := range from {
		for _, b := range all {
			if a != b {
				r, l := fn(a, b)
				f.nodeProbe(a, b, at(sec), r, l)
			}
		}
	}
}

var abc = []string{"node-a", "node-b", "node-c"}

// threeNodes는 cart(node-b, node-c)와 redis(node-c)가 있는 노드 3개 보고다. down 노드는 아무것도 보내지 않는다.
func threeNodes(down string) []nodeIn {
	nodes := []nodeIn{
		{name: "node-a"},
		{name: "node-b", pods: []podIn{cart("cart-1", podIn{})}},
		{name: "node-c", pods: []podIn{cart("cart-2", podIn{}), {pod: "redis-1", svc: "redis-cart"}}},
	}
	for i := range nodes {
		if nodes[i].name == down {
			nodes[i].noHB, nodes[i].noReport = true, true
		}
	}
	return nodes
}

// step은 sec 시각에 보고와 노드 사이 측정을 넣고 판정한다. down 노드는 측정도 보내지 않는다.
func step(e *Engine, f *fixture, sec int, nodes []nodeIn, fn pathFn) State {
	f.cycle(sec, nodes...)
	var from []string
	for _, n := range nodes {
		if !n.noReport {
			from = append(from, n.name)
		}
	}
	f.mesh(sec, from, abc, fn)
	return e.evaluate(&f.resp, at(sec))
}

// node-c로 가는 경로가 모두 timeout이면 다른 노드에서도 닿지 않으므로 UNREACHABLE(critical)이다.
func TestNodeUnreachable(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	for sec := 0; sec <= 10; sec += 5 {
		step(e, &f, sec, threeNodes(""), allOK)
	}
	toC := func(from, to string) (pb.ProbeResult, *float64) {
		if to == "node-c" {
			return timeoutResult, nil
		}
		return okResult, f64(1)
	}
	var st State
	for sec := 15; sec <= 30; sec += 5 {
		st = step(e, &f, sec, threeNodes("node-c"), toC)
	}
	// 마지막 Heartbeat at(10)에서 20s: 아직 STALE_AFTER를 넘지 않았다.
	if findIncident(st, RuleNodeUnreachable, "node:node-c") != nil {
		t.Fatal("STALE_AFTER 안인데 열렸다")
	}

	st = step(e, &f, 35, threeNodes("node-c"), toC)
	inc := findIncident(st, RuleNodeUnreachable, "node:node-c")
	if inc == nil || inc.Severity != Critical || !strings.Contains(inc.Title, "UNREACHABLE") {
		t.Fatalf("연락 두절 장애 = %+v", inc)
	}
	if !inc.StartedAt.Equal(at(10)) || inc.Evidence.Source != "heartbeat" || inc.Evidence.Required != 0 || *inc.Evidence.Threshold != 20 {
		t.Errorf("시각·근거가 다르다: started=%v %+v", inc.StartedAt, inc.Evidence)
	}
	for _, want := range []string{"node:node-c", "service:shop/cartservice", "service:shop/redis-cart"} {
		if !slices.Contains(inc.Affected, want) {
			t.Errorf("영향 대상에 %s가 없다: %v", want, inc.Affected)
		}
	}
	if n := findNode(st, "node-c"); n.Status != StatusUnreachable || !n.LastHeartbeatAt.Equal(at(10)) {
		t.Errorf("노드 상태 = %+v", n)
	}
	if s := findService(st, "shop/redis-cart"); s.Status != StatusSuspected || s.Instances[0].State != InstanceUnobservable {
		t.Errorf("모든 인스턴스가 관측 불가인 서비스 = %+v, 기대 SUSPECTED", s)
	}
	if s := findService(st, cartID); s.Status != StatusWarn {
		t.Errorf("일부 인스턴스가 관측 불가인 서비스 = %s, 기대 WARN", s.Status)
	}
	// 연락 두절 노드로 가는 경로의 실패와 관측 불가 인스턴스는 따로 장애를 열지 않는다.
	if n := len(st.Incidents); n != 1 {
		t.Errorf("장애 %d개, 기대 1개: %+v", n, st.Incidents)
	}

	// node-c의 Agent가 다시 시작해 Heartbeat가 돌아오면 닫고, 재시작을 복구 근거에 적는다.
	back := threeNodes("")
	back[2].started = 38
	st = step(e, &f, 40, back, allOK)
	inc = findIncident(st, RuleNodeUnreachable, "node:node-c")
	if inc.State != Resolved || !strings.Contains(inc.RecoveryEvidence.Note, "재시작") {
		t.Errorf("복구 기록 = %+v", inc)
	}
	if n := findNode(st, "node-c"); n.Status != StatusUp || !n.AgentStartedAt.Equal(at(38)) {
		t.Errorf("복구 뒤 노드 = %+v", n)
	}
}

// 다른 노드에서 닿거나(ok, refused) 측정이 없으면 원인을 단정할 수 없으므로 SUSPECTED(warning)다.
func TestNodeSuspected(t *testing.T) {
	tests := []struct {
		name string
		fn   pathFn
	}{
		{"refused", func(from, to string) (pb.ProbeResult, *float64) {
			if to == "node-c" {
				return refusedResult, nil
			}
			return okResult, f64(1)
		}},
		{"측정 없음", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := NewEngine(testConfig(), nil, nil)
			var f fixture
			var st State
			for sec := 0; sec <= 35; sec += 5 {
				down := ""
				if sec > 10 {
					down = "node-c"
				}
				if tt.fn == nil {
					f.cycle(sec, threeNodes(down)...)
					st = e.evaluate(&f.resp, at(sec))
				} else {
					st = step(e, &f, sec, threeNodes(down), tt.fn)
				}
			}
			inc := findIncident(st, RuleNodeUnreachable, "node:node-c")
			if inc == nil || inc.Severity != Warning || !strings.Contains(inc.Title, "SUSPECTED") {
				t.Fatalf("연락 두절 장애 = %+v", inc)
			}
			if n := findNode(st, "node-c"); n.Status != StatusSuspected {
				t.Errorf("노드 상태 = %s, 기대 SUSPECTED", n.Status)
			}
		})
	}
}

// 모든 노드의 Heartbeat가 끊기면 노드 장애를 열지 않고 관측 상태에만 표시한다.
func TestAllHeartbeatsLost(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	nodes := []nodeIn{{name: "node-a", pods: []podIn{cart("cart-1", podIn{})}}, {name: "node-b"}}
	before := run(e, &f, 0, 10, nodes...)
	st := e.evaluate(&f.resp, at(40))
	if len(st.Incidents) != 0 {
		t.Errorf("장애가 열렸다: %+v", st.Incidents)
	}
	if st.Observation.OK || !strings.Contains(st.Observation.Message, "Heartbeat") || !st.Observation.LastSuccessAt.Equal(at(10)) {
		t.Errorf("관측 상태 = %+v", st.Observation)
	}
	if s := findService(st, cartID); s.Status != findService(before, cartID).Status {
		t.Errorf("상태가 바뀌었다: %s", s.Status)
	}
}

// node-c와 오가는 경로가 모두 느리면 경로마다가 아니라 node-c에 장애 하나를 연다.
func TestNodeNetworkDegraded(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	slowC := func(from, to string) (pb.ProbeResult, *float64) {
		if from == "node-c" || to == "node-c" {
			return okResult, f64(80)
		}
		return okResult, f64(1)
	}
	var st State
	for sec := 0; sec <= 10; sec += 5 {
		st = step(e, &f, sec, threeNodes(""), slowC)
	}
	inc := findIncident(st, RuleNodeNetwork, "node:node-c")
	if inc == nil || inc.Severity != Warning || inc.Evidence.Source != "node_probe" || *inc.Evidence.Threshold != 50 {
		t.Fatalf("노드 네트워크 장애 = %+v", inc)
	}
	if len(inc.Evidence.Samples) != 12 {
		t.Errorf("근거 샘플 %d개, 기대 12개 (들어오고 나가는 경로 4개 × 3)", len(inc.Evidence.Samples))
	}
	if n := len(st.Incidents); n != 1 {
		t.Errorf("장애 %d개, 기대 1개 (경로 장애로 나누지 않음): %+v", n, st.Incidents)
	}
	if n := findNode(st, "node-c"); n.Status != StatusWarn {
		t.Errorf("노드 상태 = %s, 기대 WARN", n.Status)
	}
	if s := findService(st, "shop/redis-cart"); s.Status != StatusWarn || !strings.Contains(s.Reason, "node-c") {
		t.Errorf("영향 서비스 = %+v, 기대 WARN", s)
	}
	if s := findService(st, cartID); s.Status != StatusWarn {
		t.Errorf("node-c에 인스턴스가 있는 서비스 = %s, 기대 WARN", s.Status)
	}

	for sec := 15; sec <= 25; sec += 5 {
		st = step(e, &f, sec, threeNodes(""), allOK)
	}
	if inc = findIncident(st, RuleNodeNetwork, "node:node-c"); inc.State != Resolved {
		t.Errorf("모든 경로가 정상인데 닫히지 않았다: %+v", inc)
	}
	if s := findService(st, "shop/redis-cart"); s.Status != StatusUp {
		t.Errorf("복구 뒤 서비스 = %s, 기대 UP", s.Status)
	}
}

// 한 경로만 나쁘면 그 경로에 장애를 열고, refused는 세지 않는다.
func TestPathDegraded(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	fn := func(from, to string) (pb.ProbeResult, *float64) {
		switch {
		case from == "node-a" && to == "node-b":
			return timeoutResult, nil
		case from == "node-b" && to == "node-c":
			return refusedResult, nil
		}
		return okResult, f64(1)
	}
	var st State
	for sec := 0; sec <= 10; sec += 5 {
		st = step(e, &f, sec, threeNodes(""), fn)
	}
	inc := findIncident(st, RuleNodeNetwork, "path:node-a->node-b")
	if inc == nil || inc.Severity != Warning || !slices.Contains(inc.Affected, "node:node-b") {
		t.Fatalf("경로 장애 = %+v", inc)
	}
	if n := len(st.Incidents); n != 1 {
		t.Errorf("장애 %d개, 기대 1개 (refused 경로는 세지 않음): %+v", n, st.Incidents)
	}
	for sec := 15; sec <= 25; sec += 5 {
		st = step(e, &f, sec, threeNodes(""), allOK)
	}
	if inc = findIncident(st, RuleNodeNetwork, "path:node-a->node-b"); inc.State != Resolved {
		t.Errorf("경로가 정상인데 닫히지 않았다: %+v", inc)
	}
}

// node-c로 들어오는 두 경로의 위반이 한 주기 어긋나 시작해도, 먼저 3회에 이른 경로의 장애를 따로 열지 않고
// 두 경로가 모두 3회에 이를 때 node-c 장애 하나로 묶는다.
func TestNodeNetworkStaggeredPaths(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	slowFrom := map[string]int{"node-a": 0, "node-b": 5} // node-b → node-c는 한 주기 늦게 느려진다
	var st State
	for sec := 0; sec <= 15; sec += 5 {
		slow := func(from, to string) (pb.ProbeResult, *float64) {
			if to == "node-c" && sec >= slowFrom[from] {
				return okResult, f64(80)
			}
			return okResult, f64(1)
		}
		st = step(e, &f, sec, threeNodes(""), slow)
		// 10초: node-a → node-c는 3회, node-b → node-c는 2회 위반이다.
		if sec == 10 && len(st.Incidents) != 0 {
			t.Fatalf("노드 문제로 번지는 중인데 경로 장애를 먼저 열었다: %+v", st.Incidents)
		}
	}
	if inc := findIncident(st, RuleNodeNetwork, "node:node-c"); inc == nil || inc.State != Firing {
		t.Fatalf("node-c 네트워크 장애 = %+v", inc)
	}
	if n := len(st.Incidents); n != 1 {
		t.Errorf("장애 %d개, 기대 1개: %+v", n, st.Incidents)
	}
}

// 다른 경로가 정상이면 기다리지 않고 바로 경로 장애를 연다.
func TestPathDegradedNotHeldWhenOthersOK(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	slowAC := func(from, to string) (pb.ProbeResult, *float64) {
		if from == "node-a" && to == "node-c" {
			return okResult, f64(80)
		}
		return okResult, f64(1)
	}
	var st State
	for sec := 0; sec <= 10; sec += 5 {
		st = step(e, &f, sec, threeNodes(""), slowAC)
	}
	if inc := findIncident(st, RuleNodeNetwork, "path:node-a->node-c"); inc == nil {
		t.Errorf("경로 장애가 열리지 않았다: %+v", st.Incidents)
	}
}

// 노드가 네트워크에 다시 붙어 TCP 측정이 먼저 회복돼도, Heartbeat가 돌아와 닫힐 때까지 UNREACHABLE을 낮추지 않는다.
func TestNodeUnreachableKeepsSeverityUntilRecovery(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	for sec := 0; sec <= 10; sec += 5 {
		step(e, &f, sec, threeNodes(""), allOK)
	}
	toC := func(from, to string) (pb.ProbeResult, *float64) {
		if to == "node-c" {
			return timeoutResult, nil
		}
		return okResult, f64(1)
	}
	for sec := 15; sec <= 35; sec += 5 {
		step(e, &f, sec, threeNodes("node-c"), toC)
	}

	// 다른 노드에서 다시 닿지만 Heartbeat는 아직 오지 않았다.
	st := step(e, &f, 40, threeNodes("node-c"), allOK)
	inc := findIncident(st, RuleNodeUnreachable, "node:node-c")
	if inc == nil || inc.State != Firing || inc.Severity != Critical || !strings.Contains(inc.Title, "UNREACHABLE") {
		t.Fatalf("복구 전에 심각도를 낮췄다: %+v", inc)
	}
	if !strings.Contains(inc.Evidence.Note, "다른 노드에서 닿음") {
		t.Errorf("근거는 최신 측정이어야 한다: %q", inc.Evidence.Note)
	}
	if n := findNode(st, "node-c"); n.Status != StatusUnreachable {
		t.Errorf("노드 상태 = %s, 기대 UNREACHABLE (열린 장애의 심각도)", n.Status)
	}

	st = step(e, &f, 45, threeNodes(""), allOK)
	if inc = findIncident(st, RuleNodeUnreachable, "node:node-c"); inc.State != Resolved || inc.Severity != Critical {
		t.Errorf("닫힌 장애는 critical로 남아야 한다: %+v", inc)
	}
}
