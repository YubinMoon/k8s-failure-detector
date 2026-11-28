package detect

import (
	"reflect"
	"testing"
)

// 같은 보고(노드, 관측 시각)의 Pod·컨테이너·헬스체크 행이 Pod 샘플 하나로 묶인다.
func TestBuildSamplesGroupsPodRows(t *testing.T) {
	var f fixture
	f.report("node-a", at(0), f64(30), f64(40))
	// 10m/100m = 10%, 30m/200m = 15% → 가장 높은 15%
	f.pod("node-a", at(0), podIn{pod: "cart-1", svc: "cartservice", latency: f64(3),
		ctrs: []ctrIn{{cpu: f64(10), limit: f64(100)}, {cpu: f64(30), limit: f64(200)}}})
	f.pod("node-a", at(0), podIn{pod: "front-1", svc: "frontend", result: timeoutResult, notReady: true})

	s := buildSamples(&f.resp, nil)

	cart := s.pods["shop/cart-1"]
	if len(cart) != 1 {
		t.Fatalf("cart 샘플 %d개, 기대 1개", len(cart))
	}
	got := cart[0]
	if got.Node != "node-a" || got.Service != "shop/cartservice" || got.Phase != "Running" || !got.Ready {
		t.Errorf("식별·Kubernetes 값이 다르다: %+v", got)
	}
	if got.Result != "ok" || got.Latency == nil || *got.Latency != 3 {
		t.Errorf("헬스체크 값이 다르다: result=%q latency=%v", got.Result, got.Latency)
	}
	if got.CPUPercent == nil || *got.CPUPercent != 15 {
		t.Errorf("Pod CPU 사용률 = %v, 기대 15 (컨테이너 중 가장 높은 limit 대비 비율)", got.CPUPercent)
	}

	front := s.pods["shop/front-1"][0]
	if front.Result != "timeout" || front.Latency != nil || front.Ready {
		t.Errorf("실패한 헬스체크는 지연 값이 없어야 한다: %+v", front)
	}

	node := s.nodes["node-a"]
	if len(node) != 1 || *node[0].CPU != 30 || *node[0].Memory != 40 {
		t.Errorf("노드 샘플이 다르다: %+v", node)
	}
}

// limit이 없는 컨테이너는 빼고, limit이 있는 컨테이너의 CPU 값이 비거나 limit이 있는 컨테이너가 없으면 비운다.
func TestBuildSamplesCPUPercent(t *testing.T) {
	tests := []struct {
		name string
		ctrs []ctrIn
		want *float64
	}{
		{"limit 없는 컨테이너는 뺌", []ctrIn{{cpu: f64(50), limit: f64(100)}, {cpu: f64(900)}}, f64(50)},
		{"limit 있는 컨테이너 CPU가 비면 비움", []ctrIn{{cpu: f64(10), limit: f64(200)}, {limit: f64(200)}}, nil},
		{"limit 없는 컨테이너만 있으면 비움", []ctrIn{{cpu: f64(10)}}, nil},
		{"limit 없는 컨테이너의 빈 CPU는 상관없음", []ctrIn{{cpu: f64(20), limit: f64(200)}, {}}, f64(10)},
		{"limit 0은 limit 없음으로 봄", []ctrIn{{cpu: f64(20), limit: f64(0)}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var f fixture
			f.report("node-a", at(0), nil, nil)
			f.pod("node-a", at(0), podIn{pod: "cart-1", svc: "cartservice", ctrs: tt.ctrs})
			got := buildSamples(&f.resp, nil).pods["shop/cart-1"][0].CPUPercent
			if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
				t.Errorf("Pod CPU 사용률 = %v, 기대 %v", deref(got), deref(tt.want))
			}
		})
	}
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// 노드 값이 비어 있으면 0으로 채우지 않는다.
func TestBuildSamplesEmptyNodeValues(t *testing.T) {
	var f fixture
	f.report("node-a", at(0), nil, nil)
	s := buildSamples(&f.resp, nil)
	if n := s.nodes["node-a"][0]; n.CPU != nil || n.Memory != nil {
		t.Errorf("비어 있는 노드 값을 0으로 채우면 안 된다: %+v", n)
	}
}

// TARGET_NAMESPACES에 없는 namespace의 Pod는 빼고, 노드 판정 값은 그대로 둔다.
func TestBuildSamplesNamespaceFilter(t *testing.T) {
	var f fixture
	f.report("node-a", at(0), f64(10), f64(10))
	f.pod("node-a", at(0), podIn{ns: "shop", pod: "cart-1", svc: "cartservice"})
	f.pod("node-a", at(0), podIn{ns: "kube-system", pod: "coredns-1", svc: "coredns"})

	s := buildSamples(&f.resp, []string{"shop"})
	if _, ok := s.pods["kube-system/coredns-1"]; ok {
		t.Error("판정 대상이 아닌 namespace의 Pod가 남아 있다")
	}
	if len(s.pods["shop/cart-1"]) != 1 || len(s.nodes["node-a"]) != 1 {
		t.Errorf("판정 대상 Pod나 노드 샘플이 빠졌다: %+v", s)
	}
	want := []podRef{{Pod: "shop/cart-1", Service: "shop/cartservice"}}
	if !reflect.DeepEqual(s.lastPods["node-a"], want) {
		t.Errorf("마지막 Pod 목록 = %v, 기대 %v", s.lastPods["node-a"], want)
	}

	all := buildSamples(&f.resp, nil)
	if len(all.pods) != 2 {
		t.Errorf("빈 설정이면 모든 namespace를 판정해야 한다: %d개", len(all.pods))
	}
}

// 행이 어떤 순서로 와도 샘플은 관측 시각 순서이고, 마지막 보고의 Pod 목록과 최신 Heartbeat를 고른다.
func TestBuildSamplesOrderAndLatest(t *testing.T) {
	var f fixture
	f.report("node-a", at(10), f64(2), nil)
	f.report("node-a", at(0), f64(1), nil)
	f.pod("node-a", at(10), podIn{pod: "cart-2", svc: "cartservice"})
	f.pod("node-a", at(0), podIn{pod: "cart-1", svc: "cartservice"})
	f.pod("node-a", at(5), podIn{pod: "cart-1", svc: "cartservice"})
	f.heartbeat("node-a", at(12), at(-100))
	f.heartbeat("node-a", at(7), at(-100))
	f.nodeProbe("node-a", "node-b", at(5), okResult, f64(1))
	f.nodeProbe("node-a", "node-b", at(0), timeoutResult, nil)

	s := buildSamples(&f.resp, nil)

	if n := s.nodes["node-a"]; *n[0].CPU != 1 || *n[1].CPU != 2 {
		t.Errorf("노드 샘플이 관측 시각 순서가 아니다: %v, %v", *n[0].CPU, *n[1].CPU)
	}
	if c := s.pods["shop/cart-1"]; !c[0].At.Equal(at(0)) || !c[1].At.Equal(at(5)) {
		t.Errorf("Pod 샘플이 관측 시각 순서가 아니다: %v", c)
	}
	if !s.lastReport["node-a"].Equal(at(10)) {
		t.Errorf("마지막 보고 = %v, 기대 %v", s.lastReport["node-a"], at(10))
	}
	if want := []podRef{{Pod: "shop/cart-2", Service: "shop/cartservice"}}; !reflect.DeepEqual(s.lastPods["node-a"], want) {
		t.Errorf("마지막 Pod 목록 = %v, 기대 %v", s.lastPods["node-a"], want)
	}
	if hb := s.heartbeats["node-a"]; !hb.ReceivedAt.Equal(at(12)) || !hb.StartedAt.Equal(at(-100)) {
		t.Errorf("최신 Heartbeat가 아니다: %+v", hb)
	}
	p := s.paths["node-a->node-b"]
	if len(p) != 2 || p[0].Result != "timeout" || p[1].Result != "ok" || *p[1].Latency != 1 {
		t.Errorf("경로 샘플이 다르다: %+v", p)
	}
	if p[0].From != "node-a" || p[0].To != "node-b" {
		t.Errorf("경로 방향이 다르다: %+v", p[0])
	}
}
