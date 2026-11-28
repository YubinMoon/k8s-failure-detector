package dashboard

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

func str(s string) *string { return &s }

func tsAt(sec int) *timestamppb.Timestamp { return timestamppb.New(at(sec)) }

// testState는 at(58)에 만든 판정 결과다. cart는 인스턴스 하나가 실패해 WARN, node-b는 연락 두절이다.
func testState() *detpb.State {
	return &detpb.State{
		GeneratedAt: tsAt(58),
		Observation: &detpb.Observation{Ok: true, LastSuccessAt: tsAt(58)},
		Thresholds:  &detpb.Thresholds{NodeCpuPercent: 90, NodeMemoryPercent: 85, PodCpuLimitPercent: 80, ProbeLatencyMs: 100},
		Summary:     &detpb.Summary{Nodes: 2, Services: 2, Up: 1, Warn: 1},
		Services: []*detpb.Service{
			{Id: "shop/cart", Name: "cart", Status: detpb.ServiceStatus_SERVICE_STATUS_WARN, Reason: "일부 인스턴스 실패",
				Instances: []*detpb.Instance{
					{Pod: "shop/cart-1", Node: "node-a", State: detpb.InstanceState_INSTANCE_STATE_HEALTHY, ProbeResult: str("ok")},
					{Pod: "shop/cart-2", Node: "node-b", State: detpb.InstanceState_INSTANCE_STATE_FAILING, ProbeResult: str("timeout")},
				}},
			{Id: "shop/front", Name: "front", Status: detpb.ServiceStatus_SERVICE_STATUS_UP},
		},
		Nodes: []*detpb.Node{
			{Name: "node-a", Status: detpb.NodeStatus_NODE_STATUS_UP, LastHeartbeatAt: tsAt(57)},
			{Name: "node-b", Status: detpb.NodeStatus_NODE_STATUS_UNREACHABLE, Reason: "Heartbeat 끊김", LastHeartbeatAt: tsAt(30)},
		},
	}
}

// testInput은 at(60)에 1분 범위, 자동 갱신 5초로 화면을 만드는 재료다.
func testInput(st *detpb.State, metrics *detpb.QueryResponse) pageInput {
	return pageInput{
		Now: at(60), Range: parseRange("1m"), Refresh: true, RefreshSec: 5, StaleAfter: 15 * time.Second,
		State: st, Metrics: metrics,
	}
}

func TestBuildPageCards(t *testing.T) {
	limit := f64(200)
	var r rows
	r.pod("node-a", 55, "cart-1", "cart", ok, f64(3), ctrIn{cpu: f64(40), limit: limit, memMiB: u64(100)})
	r.pod("node-b", 55, "cart-2", "cart", ok, f64(8), ctrIn{cpu: f64(180), limit: limit, memMiB: u64(50)})
	r.report("node-a", 55, f64(20), f64(30))

	p := buildPage(testInput(testState(), &r.resp))
	if !p.HasState || p.Dim || len(p.Alerts) != 0 {
		t.Fatalf("판정 정보 = %v, 흐리게 = %v, 알림 = %v", p.HasState, p.Dim, p.Alerts)
	}
	if p.StateTime != "12:00:58 UTC (2초 전)" || p.NodeCount != 2 || p.ServiceCount != 2 {
		t.Errorf("상단 = %q, 노드 %d, 서비스 %d", p.StateTime, p.NodeCount, p.ServiceCount)
	}
	wantSvc := []Count{{"UP", "up", 1}, {"WARN", "warn", 1}, {"DOWN", "down", 0}, {"SUSPECTED", "suspected", 0}, {"UNKNOWN", "unknown", 0}}
	wantNode := []Count{{"UP", "up", 1}, {"WARN", "warn", 0}, {"UNREACHABLE", "down", 1}, {"SUSPECTED", "suspected", 0}}
	if !reflect.DeepEqual(p.ServiceSummary, wantSvc) || !reflect.DeepEqual(p.NodeSummary, wantNode) {
		t.Errorf("요약 = %v / %v", p.ServiceSummary, p.NodeSummary)
	}

	cart := p.Services[0]
	if cart.Name != "cart" || cart.Status != "WARN" || cart.Class != "warn" || cart.Reason != "일부 인스턴스 실패" {
		t.Errorf("cart 카드 = %+v", cart)
	}
	if cart.Healthy != 1 || cart.Total != 2 ||
		!reflect.DeepEqual(cart.Unhealthy, []InstanceView{{Pod: "shop/cart-2", Node: "node-b", State: "failing", Probe: "timeout"}}) {
		t.Errorf("cart 인스턴스 = %d/%d %v", cart.Healthy, cart.Total, cart.Unhealthy)
	}
	if cart.CPU != "90%" || cart.Latency != "8.0ms" || cart.Memory != "150MiB" {
		t.Errorf("cart 현재값 = %s, %s, %s", cart.CPU, cart.Latency, cart.Memory)
	}
	// 그래프마다 맞는 기준값을 쓴다. 사용률은 0~100 고정, 지연은 기준값까지 넣은 자동 축이다.
	if c := cart.CPUChart; c.Threshold != 80 || !c.HasLine || c.Max != 100 || c.Empty {
		t.Errorf("cart CPU 그래프 = %+v", c)
	}
	if c := cart.LatencyChart; c.Threshold != 100 || c.Max != 100 {
		t.Errorf("cart 지연 그래프 = %+v", c)
	}
	front := p.Services[1]
	if front.Class != "up" || front.CPU != "-" || front.Latency != "-" || front.Memory != "-" || !front.CPUChart.Empty {
		t.Errorf("데이터 없는 front 카드 = %+v", front)
	}

	a, b := p.Nodes[0], p.Nodes[1]
	if a.Class != "up" || a.CPU != "20%" || a.Memory != "30%" || a.Heartbeat != "3초 전" ||
		a.CPUChart.Threshold != 90 || a.MemoryChart.Threshold != 85 {
		t.Errorf("node-a 카드 = %+v", a)
	}
	if b.Status != "UNREACHABLE" || b.Class != "down" || b.Reason != "Heartbeat 끊김" || b.Heartbeat != "30초 전" || b.CPU != "-" {
		t.Errorf("node-b 카드 = %+v", b)
	}
}

// 기준값이 없는 결과(이전 Detection Engine)면 기준선을 그리지 않는다.
func TestBuildPageWithoutThresholds(t *testing.T) {
	st := testState()
	st.Thresholds = nil
	p := buildPage(testInput(st, &detpb.QueryResponse{}))
	if p.Services[0].CPUChart.HasLine || p.Nodes[0].MemoryChart.HasLine {
		t.Error("기준값이 없는데 기준선이 있다")
	}
}

// 열린 장애를 먼저, 그다음 닫힌 장애를 각각 받은 순서대로 보여 준다.
func TestBuildPageIncidents(t *testing.T) {
	st := testState()
	firing, resolved := detpb.IncidentState_INCIDENT_STATE_FIRING, detpb.IncidentState_INCIDENT_STATE_RESOLVED
	st.Incidents = []*detpb.Incident{
		{Id: 3, State: resolved, Severity: detpb.Severity_SEVERITY_WARNING, Title: "front 응답 지연", Target: "service:shop/front",
			StartedAt: tsAt(0), DetectedAt: tsAt(10), RecoveredAt: tsAt(40),
			Evidence:         &detpb.Evidence{Note: "지연 3회 연속 100ms 이상", Threshold: f64(100), Required: func() *uint32 { v := uint32(3); return &v }()},
			RecoveryEvidence: &detpb.Evidence{Note: "모든 인스턴스 정상"}},
		{Id: 2, State: firing, Severity: detpb.Severity_SEVERITY_CRITICAL, Title: "node-b 연락 두절", Target: "node:node-b",
			Affected: []string{"node:node-b", "service:shop/cart"}, StartedAt: tsAt(20), DetectedAt: tsAt(45),
			Evidence: &detpb.Evidence{Note: "Heartbeat 20초 넘게 없음", Threshold: f64(20),
				Samples: []*detpb.EvidenceSample{{ObservedAt: tsAt(20), Target: "node-b"}}},
			Changes: []*detpb.IncidentChange{{At: tsAt(50), Severity: detpb.Severity_SEVERITY_CRITICAL, Note: "warning → critical"}}},
		{Id: 1, State: resolved, Severity: detpb.Severity_SEVERITY_WARNING, Title: "old"},
	}
	p := buildPage(testInput(st, &detpb.QueryResponse{}))
	if len(p.Open) != 1 || p.Open[0].ID != 2 || len(p.Closed) != 2 || p.Closed[0].ID != 3 || p.Closed[1].ID != 1 {
		t.Fatalf("열린 장애 %v, 닫힌 장애 %v", p.Open, p.Closed)
	}
	o := p.Open[0]
	if o.Severity != "critical" || o.Class != "down" || o.State != "발생 중" || o.Title != "node-b 연락 두절" ||
		o.Started != "12:00:20 UTC" || o.Detected != "12:00:45 UTC" || o.Recovered != "" || len(o.Affected) != 2 {
		t.Errorf("열린 장애 = %+v", o)
	}
	if e := o.Evidence; e.Note != "Heartbeat 20초 넘게 없음" || e.Threshold != "20" || e.Required != "" ||
		len(e.Samples) != 1 || e.Samples[0].Value != "-" || e.Samples[0].At != "12:00:20 UTC" {
		t.Errorf("열린 장애 근거 = %+v", e)
	}
	if c := o.Changes; len(c) != 1 || c[0].Class != "down" || c[0].Note != "warning → critical" {
		t.Errorf("변경 기록 = %+v", c)
	}
	c := p.Closed[0]
	if c.State != "복구" || c.Class != "warn" || c.Recovered != "12:00:40 UTC" || c.Recovery == nil ||
		c.Recovery.Note != "모든 인스턴스 정상" || c.Evidence.Required != "3회 연속" {
		t.Errorf("닫힌 장애 = %+v", c)
	}
}

func TestBuildPageAlerts(t *testing.T) {
	tests := []struct {
		name     string
		change   func(in *pageInput)
		want     []string // 알림에 들어 있어야 하는 말
		hasState bool
		dim      bool
	}{
		{"정상", func(*pageInput) {}, nil, true, false},
		{"판정 정보를 받은 적 없음", func(in *pageInput) { in.State, in.StateErr = nil, errors.New("connection refused") },
			[]string{"판정 정보를 가져오지 못함: connection refused"}, false, false},
		{"조회 실패, 마지막 결과 있음", func(in *pageInput) { in.StateErr = errors.New("deadline exceeded") },
			[]string{"판정 정보를 가져오지 못함: deadline exceeded", "흐리게"}, true, true},
		{"아직 판정 전", func(in *pageInput) {
			in.State.GeneratedAt = nil
			in.State.Observation = &detpb.Observation{Message: "아직 판정하지 않음"}
		}, []string{"아직 판정하지 않음"}, true, false},
		{"판정이 오래됨", func(in *pageInput) { in.State.GeneratedAt = tsAt(40) }, []string{"판정이 20초 동안 갱신되지 않음"}, true, false},
		{"Detection Engine 관측 실패", func(in *pageInput) {
			in.State.Observation = &detpb.Observation{Message: "Collector 조회 실패: unavailable", LastSuccessAt: tsAt(50)}
		}, []string{"관측 실패: Collector 조회 실패: unavailable", "12:00:50 UTC"}, true, false},
		{"메트릭 조회 실패", func(in *pageInput) { in.Metrics, in.MetricsErr = nil, errors.New("unavailable") },
			[]string{"메트릭을 가져오지 못함: unavailable"}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := testInput(testState(), &detpb.QueryResponse{})
			tt.change(&in)
			p := buildPage(in)
			all := strings.Join(p.Alerts, "\n")
			if len(tt.want) == 0 && len(p.Alerts) != 0 {
				t.Errorf("알림이 없어야 한다: %v", p.Alerts)
			}
			for _, w := range tt.want {
				if !strings.Contains(all, w) {
					t.Errorf("알림에 %q가 없다: %v", w, p.Alerts)
				}
			}
			if p.HasState != tt.hasState || p.Dim != tt.dim {
				t.Errorf("판정 정보 = %v, 흐리게 = %v, 기대 %v, %v", p.HasState, p.Dim, tt.hasState, tt.dim)
			}
		})
	}
}

// 메트릭 조회에 실패하면 현재값과 그래프를 비우고, 상태는 그대로 보여 준다.
func TestBuildPageMetricsFailure(t *testing.T) {
	in := testInput(testState(), nil)
	in.MetricsErr = errors.New("unavailable")
	p := buildPage(in)
	if s := p.Services[0]; s.Status != "WARN" || s.CPU != "-" || !s.CPUChart.Empty || !s.LatencyChart.Empty {
		t.Errorf("cart 카드 = %+v", s)
	}
}

// 버튼은 서로의 값을 유지하는 링크다.
func TestBuildPageLinks(t *testing.T) {
	in := testInput(testState(), &detpb.QueryResponse{})
	in.Range = parseRange("5m")
	p := buildPage(in)
	want := []Link{{"1분", "/?range=1m", false}, {"5분", "/?range=5m", true}, {"15분", "/?range=15m", false}}
	if !reflect.DeepEqual(p.Ranges, want) || p.RefreshSec != 5 ||
		p.RefreshLink != (Link{Label: "자동 갱신 끄기", URL: "/?range=5m&refresh=off"}) {
		t.Errorf("자동 갱신 켜짐: 범위 %v, 갱신 %d초, 버튼 %v", p.Ranges, p.RefreshSec, p.RefreshLink)
	}

	in.Refresh = false
	p = buildPage(in)
	if p.RefreshSec != 0 || p.Ranges[0].URL != "/?range=1m&refresh=off" ||
		p.RefreshLink != (Link{Label: "자동 갱신 켜기", URL: "/?range=5m"}) {
		t.Errorf("자동 갱신 꺼짐: 범위 %v, 갱신 %d초, 버튼 %v", p.Ranges, p.RefreshSec, p.RefreshLink)
	}
}

func TestParseRange(t *testing.T) {
	for v, want := range map[string]time.Duration{"1m": time.Minute, "5m": 5 * time.Minute, "15m": 15 * time.Minute, "": 15 * time.Minute, "2h": 15 * time.Minute} {
		if got := parseRange(v).Dur; got != want {
			t.Errorf("parseRange(%q) = %v, 기대 %v", v, got, want)
		}
	}
}

// 조회에 실패하면 마지막으로 받은 판정 결과를 쓰고, 받은 적이 없으면 nil이다.
func TestStateCache(t *testing.T) {
	var c stateCache
	if got := c.keep(nil, errors.New("down")); got != nil {
		t.Errorf("받은 적 없을 때 = %v, 기대 nil", got)
	}
	first := testState()
	if got := c.keep(first, nil); got != first {
		t.Error("성공한 결과를 돌려주지 않았다")
	}
	if got := c.keep(nil, errors.New("down")); got != first {
		t.Error("실패했을 때 마지막 결과를 돌려주지 않았다")
	}
}
