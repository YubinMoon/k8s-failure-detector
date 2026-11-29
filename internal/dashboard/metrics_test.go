package dashboard

import (
	"reflect"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// 테스트 공통 시각과 도우미. 시각은 모두 UTC로 고정한다.
var t0 = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func f64(v float64) *float64 { return &v }

func u64(v uint64) *uint64 { return &v }

// ctrIn은 컨테이너 하나의 CPU 사용량·limit(millicores)과 메모리(MiB)다. nil이면 값 없음이다.
type ctrIn struct {
	cpu, limit *float64
	memMiB     *uint64
}

// rows는 Collector Query 응답을 차례로 쌓는다.
type rows struct{ resp detpb.QueryResponse }

func (r *rows) report(node string, sec int, cpu, mem *float64) {
	r.resp.Reports = append(r.resp.Reports, &detpb.ReportRow{
		Node: node, ObservedAt: timestamppb.New(at(sec)), CpuPercent: cpu, MemoryPercent: mem,
	})
}

// pod는 같은 보고(node, sec)에 Pod 행, 컨테이너 행, 헬스체크 행을 넣는다.
func (r *rows) pod(node string, sec int, pod, svc string, result pb.ProbeResult, latency *float64, ctrs ...ctrIn) {
	ts := timestamppb.New(at(sec))
	r.resp.Pods = append(r.resp.Pods, &detpb.PodRow{ObservedAt: ts, Node: node, Namespace: "shop", Pod: pod, Service: svc})
	for _, c := range ctrs {
		var mem *uint64
		if c.memMiB != nil {
			mem = u64(*c.memMiB * 1024 * 1024)
		}
		r.resp.Containers = append(r.resp.Containers, &detpb.ContainerRow{
			ObservedAt: ts, Node: node, Namespace: "shop", Pod: pod, Service: svc, Name: "server",
			CpuMillicores: c.cpu, CpuLimitMillicores: c.limit, MemoryBytes: mem,
		})
	}
	r.resp.Probes = append(r.resp.Probes, &detpb.ProbeRow{
		ObservedAt: ts, Node: node, TargetPod: "shop/" + pod, Service: svc, Result: result, LatencyMs: latency,
	})
}

// same은 그래프 점 목록이 기대값과 같은지 본다. want의 nil은 값 없음이다.
func same(t *testing.T, name string, got Series, want ...any) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: 점 %d개, 기대 %d개", name, len(got), len(want))
	}
	for i, w := range want {
		switch {
		case w == nil && got[i] != nil:
			t.Errorf("%s[%d] = %v, 기대 nil", name, i, *got[i])
		case w != nil && (got[i] == nil || *got[i] != w.(float64)):
			t.Errorf("%s[%d] = %v, 기대 %v", name, i, show(got[i]), w)
		}
	}
}

func show(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

const ok, timeout = pb.ProbeResult_PROBE_RESULT_OK, pb.ProbeResult_PROBE_RESULT_TIMEOUT

// 1분 범위는 요청 시각에서 끝나는 10초 구간 6개다. 범위 밖과 요청 시각의 샘플은 빼고, 구간마다 마지막 샘플을 쓴다.
func TestBuildMetricsNodeBuckets(t *testing.T) {
	var r rows
	r.report("node-a", -1, f64(99), f64(99)) // 범위 앞
	r.report("node-a", 5, f64(20), f64(40))  // 같은 구간의 늦은 샘플이 이긴다 (먼저 넣어도)
	r.report("node-a", 0, f64(10), f64(30))
	r.report("node-a", 55, f64(0), nil)      // 0은 값이고, 빈 메모리는 비운다
	r.report("node-a", 60, f64(99), f64(99)) // 요청 시각 = 범위 끝(제외)
	r.report("node-z", 0, f64(50), f64(50))  // Detection Engine 결과에 없는 노드

	m := buildMetrics(&r.resp, at(60), time.Minute, nil, []string{"node-a", "node-b"})
	same(t, "node-a CPU", m.Nodes["node-a"].CPU, 20.0, nil, nil, nil, nil, 0.0)
	same(t, "node-a 메모리", m.Nodes["node-a"].Memory, 40.0, nil, nil, nil, nil, nil)
	same(t, "node-b CPU", m.Nodes["node-b"].CPU, nil, nil, nil, nil, nil, nil)
	if _, found := m.Nodes["node-z"]; found {
		t.Error("결과에 없는 노드를 계산했다")
	}
	if v := m.Nodes["node-a"].CPU.Last(); v == nil || *v != 0 {
		t.Errorf("현재값 = %v, 기대 0", show(v))
	}
}

// 구간은 시계의 10초 경계가 아니라 요청 시각을 기준으로 나눈다.
func TestBuildMetricsBucketsFromRequestTime(t *testing.T) {
	var r rows
	r.report("node-a", 2, f64(1), nil)  // 범위 시작(3초) 앞
	r.report("node-a", 3, f64(2), nil)  // 첫 구간 [3, 13)
	r.report("node-a", 62, f64(3), nil) // 마지막 구간 [53, 63)
	m := buildMetrics(&r.resp, at(63), time.Minute, nil, []string{"node-a"})
	same(t, "node-a CPU", m.Nodes["node-a"].CPU, 2.0, nil, nil, nil, nil, 3.0)
}

func TestBuildMetricsServiceValues(t *testing.T) {
	limit := f64(200)
	var r rows
	// 구간 0 [0, 10): cart-1은 마지막 샘플(20%)을 쓰고, 서비스는 인스턴스 중 최대(cart-2의 90%)다.
	r.pod("node-a", 0, "cart-1", "cart", ok, f64(3), ctrIn{cpu: f64(100), limit: limit, memMiB: u64(100)})
	r.pod("node-a", 5, "cart-1", "cart", ok, f64(3), ctrIn{cpu: f64(40), limit: limit, memMiB: u64(100)})
	r.pod("node-b", 5, "cart-2", "cart", ok, f64(8), ctrIn{cpu: f64(180), limit: limit, memMiB: u64(50)})
	// 구간 1 [10, 20): cart-1은 timeout(지연 없음)·CPU 0%, cart-2는 limit 없음·메모리 비어 있음
	r.pod("node-a", 10, "cart-1", "cart", timeout, nil, ctrIn{cpu: f64(0), limit: limit, memMiB: u64(100)})
	r.pod("node-b", 10, "cart-2", "cart", ok, f64(4), ctrIn{cpu: f64(900)})
	// 구간 2 [20, 30): timeout만 있으면 지연을 비운다
	r.pod("node-a", 20, "cart-1", "cart", timeout, nil, ctrIn{cpu: f64(20), limit: limit, memMiB: u64(100)})
	// Detection Engine 결과에 없는 서비스
	r.pod("node-a", 0, "other-1", "other", ok, f64(1), ctrIn{cpu: f64(1), limit: limit, memMiB: u64(1)})

	m := buildMetrics(&r.resp, at(60), time.Minute, []string{"shop/cart", "shop/empty"}, nil)
	cart := m.Services["shop/cart"]
	same(t, "cart CPU", cart.CPU, 90.0, 0.0, 10.0, nil, nil, nil)
	same(t, "cart 지연", cart.Latency, 8.0, 4.0, nil, nil, nil, nil)
	same(t, "cart 메모리", cart.Memory, 150.0, nil, 100.0, nil, nil, nil)
	same(t, "empty CPU", m.Services["shop/empty"].CPU, nil, nil, nil, nil, nil, nil)
	if _, found := m.Services["shop/other"]; found {
		t.Error("결과에 없는 서비스를 계산했다")
	}
	if cart.Latency.Last() != nil {
		t.Errorf("마지막 점이 비었는데 현재값이 있다: %v", *cart.Latency.Last())
	}
}

// limit이 있는 컨테이너가 없는 서비스는 CPU를 비운다.
func TestBuildMetricsServiceWithoutLimit(t *testing.T) {
	var r rows
	r.pod("node-a", 0, "load-1", "load", ok, f64(1), ctrIn{cpu: f64(500), memMiB: u64(10)})
	m := buildMetrics(&r.resp, at(60), time.Minute, []string{"shop/load"}, nil)
	same(t, "load CPU", m.Services["shop/load"].CPU, nil, nil, nil, nil, nil, nil)
	same(t, "load 메모리", m.Services["shop/load"].Memory, 10.0, nil, nil, nil, nil, nil)
}

// 헬스체크가 실패한 구간에는 실패 결과를 남긴다. not_applicable은 실패가 아니다.
func TestBuildMetricsServiceFails(t *testing.T) {
	var r rows
	r.pod("node-a", 0, "cart-1", "cart", ok, f64(3))
	r.pod("node-a", 10, "cart-1", "cart", timeout, nil)
	r.pod("node-b", 10, "cart-2", "cart", ok, f64(4))
	r.pod("node-a", 20, "cart-1", "cart", pb.ProbeResult_PROBE_RESULT_NOT_APPLICABLE, nil)
	m := buildMetrics(&r.resp, at(60), time.Minute, []string{"shop/cart"}, nil)
	want := []string{"", "timeout", "", "", "", ""}
	if got := m.Services["shop/cart"].Fail; !reflect.DeepEqual(got, want) {
		t.Errorf("실패 = %q, 기대 %q", got, want)
	}
}

// 노드의 최근 네트워크 사용량(인터페이스 합), 다른 노드에서 잰 TCP 연결 시간, Agent 전송 실패 수를 구한다.
func TestBuildMetricsNodeDetails(t *testing.T) {
	var r rows
	ts := func(sec int) *timestamppb.Timestamp { return timestamppb.New(at(sec)) }
	r.resp.Interfaces = []*detpb.InterfaceRow{
		{ObservedAt: ts(45), Node: "node-a", Iface: "eth0", RxBps: f64(1), TxBps: f64(1)},
		{ObservedAt: ts(55), Node: "node-a", Iface: "eth0", RxBps: f64(100), TxBps: f64(50)},
		{ObservedAt: ts(55), Node: "node-a", Iface: "eth1", RxBps: f64(20), TxBps: f64(5)},
	}
	r.resp.NodeProbes = []*detpb.NodeProbeRow{
		{ObservedAt: ts(45), Node: "node-b", TargetNode: "node-a", TcpResult: ok, TcpLatencyMs: f64(9)},
		{ObservedAt: ts(55), Node: "node-b", TargetNode: "node-a", TcpResult: ok, TcpLatencyMs: f64(1.5)},
		{ObservedAt: ts(55), Node: "node-c", TargetNode: "node-a", TcpResult: timeout},
		{ObservedAt: ts(55), Node: "node-a", TargetNode: "node-b", TcpResult: ok, TcpLatencyMs: f64(2)},
	}
	r.resp.Heartbeats = []*detpb.HeartbeatRow{
		{ReceivedAt: ts(50), Node: "node-a", SendFailures: 1},
		{ReceivedAt: ts(40), Node: "node-a", SendFailures: 0},
	}
	m := buildMetrics(&r.resp, at(60), time.Minute, nil, []string{"node-a"})
	a := m.Nodes["node-a"]
	if a.RxBps == nil || *a.RxBps != 120 || a.TxBps == nil || *a.TxBps != 55 {
		t.Errorf("네트워크 = %v / %v, 기대 120 / 55", show(a.RxBps), show(a.TxBps))
	}
	if a.SendFailures == nil || *a.SendFailures != 1 {
		t.Errorf("전송 실패 = %v, 기대 1", a.SendFailures)
	}
	want := []PeerRTT{{From: "node-b", Result: "ok", Ms: f64(1.5)}, {From: "node-c", Result: "timeout"}}
	if !reflect.DeepEqual(a.Peers, want) {
		t.Errorf("다른 노드에서 잰 연결 = %+v, 기대 %+v", a.Peers, want)
	}
}
