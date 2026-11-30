package dashboard

import (
	"errors"
	"strings"
	"testing"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// topoState는 at(58)에 만든 판정 결과다. cart-2와 email-1은 연결 보고가 오래된 node-b에 있다.
func topoState() *detpb.State {
	inst := func(pod, node string) *detpb.Instance {
		return &detpb.Instance{Pod: pod, Node: node, State: detpb.InstanceState_INSTANCE_STATE_HEALTHY}
	}
	up, warn := detpb.ServiceStatus_SERVICE_STATUS_UP, detpb.ServiceStatus_SERVICE_STATUS_WARN
	return &detpb.State{
		GeneratedAt: tsAt(58), Observation: &detpb.Observation{Ok: true, LastSuccessAt: tsAt(58)},
		Services: []*detpb.Service{
			{Id: "shop/front", Name: "front", Status: up, Instances: []*detpb.Instance{inst("shop/front-1", "node-a")}},
			{Id: "shop/cart", Name: "cart", Status: warn, Reason: "일부 인스턴스 실패",
				Instances: []*detpb.Instance{inst("shop/cart-1", "node-a"), inst("shop/cart-2", "node-b")}},
			{Id: "shop/email", Name: "email", Status: up, Instances: []*detpb.Instance{inst("shop/email-1", "node-b")}},
			{Id: "shop/ad", Name: "ad", Status: up, Instances: []*detpb.Instance{inst("shop/ad-1", "node-a")}},
			{Id: "shop/pay", Name: "pay", Status: up,
				Instances: []*detpb.Instance{inst("shop/pay-1", "node-a"), inst("shop/pay-2", "node-a")}},
		},
	}
}

// topoRows는 연결 조회 결과다. node-a 보고는 at(45)·at(50)·at(55), node-b 보고는 at(30)이 마지막이다(20초보다 오래됨).
// 선: front → cart(정상), cart → redis(지연, 연결 4개, 판정 대상 밖), front → 외부 주소, ops/mon → front.
func topoRows() *detpb.QueryConnectionsResponse {
	resp := &detpb.QueryConnectionsResponse{}
	for _, sec := range []int{45, 50, 55} {
		resp.Reports = append(resp.Reports, &detpb.ConnectionReportRow{ObservedAt: tsAt(sec), Node: "node-a", AgentId: "agent-a"})
		resp.Connections = append(resp.Connections,
			crow(sec, "front-1", "front", "10.96.0.10:7070", "shop/cart", 1, 0, 0, f64(5)),
			crow(sec, "cart-1", "cart", "10.96.0.20:6379", "shop/redis", 4, 0, 0, f64(150)))
	}
	resp.Reports = append(resp.Reports, &detpb.ConnectionReportRow{ObservedAt: tsAt(30), Node: "node-b", AgentId: "agent-b"})
	mon := crow(55, "mon-1", "mon", "10.96.0.30:80", "shop/front", 1, 0, 0, f64(2))
	mon.Namespace = "ops"
	resp.Connections = append(resp.Connections, crow(55, "front-1", "front", "10.1.1.1:443", "", 1, 0, 0, f64(40)), mon)
	// pay-1은 마지막 보고(at(55))에서 소켓을 읽지 못했다. ad-1의 읽기 실패는 그 전 보고라 지금은 본 것으로 친다.
	netns, readErr := pb.MissingSource_MISSING_SOURCE_POD_NETNS, pb.MissingReason_MISSING_REASON_READ_ERROR
	resp.Missing = []*detpb.MissingRow{
		{ObservedAt: tsAt(55), Node: "node-a", Source: netns, Target: "shop/pay-1", Field: "connections", Reason: readErr},
		{ObservedAt: tsAt(50), Node: "node-a", Source: netns, Target: "shop/ad-1", Field: "connections", Reason: readErr},
	}
	return resp
}

// topoInputOf는 at(60)에 기본 범위(5분), 전체 namespace로 서비스 토폴로지를 만드는 재료다.
func topoInputOf(st *detpb.State, conns *detpb.QueryConnectionsResponse) topoInput {
	return topoInput{Now: at(60), Range: parseTopoRange(""), Refresh: true, RefreshSec: 5, Rule: testRule, State: st, Conns: conns}
}

// boxByID는 칸 목록에서 ID로 칸을 찾는다. 없으면 테스트를 멈춘다.
func boxByID(t *testing.T, boxes []TopoBox, id string) TopoBox {
	t.Helper()
	for _, b := range boxes {
		if b.ID == id {
			return b
		}
	}
	t.Fatalf("칸 %q가 없다", id)
	return TopoBox{}
}

func boxIDs(boxes []TopoBox) []string {
	var out []string
	for _, b := range boxes {
		out = append(out, b.ID)
	}
	return out
}

// 서비스 토폴로지의 기본 범위는 5분이다. 범위 목록은 기존 화면과 같다.
func TestParseTopoRange(t *testing.T) {
	for v, want := range map[string]string{"": "5m", "1m": "1m", "5m": "5m", "15m": "15m", "2h": "5m"} {
		if got := parseTopoRange(v).Value; got != want {
			t.Errorf("parseTopoRange(%q) = %q, 기대 %q", v, got, want)
		}
	}
}

// Pod가 있는 노드의 마지막 연결 보고가 오래됐거나, 그 보고에 그 Pod나 노드 전체의 missing이 있으면 보지 못한 Pod다.
func TestUnseenPods(t *testing.T) {
	st := topoState()
	st.Services = append(st.Services, &detpb.Service{Id: "shop/x", Instances: []*detpb.Instance{
		{Pod: "shop/x-1", Node: "node-c"}, // 연결 보고가 없는 노드
		{Pod: "shop/x-2", Node: "node-d"}, // 마지막 보고에 노드 전체 missing(Kubernetes 목록 조회 실패)
	}})
	rows := topoRows()
	rows.Reports = append(rows.Reports, &detpb.ConnectionReportRow{ObservedAt: tsAt(50), Node: "node-d"})
	rows.Missing = append(rows.Missing, &detpb.MissingRow{ObservedAt: tsAt(50), Node: "node-d",
		Source: pb.MissingSource_MISSING_SOURCE_KUBERNETES_API, Target: "node-d", Field: "connections", Reason: pb.MissingReason_MISSING_REASON_READ_ERROR})

	got := unseenPods(st, rows, at(60), testRule.StaleAfter)
	want := map[string]string{
		"shop/cart-2":  "node-b의 마지막 연결 보고 30초 전",
		"shop/email-1": "node-b의 마지막 연결 보고 30초 전",
		"shop/pay-1":   "연결을 읽지 못함 (pod_netns · read_error)",
		"shop/x-1":     "node-c의 연결 보고 없음",
		"shop/x-2":     "node-d 전체 연결을 읽지 못함 (kubernetes_api · read_error)",
	}
	if len(got) != len(want) {
		t.Errorf("보지 못한 Pod = %v", got)
	}
	for pod, why := range want {
		if got[pod] != why {
			t.Errorf("%s 이유 = %q, 기대 %q", pod, got[pod], why)
		}
	}
}

// 서비스 칸: 상태 색은 Detection Engine 판정, 테두리는 연결 관측(실선·점선), 빗금은 보지 못함이다.
func TestBuildTopologyBoxes(t *testing.T) {
	p := buildTopology(topoInputOf(topoState(), topoRows()))
	wantIDs := "ext:10.1.1.1:443 ops/mon shop/ad shop/cart shop/email shop/front shop/pay shop/redis"
	if got := boxIDs(p.Boxes); len(got) != 8 {
		t.Fatalf("칸 = %v, 기대 %s", got, wantIDs)
	}
	tests := []struct {
		id                       string
		class, icon, status, obs string
		dashed, hatch            bool
	}{
		{"shop/front", "up", "UP", "UP", "나감 2 · 들어옴 1", false, false},
		{"shop/cart", "warn", "WARN", "WARN", "수집 실패 Pod 1개", false, false},
		// 모든 Pod의 연결을 수집하지 못했고 연결도 없으면 "수집 실패"(빗금). "연결 없음"(점선)과 구분한다.
		{"shop/email", "up", "UP", "UP", "수집 실패", false, true},
		{"shop/ad", "up", "UP", "UP", "연결 없음", true, false},
		{"shop/pay", "up", "UP", "UP", "연결 없음 · 수집 실패 Pod 1개", true, false},
		// 감시 대상 밖은 상태 색 없이 흰 바탕, 이름을 붙이지 못한 상대는 회색 외부 주소 칸이다.
		{"shop/redis", "none", "", "감시 대상 아님", "들어옴 1", false, false},
		{"ops/mon", "none", "", "감시 대상 아님", "나감 1", false, false},
		{"ext:10.1.1.1:443", "ext", "", "10.1.1.1:443", "들어옴 1", false, false},
	}
	for _, tt := range tests {
		b := boxByID(t, p.Boxes, tt.id)
		if b.Class != tt.class || b.Icon != tt.icon || b.Status != tt.status || b.Obs != tt.obs || b.Dashed != tt.dashed || b.Hatch != tt.hatch {
			t.Errorf("%s 칸 = %+v", tt.id, b)
		}
	}
	if b := boxByID(t, p.Boxes, "ext:10.1.1.1:443"); b.Name != "외부 주소" {
		t.Errorf("외부 칸 이름 = %q", b.Name)
	}
	// 위쪽 줄의 칸 수: 서비스와 외부 주소를 나눠 센다.
	if p.Counts != "서비스 7 · 외부 주소 1" {
		t.Errorf("칸 수 = %q", p.Counts)
	}
	cart := boxByID(t, p.Boxes, "shop/cart")
	for _, w := range []string{"cart · WARN", "shop/cart", "일부 인스턴스 실패", "shop/cart-2 · node-b · node-b의 마지막 연결 보고 30초 전"} {
		if !strings.Contains(cart.Tip, w) {
			t.Errorf("cart 툴팁에 %q가 없다: %q", w, cart.Tip)
		}
	}
	if redis := boxByID(t, p.Boxes, "shop/redis"); !strings.Contains(redis.Tip, "감시 대상 아님") {
		t.Errorf("redis 툴팁 = %q", redis.Tip)
	}
	if len(p.Alerts) != 0 {
		t.Errorf("알림 = %v", p.Alerts)
	}
}

// namespace를 고르면 그 namespace에서 나가는 연결만 그린다. 칸은 그 namespace의 서비스와 그려진 선의 양 끝이다.
func TestBuildTopologyNamespaceFilter(t *testing.T) {
	in := topoInputOf(topoState(), topoRows())
	in.Namespace = "shop"
	p := buildTopology(in)
	if got := strings.Join(boxIDs(p.Boxes), " "); strings.Contains(got, "ops/mon") || !strings.Contains(got, "shop/redis") || len(p.Boxes) != 7 {
		t.Errorf("shop 칸 = %s", got)
	}
	if len(p.Edges) != 3 {
		t.Errorf("shop 선 %d개, 기대 3개: %+v", len(p.Edges), p.Edges)
	}
	for _, e := range p.Edges {
		if e.From == "ops/mon" {
			t.Errorf("다른 namespace에서 나가는 선을 그렸다: %+v", e)
		}
	}

	in.Namespace = "ops"
	p = buildTopology(in)
	if got := boxIDs(p.Boxes); len(got) != 2 || got[0] != "ops/mon" || got[1] != "shop/front" || len(p.Edges) != 1 {
		t.Errorf("ops 칸 = %v, 선 %+v", got, p.Edges)
	}

	// 칩: 전체 + 관측된 namespace. 다른 값(범위, 자동 갱신)은 유지한다.
	want := []Link{{"전체", "/topology?ns=&range=5m", false}, {"ops", "/topology?ns=ops&range=5m", true}, {"shop", "/topology?ns=shop&range=5m", false}}
	if len(p.Namespaces) != 3 || p.Namespaces[0] != want[0] || p.Namespaces[1] != want[1] || p.Namespaces[2] != want[2] {
		t.Errorf("namespace 칩 = %v", p.Namespaces)
	}
}

// 버튼: 범위와 자동 갱신은 서로의 값과 고른 namespace를 유지한다.
func TestBuildTopologyLinks(t *testing.T) {
	in := topoInputOf(topoState(), topoRows())
	in.Namespace = "shop"
	p := buildTopology(in)
	if p.RefreshSec != 5 || p.Ranges[1] != (Link{"5분", "/topology?ns=shop&range=5m", true}) ||
		p.RefreshLink != (Link{Label: "자동 갱신 끄기", URL: "/topology?ns=shop&range=5m&refresh=off"}) {
		t.Errorf("자동 갱신 켜짐: 범위 %v, 갱신 %d초, 버튼 %v", p.Ranges, p.RefreshSec, p.RefreshLink)
	}
	in.Refresh = false
	p = buildTopology(in)
	if p.RefreshSec != 0 || p.Ranges[0].URL != "/topology?ns=shop&range=1m&refresh=off" || p.RefreshLink.URL != "/topology?ns=shop&range=5m" {
		t.Errorf("자동 갱신 꺼짐: 범위 %v, 갱신 %d초, 버튼 %v", p.Ranges, p.RefreshSec, p.RefreshLink)
	}
	if p.RuleRTT != "100 ms" || p.RuleCount != 3 || p.RuleStale != "20초" || p.Clock != "12:01:00 UTC" {
		t.Errorf("기준 = %q %d %q, 시각 %q", p.RuleRTT, p.RuleCount, p.RuleStale, p.Clock)
	}
}

// Collector 조회가 실패하면 선을 그리지 않고 모든 서비스 칸을 "수집 실패"로 그린다(빈 지도가 "연결 없음"으로 보이지 않게).
func TestBuildTopologyCollectorFailure(t *testing.T) {
	in := topoInputOf(topoState(), nil)
	in.ConnsErr = errors.New("unavailable")
	p := buildTopology(in)
	if len(p.Edges) != 0 || len(p.Boxes) != 5 {
		t.Fatalf("선 %d개, 칸 %v", len(p.Edges), boxIDs(p.Boxes))
	}
	for _, b := range p.Boxes {
		if !b.Hatch || b.Dashed || b.Obs != "수집 실패" || !strings.Contains(b.Tip, "연결 정보를 가져오지 못함") {
			t.Errorf("%s 칸 = %+v", b.ID, b)
		}
	}
	if len(p.Alerts) != 1 || !strings.Contains(p.Alerts[0], "연결 정보를 가져오지 못함: unavailable") {
		t.Errorf("알림 = %v", p.Alerts)
	}
}

// 판정 결과를 받지 못하면 연결로만 칸을 만들고 상태 색을 칠하지 않는다. "감시 대상 아님"과 섞지 않는다.
func TestBuildTopologyWithoutState(t *testing.T) {
	in := topoInputOf(nil, topoRows())
	in.StateErr = errors.New("connection refused")
	p := buildTopology(in)
	if len(p.Boxes) != 5 || len(p.Edges) != 4 {
		t.Fatalf("칸 %v, 선 %d개", boxIDs(p.Boxes), len(p.Edges))
	}
	if b := boxByID(t, p.Boxes, "shop/front"); b.Class != "none" || b.Status != "판정 정보 없음" || b.Icon != "" {
		t.Errorf("front 칸 = %+v", b)
	}
	if len(p.Alerts) != 1 || !strings.Contains(p.Alerts[0], "판정 정보를 가져오지 못함: connection refused") {
		t.Errorf("알림 = %v", p.Alerts)
	}
	// 마지막으로 받은 판정 결과가 있으면 그 결과로 상태 색을 칠한다.
	in.State = topoState()
	p = buildTopology(in)
	if b := boxByID(t, p.Boxes, "shop/front"); b.Class != "up" || !strings.Contains(p.Alerts[0], "마지막으로 받은 판정 결과") {
		t.Errorf("front 칸 = %+v, 알림 %v", b, p.Alerts)
	}
}

// 선: 색(정상·지연·실패), 굵기(연결 수), 라벨(RTT 또는 연결 실패), 오래됨(흐리게 + 마지막 관측이 몇 초 전인지).
func TestBuildTopologyEdges(t *testing.T) {
	rows := topoRows()
	for _, sec := range []int{0, 5, 10} { // pay → cart: 3회 연속 응답 없는 연결 시도 뒤 보고 없음(오래됨)
		rows.Connections = append(rows.Connections, crow(sec, "pay-2", "pay", "10.96.0.10:7070", "shop/cart", 0, 1, 0, nil))
	}
	p := buildTopology(topoInputOf(topoState(), rows))
	byKey := map[string]TopoEdge{}
	for _, e := range p.Edges {
		byKey[e.From+" "+e.To] = e
	}
	tests := []struct {
		key, class, label string
		width             int
		stale             bool
	}{
		{"shop/front shop/cart", "ok", "5.0 ms", 1, false},
		{"shop/cart shop/redis", "slow", "150 ms", 3, false},
		{"shop/pay shop/cart", "fail", "마지막 50초 전", 1, true},
		{"shop/front ext:10.1.1.1:443", "ok", "40.0 ms", 1, false},
	}
	for _, tt := range tests {
		e, found := byKey[tt.key]
		if !found {
			t.Errorf("선 %s가 없다", tt.key)
			continue
		}
		if e.Class != tt.class || e.Label != tt.label || e.Width != tt.width || e.Stale != tt.stale {
			t.Errorf("%s 선 = %+v", tt.key, e)
		}
	}
	if l := edgeLabel(edge{Level: levelFail}, at(60)); l != "연결 실패" {
		t.Errorf("실패 선 라벨 = %q, 기대 연결 실패", l)
	}
	fail := byKey["shop/pay shop/cart"]
	for _, w := range []string{"pay → cart · 실패", "응답 없는 연결 시도 1", "마지막 관측 12:00:10 UTC (50초 전)", "shop/pay-2", "실패 · 실패 · 실패", "오래됨"} {
		if !strings.Contains(fail.Tip, w) {
			t.Errorf("실패 선 툴팁에 %q가 없다: %q", w, fail.Tip)
		}
	}
	// 상태별 선 수: 정상 3(front → cart, front → 외부, mon → front), 지연 1, 실패 1, 오래됨 1.
	want := []Count{{"정상", "ok", 3}, {"지연", "slow", 1}, {"실패", "fail", 1}, {"오래됨", "stale", 1}}
	for i, c := range want {
		if i >= len(p.EdgeSummary) || p.EdgeSummary[i] != c {
			t.Errorf("선 요약 = %v, 기대 %v", p.EdgeSummary, want)
			break
		}
	}
}
