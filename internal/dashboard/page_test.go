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

func u32(v uint32) *uint32 { return &v }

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
			{Name: "node-a", Status: detpb.NodeStatus_NODE_STATUS_UP, LastHeartbeatAt: tsAt(57), AgentStartedAt: tsAt(-100)},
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

// testRows는 at(55) 보고다. cart-1은 정상(3ms, CPU 20%), cart-2는 timeout(CPU 90%)이다.
func testRows() *detpb.QueryResponse {
	limit := f64(200)
	var r rows
	r.pod("node-a", 55, "cart-1", "cart", ok, f64(3), ctrIn{cpu: f64(40), limit: limit, memMiB: u64(100)})
	r.pod("node-b", 55, "cart-2", "cart", timeout, nil, ctrIn{cpu: f64(180), limit: limit, memMiB: u64(50)})
	r.report("node-a", 55, f64(20), f64(30))
	return &r.resp
}

func firing(id uint64, sev detpb.Severity, target string, started, detected int) *detpb.Incident {
	return &detpb.Incident{Id: id, State: detpb.IncidentState_INCIDENT_STATE_FIRING, Severity: sev, Target: target,
		Title: target, StartedAt: tsAt(started), DetectedAt: tsAt(detected), Affected: []string{target}}
}

// 전체 판정은 판정 전 → 관측 실패 → 장애(critical) → 주의(warning 또는 정상이 아닌 대상) → 정상 순서로 정한다.
func TestBuildPageVerdict(t *testing.T) {
	warn, crit := detpb.Severity_SEVERITY_WARNING, detpb.Severity_SEVERITY_CRITICAL
	tests := []struct {
		name   string
		change func(st *detpb.State)
		want   Verdict
	}{
		{"정상이 아닌 대상만 있음", func(*detpb.State) {}, Verdict{Label: "주의", Sub: "정상이 아닌 서비스·노드 있음", Class: "warn", Icon: "WARN"}},
		{"warning 진행 중", func(st *detpb.State) {
			st.Incidents = []*detpb.Incident{firing(1, warn, "service:shop/cart", 30, 40)}
		}, Verdict{Label: "주의", Sub: "warning 1 진행 중", Class: "warn", Icon: "WARN"}},
		{"critical 진행 중", func(st *detpb.State) {
			st.Incidents = []*detpb.Incident{firing(2, crit, "node:node-b", 30, 40), firing(1, warn, "service:shop/cart", 30, 40)}
		}, Verdict{Label: "장애", Sub: "critical 1 · warning 1 진행 중", Class: "down", Icon: "DOWN"}},
		{"모두 정상", func(st *detpb.State) {
			st.Services = st.Services[1:]
			st.Nodes = st.Nodes[:1]
		}, Verdict{Label: "정상", Sub: "진행 중 장애 없음", Class: "up", Icon: "UP"}},
		{"관측 실패", func(st *detpb.State) {
			st.Observation = &detpb.Observation{Message: "Collector 조회 실패", LastSuccessAt: tsAt(50)}
		}, Verdict{Label: "관측 실패", Sub: "12:00:50 판정 기준", Class: "obs", Icon: "UNKNOWN"}},
		{"판정 전", func(st *detpb.State) {
			st.GeneratedAt = nil
			st.Observation = &detpb.Observation{Message: "아직 판정하지 않음"}
		}, Verdict{Label: "판정 전", Sub: "아직 판정하지 않음", Class: "unknown", Icon: "UNKNOWN"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := testState()
			tt.change(st)
			if got := buildPage(testInput(st, &detpb.QueryResponse{})).Verdict; got != tt.want {
				t.Errorf("판정 = %+v, 기대 %+v", got, tt.want)
			}
		})
	}
}

// 수집 경로 칩은 판정 조회 실패 → 관측 실패 → 메트릭 조회 실패 → 정상 순서로 정한다.
func TestBuildPagePipeline(t *testing.T) {
	tests := []struct {
		name         string
		change       func(in *pageInput)
		label, class string
	}{
		{"정상", func(*pageInput) {}, "수집 정상", "up"},
		{"판정 조회 실패", func(in *pageInput) { in.StateErr = errors.New("down") }, "판정 조회 실패", "down"},
		{"관측 실패", func(in *pageInput) { in.State.Observation = &detpb.Observation{Message: "x"} }, "수집 실패", "down"},
		{"메트릭 조회 실패", func(in *pageInput) { in.MetricsErr = errors.New("down") }, "메트릭 조회 실패", "warn"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := testInput(testState(), &detpb.QueryResponse{})
			tt.change(&in)
			p := buildPage(in)
			if p.Pipeline.Label != tt.label || p.Pipeline.Class != tt.class || p.Pipeline.Tip == "" {
				t.Errorf("수집 경로 = %+v, 기대 %s %s", p.Pipeline, tt.label, tt.class)
			}
		})
	}
}

func TestBuildPageHeader(t *testing.T) {
	p := buildPage(testInput(testState(), testRows()))
	if !p.HasState || p.Dim || len(p.Alerts) != 0 {
		t.Fatalf("판정 정보 = %v, 흐리게 = %v, 알림 = %v", p.HasState, p.Dim, p.Alerts)
	}
	if p.StateClock != "12:00:58 UTC" || p.StateAge != "2초 전" || p.NodeCount != 2 || p.ServiceCount != 2 {
		t.Errorf("상단 = %q %q, 노드 %d, 서비스 %d", p.StateClock, p.StateAge, p.NodeCount, p.ServiceCount)
	}
	wantSvc := []Count{{"UP", "up", 1}, {"WARN", "warn", 1}, {"DOWN", "down", 0}, {"SUSPECTED", "suspected", 0}, {"UNKNOWN", "unknown", 0}}
	wantNode := []Count{{"UP", "up", 1}, {"WARN", "warn", 0}, {"UNREACHABLE", "down", 1}, {"SUSPECTED", "suspected", 0}}
	if !reflect.DeepEqual(p.ServiceSummary, wantSvc) || !reflect.DeepEqual(p.NodeSummary, wantNode) {
		t.Errorf("요약 = %v / %v", p.ServiceSummary, p.NodeSummary)
	}
}

// 서비스 칸: 화면에는 지연(또는 실패 결과)과 CPU 한 줄만, 인스턴스·노드·이유·메모리는 툴팁에 둔다.
func TestBuildPageServiceTiles(t *testing.T) {
	p := buildPage(testInput(testState(), testRows()))
	cart, front := p.Services[0], p.Services[1]
	if cart.Name != "cart" || cart.ID != "shop/cart" || cart.Status != "WARN" || cart.Class != "warn" || !cart.Problem ||
		cart.Target != "service:shop/cart" {
		t.Errorf("cart 칸 = %+v", cart)
	}
	// 마지막 구간에 실패한 인스턴스가 있으면 지연 대신 실패 결과를 보여 준다. CPU 90%는 기준(80%) 이상이다.
	if want := []ValuePart{{"timeout", "bad"}, {"90%", "over"}}; !reflect.DeepEqual(cart.Values, want) {
		t.Errorf("cart 값 = %v, 기대 %v", cart.Values, want)
	}
	wantTip := "cart · WARN\n일부 인스턴스 실패\nshop/cart-1 · node-a · 정상\nshop/cart-2 · node-b · 실패 (timeout)\n메모리 150 MiB"
	if cart.Tip != wantTip {
		t.Errorf("cart 툴팁 = %q, 기대 %q", cart.Tip, wantTip)
	}
	if front.Problem || front.Class != "up" || !reflect.DeepEqual(front.Values, []ValuePart{{"인스턴스 없음", "bad"}}) {
		t.Errorf("front 칸 = %+v", front)
	}
}

// 서비스 값: 정상 지연과 CPU, 준비 중, 관측 불가를 구분한다.
func TestServiceValues(t *testing.T) {
	th := &detpb.Thresholds{PodCpuLimitPercent: 80, ProbeLatencyMs: 100}
	healthy := []*detpb.Instance{{State: detpb.InstanceState_INSTANCE_STATE_HEALTHY}}
	pending := []*detpb.Instance{{State: detpb.InstanceState_INSTANCE_STATE_PENDING}}
	tests := []struct {
		name  string
		insts []*detpb.Instance
		sm    ServiceMetrics
		want  []ValuePart
	}{
		{"정상", healthy, ServiceMetrics{Latency: Series{f64(12.34)}, CPU: Series{f64(1.94)}, Fail: []string{""}},
			[]ValuePart{{"12.3 ms", ""}, {"1.9%", ""}}},
		{"지연이 기준 이상", healthy, ServiceMetrics{Latency: Series{f64(150)}, CPU: Series{nil}, Fail: []string{""}},
			[]ValuePart{{"150 ms", "over"}}},
		{"준비 중", pending, ServiceMetrics{Latency: Series{nil}, CPU: Series{nil}, Fail: []string{""}},
			[]ValuePart{{"준비 중", "dim"}}},
		{"값 없음", healthy, ServiceMetrics{Latency: Series{nil}, CPU: Series{nil}, Fail: []string{""}},
			[]ValuePart{{"관측 불가", "dim"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := serviceValues(tt.insts, tt.sm, th); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("값 = %v, 기대 %v", got, tt.want)
			}
		})
	}
}

// 노드 칸: 평소에는 CPU·메모리, 연락이 끊기면 Heartbeat 경과 시간을 앞에 둔다. 영향 대상에는 그 노드의 서비스가 들어간다.
func TestBuildPageNodeTiles(t *testing.T) {
	p := buildPage(testInput(testState(), testRows()))
	a, b := p.Nodes[0], p.Nodes[1]
	if a.Problem || a.Class != "up" || !reflect.DeepEqual(a.Values, []ValuePart{{"CPU 20%", ""}, {"메모리 30%", ""}}) {
		t.Errorf("node-a 칸 = %+v", a)
	}
	if a.Target != "node:node-a" || a.Aff != "node:node-a service:shop/cart" {
		t.Errorf("node-a 대상 = %q, 영향 %q", a.Target, a.Aff)
	}
	if !strings.Contains(a.Tip, "마지막 Heartbeat 12:00:57 UTC (3초 전)") || !strings.Contains(a.Tip, "Agent 시작 11:58:20 UTC") {
		t.Errorf("node-a 툴팁 = %q", a.Tip)
	}
	if !b.Problem || b.Status != "UNREACHABLE" || b.Class != "down" ||
		!reflect.DeepEqual(b.Values, []ValuePart{{"HB 30초", "bad"}, {"수집 없음", "dim"}}) {
		t.Errorf("node-b 칸 = %+v", b)
	}
	if !strings.HasPrefix(b.Tip, "node-b · UNREACHABLE\nHeartbeat 끊김\n") {
		t.Errorf("node-b 툴팁 = %q", b.Tip)
	}
}

// 범례는 서비스 순서대로 색을 정하고, 이름을 누르면 그 서비스만 남기는 주소(focus)로 간다. 다시 누르면 해제한다.
func TestBuildPageLegendAndFocus(t *testing.T) {
	in := testInput(testState(), testRows())
	in.Focus = "shop/cart"
	p := buildPage(in)
	want := []LegendItem{
		{ID: "shop/cart", Name: "cart", Color: 1, On: true, URL: "/?range=1m"},
		{ID: "shop/front", Name: "front", Color: 2, On: false, URL: "/?focus=shop%2Ffront&range=1m"},
	}
	if p.Focus != "shop/cart" || !reflect.DeepEqual(p.Legend, want) {
		t.Errorf("고정 %q, 범례 %+v", p.Focus, p.Legend)
	}
	if p.Ranges[0].URL != "/?focus=shop%2Fcart&range=1m" {
		t.Errorf("범위 버튼이 고정한 서비스를 유지하지 않는다: %v", p.Ranges)
	}
	// 판정 결과에 없는 서비스는 고정하지 않는다.
	in.Focus = "shop/none"
	if p := buildPage(in); p.Focus != "" || p.Legend[0].On {
		t.Errorf("없는 서비스를 고정했다: %q", p.Focus)
	}
}

// 그래프 세 개: 응답 지연·CPU·메모리. 기준값은 Detection Engine 값을 쓰고, 그 그래프 규칙의 서비스 장애 구간을 칠한다.
func TestBuildPageCharts(t *testing.T) {
	st := testState()
	inc := firing(1, detpb.Severity_SEVERITY_WARNING, "service:shop/cart", 30, 40)
	inc.Rule = detpb.Rule_RULE_LATENCY_HIGH
	nodeInc := firing(2, detpb.Severity_SEVERITY_WARNING, "node:node-a", 30, 40)
	nodeInc.Rule = detpb.Rule_RULE_CPU_HIGH // 노드 CPU 장애는 서비스 CPU 그래프에 칠하지 않는다
	st.Incidents = []*detpb.Incident{inc, nodeInc}
	p := buildPage(testInput(st, testRows()))
	if len(p.Charts) != 3 || p.Charts[0].Title != "응답 지연" || p.Charts[1].Title != "CPU" || p.Charts[2].Title != "메모리" {
		t.Fatalf("그래프 = %v", p.Charts)
	}
	lat, cpu, mem := p.Charts[0], p.Charts[1], p.Charts[2]
	if !lat.HasLine || lat.Max != 150 || !cpu.HasLine || cpu.Max != 100 || !near(cpu.LineY, 40) || mem.HasLine {
		t.Errorf("축·기준선: 지연 %v %v, CPU %v %v %v, 메모리 %v", lat.HasLine, lat.Max, cpu.HasLine, cpu.Max, cpu.LineY, mem.HasLine)
	}
	if want := []Span{{X: 300, W: 300, Class: "warning"}}; !reflect.DeepEqual(lat.Shades, want) || len(cpu.Shades) != 0 {
		t.Errorf("장애 구간 = %v / %v", lat.Shades, cpu.Shades)
	}
	if len(lat.Lines) != 2 || lat.Lines[0].ID != "shop/cart" || lat.Lines[1].Color != 2 {
		t.Errorf("선 = %+v", lat.Lines)
	}
	// 시간 눈금: 1분 범위는 20초 간격, 양 끝은 빼고 칸 안쪽만
	want := []AxisTick{{Pos: 100.0 / 3, Label: "12:00:20"}, {Pos: 200.0 / 3, Label: "12:00:40"}}
	if len(p.TimeTicks) != 2 || !near(p.TimeTicks[0].Pos, want[0].Pos) || p.TimeTicks[1].Label != want[1].Label {
		t.Errorf("시간 눈금 = %v", p.TimeTicks)
	}
}

// 기준값이 없는 결과(이전 Detection Engine)면 기준선을 그리지 않는다.
func TestBuildPageWithoutThresholds(t *testing.T) {
	st := testState()
	st.Thresholds = nil
	p := buildPage(testInput(st, &detpb.QueryResponse{}))
	if p.Charts[0].HasLine || p.Charts[1].HasLine {
		t.Error("기준값이 없는데 기준선이 있다")
	}
}

// 장애: 진행 중을 먼저, 시각은 발생 기준(발생 · 탐지 +지연 · 진행), 근거 샘플은 값 칩으로 보여 준다.
func TestBuildPageIncidents(t *testing.T) {
	st := testState()
	resolved := detpb.IncidentState_INCIDENT_STATE_RESOLVED
	open := firing(2, detpb.Severity_SEVERITY_CRITICAL, "node:node-b", 20, 45)
	open.Title = "node-b 연락 두절"
	open.Affected = []string{"node:node-b", "service:shop/cart"}
	open.Evidence = &detpb.Evidence{Source: "heartbeat", Metric: "heartbeat_age_seconds", Threshold: f64(20), Note: "Heartbeat 20초 넘게 없음",
		Samples: []*detpb.EvidenceSample{{ObservedAt: tsAt(20), Target: "node-b", Value: f64(24.3)}}}
	open.Changes = []*detpb.IncidentChange{{At: tsAt(50), Severity: detpb.Severity_SEVERITY_CRITICAL, Note: "warning → critical"}}
	st.Incidents = []*detpb.Incident{
		{Id: 3, State: resolved, Severity: detpb.Severity_SEVERITY_WARNING, Title: "front 응답 지연", Target: "service:shop/front",
			StartedAt: tsAt(0), DetectedAt: tsAt(10), RecoveredAt: tsAt(40), Affected: []string{"service:shop/front"},
			Evidence:         &detpb.Evidence{Metric: "probe_latency_ms", Threshold: f64(100), Required: u32(3)},
			RecoveryEvidence: &detpb.Evidence{Metric: "probe_latency_ms", Threshold: f64(100), Required: u32(3)}},
		open,
		{Id: 1, State: resolved, Severity: detpb.Severity_SEVERITY_WARNING, Title: "old"},
	}
	p := buildPage(testInput(st, &detpb.QueryResponse{}))
	if len(p.Open) != 1 || p.Open[0].ID != 2 || len(p.Closed) != 2 || p.Closed[0].ID != 3 || p.Closed[1].ID != 1 {
		t.Fatalf("열린 장애 %v, 닫힌 장애 %v", p.Open, p.Closed)
	}
	o := p.Open[0]
	if o.Severity != "CRITICAL" || o.Class != "down" || o.Icon != "DOWN" || o.Title != "node-b 연락 두절" ||
		o.Started != "12:00:20" || o.DetectDelay != "+25초" || o.Elapsed != "40초" || o.Recovered != "" {
		t.Errorf("열린 장애 = %+v", o)
	}
	if o.Aff != "node:node-b service:shop/cart" ||
		!reflect.DeepEqual(o.Affected, []AffectedTag{{Name: "node-b", Node: true}, {Name: "cart"}}) || o.MoreAffected != 0 {
		t.Errorf("영향 = %q %v %d", o.Aff, o.Affected, o.MoreAffected)
	}
	if e := o.Evidence; e.Crit != "≥ 20초" || !reflect.DeepEqual(e.Chips, []Chip{{Text: "24초", Class: "over", Tip: "12:00:20 UTC\nnode-b"}}) ||
		!strings.Contains(e.Tip, "Heartbeat 20초 넘게 없음") {
		t.Errorf("열린 장애 근거 = %+v", e)
	}
	if c := o.Changes; len(c) != 1 || c[0].At != "12:00:50" || !strings.Contains(c[0].Tip, "warning → critical") {
		t.Errorf("변경 기록 = %+v", c)
	}
	c := p.Closed[0]
	if c.Class != "warn" || c.Started != "12:00:00" || c.Recovered != "12:00:40" || c.Elapsed != "40초" ||
		c.Recovery == nil || c.Recovery.Crit != "< 100 ms · 3회" || c.Evidence.Crit != "≥ 100 ms · 3회" {
		t.Errorf("닫힌 장애 = %+v", c)
	}
}

// 영향 대상이 4개보다 많으면 3개만 보여 주고 나머지는 개수와 툴팁으로 둔다.
func TestAffectedTags(t *testing.T) {
	tags, more, tip := affectedTags([]string{"node:n", "service:s/a", "service:s/b", "service:s/c", "path:n->m"})
	if len(tags) != 3 || more != 2 || tip != "영향받는 나머지\nc\nn→m" {
		t.Errorf("태그 %v, 나머지 %d, 툴팁 %q", tags, more, tip)
	}
	if tags, more, _ := affectedTags([]string{"node:n", "service:s/a"}); len(tags) != 2 || more != 0 {
		t.Errorf("짧은 목록 = %v, %d", tags, more)
	}
}

// 근거 칩: 결과 분류, 기준 이상 값, 복구 근거의 정상 값을 구분하고 단위를 붙인다.
func TestEvidenceChips(t *testing.T) {
	e := &detpb.Evidence{Source: "cgroup", Metric: "pod_cpu_limit_percent", Threshold: f64(80), Required: u32(3), Note: "CPU 3회 연속 80% 이상",
		Samples: []*detpb.EvidenceSample{{ObservedAt: tsAt(1), Target: "shop/a", Value: f64(85.2)}, {ObservedAt: tsAt(2), Target: "shop/a", Value: f64(7.5)}}}
	v := evidenceView(e, false)
	if v.Crit != "≥ 80% · 3회" || len(v.Chips) != 2 || v.Chips[0] != (Chip{Text: "85%", Class: "over", Tip: "12:00:01 UTC\nshop/a"}) ||
		v.Chips[1].Text != "7.5%" || v.Chips[1].Class != "" {
		t.Errorf("CPU 근거 = %+v", v)
	}
	if !strings.Contains(v.Tip, "CPU 3회 연속 80% 이상") || !strings.Contains(v.Tip, "cgroup · pod_cpu_limit_percent") {
		t.Errorf("근거 툴팁 = %q", v.Tip)
	}
	if r := evidenceView(e, true); r.Crit != "< 80% · 3회" || r.Chips[1].Class != "ok" || r.Chips[0].Class != "" {
		t.Errorf("복구 근거 = %+v", r)
	}
	probe := &detpb.Evidence{Metric: "probe_result", Required: u32(3), Samples: []*detpb.EvidenceSample{
		{Result: str("timeout")}, {Result: str("ok"), Value: f64(3.21)}, {Result: str("ok")},
	}}
	if v := evidenceView(probe, false); v.Crit != "3회 연속" || v.Chips[0].Text != "timeout" || v.Chips[0].Class != "bad" ||
		v.Chips[1].Text != "3.2 ms" || v.Chips[1].Class != "ok" || v.Chips[2].Text != "ok" || v.Chips[2].Class != "ok" {
		t.Errorf("헬스체크 근거 = %+v", v)
	}
	if v := evidenceView(nil, false); len(v.Chips) != 0 || v.Crit != "" {
		t.Errorf("근거 없음 = %+v", v)
	}
}

// 타임라인: 범위와 겹치는 장애를 막대로 그린다. 발생~탐지는 옅게, 겹치면 다음 줄로 내린다. 위치는 칸 폭 대비 %다.
func TestBuildTimeline(t *testing.T) {
	resolved := detpb.IncidentState_INCIDENT_STATE_RESOLVED
	open := firing(2, detpb.Severity_SEVERITY_CRITICAL, "node:node-b", 20, 45)
	old := &detpb.Incident{Id: 3, State: resolved, Severity: detpb.Severity_SEVERITY_WARNING, Target: "service:shop/front",
		StartedAt: tsAt(0), DetectedAt: tsAt(6), RecoveredAt: tsAt(40)}
	gone := &detpb.Incident{Id: 1, State: resolved, StartedAt: tsAt(-90), DetectedAt: tsAt(-80), RecoveredAt: tsAt(-70)}
	tl := buildTimeline([]*detpb.Incident{open, old, gone}, at(60), time.Minute)
	if tl.Lanes != 2 || len(tl.Bars) != 2 {
		t.Fatalf("타임라인 = %+v", tl)
	}
	f, o := tl.Bars[0], tl.Bars[1] // 발생 순서
	if f.Label != "front" || f.Lane != 0 || !near(f.Left, 0) || !near(f.Pre, 10) || !near(f.On, 56.67) || !f.Done || f.Class != "warning" {
		t.Errorf("front 막대 = %+v", f)
	}
	if o.Label != "node-b" || o.Lane != 1 || !near(o.Left, 33.33) || !near(o.Pre, 41.67) || !near(o.On, 25) || o.Done || o.Class != "critical" {
		t.Errorf("node-b 막대 = %+v", o)
	}
	if !strings.Contains(o.Tip, "발생 12:00:20 · 탐지 12:00:45 · 진행 중") {
		t.Errorf("node-b 툴팁 = %q", o.Tip)
	}
}

func TestDur(t *testing.T) {
	for d, want := range map[time.Duration]string{40 * time.Second: "40초", 125 * time.Second: "2분 5초", 63 * time.Minute: "1시간 3분", -time.Second: "0초"} {
		if got := dur(d); got != want {
			t.Errorf("dur(%v) = %q, 기대 %q", d, got, want)
		}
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

// 메트릭 조회에 실패하면 값과 그래프를 비우고, 상태는 그대로 보여 준다.
func TestBuildPageMetricsFailure(t *testing.T) {
	in := testInput(testState(), nil)
	in.MetricsErr = errors.New("unavailable")
	p := buildPage(in)
	if s := p.Services[0]; s.Status != "WARN" || !reflect.DeepEqual(s.Values, []ValuePart{{"관측 불가", "dim"}}) {
		t.Errorf("cart 칸 = %+v", s)
	}
	if c := p.Charts[1]; len(c.Lines[0].Points) != 0 || len(c.Gaps) != 1 {
		t.Errorf("CPU 그래프 = %+v", c)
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
