package dashboard

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// rangeOption은 화면 위쪽의 표시 범위 버튼 하나다.
type rangeOption struct {
	Label string // 버튼 글자
	Value string // 주소의 range 값
	Dur   time.Duration
}

// ranges는 고를 수 있는 표시 범위다. 화면 구성에 묶인 값이라 상수로 둔다.
// 15분보다 긴 범위는 갱신할 때마다 읽는 양이 커서 두지 않는다.
var ranges = []rangeOption{
	{Label: "1분", Value: "1m", Dur: time.Minute},
	{Label: "5분", Value: "5m", Dur: 5 * time.Minute},
	{Label: "15분", Value: "15m", Dur: 15 * time.Minute},
}

// parseRange는 주소의 range 값으로 표시 범위를 고른다. 값이 없거나 목록에 없는 값이면 15분이다.
func parseRange(v string) rangeOption {
	for _, r := range ranges {
		if r.Value == v {
			return r
		}
	}
	return ranges[len(ranges)-1]
}

// stateCache는 마지막으로 받은 판정 결과다.
// Detection Engine 조회에 실패하면 이 결과를 흐리게 보여 준다(Detection Engine이 Collector 조회에 실패했을 때 마지막 상태를 유지하는 것과 같은 방식).
// HTTP 요청마다 고루틴이 따로 돌아 여러 요청이 함께 읽고 쓰므로 잠금으로 보호한다.
type stateCache struct {
	mu   sync.Mutex
	last *detpb.State
}

// keep은 이번 조회 결과를 반영해 화면에 쓸 판정 결과를 돌려준다.
// 조회에 성공하면 결과를 저장해 돌려주고, 실패하면 마지막으로 받은 결과(받은 적이 없으면 nil)를 돌려준다.
func (c *stateCache) keep(st *detpb.State, err error) *detpb.State {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.last = st
	}
	return c.last
}

// pageInput은 화면 값을 만드는 재료다.
type pageInput struct {
	Now        time.Time
	Range      rangeOption
	Refresh    bool          // 자동 갱신 여부 (refresh=off이면 false)
	RefreshSec int           // 자동 갱신 주기(초)
	StaleAfter time.Duration // 판정 시각이 이보다 오래되면 알린다

	State      *detpb.State // 화면에 쓸 판정 결과. 받은 적이 없으면 nil
	StateErr   error        // 이번 요청의 Detection Engine 조회 오류. State가 있으면 마지막으로 받은 결과다
	Metrics    *detpb.QueryResponse
	MetricsErr error
}

// Page는 템플릿에 넘기는 화면 값이다. 템플릿은 계산하지 않고 이 값을 그대로 적는다.
type Page struct {
	RefreshSec  int    // 0이면 자동 갱신 태그를 넣지 않는다
	Ranges      []Link // 표시 범위 버튼
	RefreshLink Link   // 자동 갱신 끄기·켜기 버튼
	Alerts      []string

	HasState     bool   // 판정 결과를 받은 적이 있음
	Dim          bool   // 이번 조회에 실패해 마지막 결과를 보여 줌(흐리게 표시)
	StateTime    string // 마지막 판정 시각과 지난 시간
	NodeCount    int
	ServiceCount int

	ServiceSummary []Count // 상태별 서비스 수
	NodeSummary    []Count // 상태별 노드 수
	Services       []ServiceCard
	Nodes          []NodeCard
	Open           []IncidentView // 열린 장애
	Closed         []IncidentView // 최근 닫힌 장애
}

// Link는 화면 위쪽 버튼 하나다. 버튼은 링크라서 JavaScript가 필요 없다.
type Link struct {
	Label  string
	URL    string
	Active bool // 지금 고른 값
}

// Count는 상태 하나의 개수다. Class는 상태 색을 정하는 CSS 클래스다.
type Count struct {
	Label string
	Class string
	N     uint32
}

// ServiceCard는 서비스 카드 하나다. 현재값은 그래프의 마지막 점이고, 없으면 "-"다.
type ServiceCard struct {
	Name, Status, Class, Reason string
	Healthy, Total              int            // 정상 인스턴스 수 / 전체 인스턴스 수
	Unhealthy                   []InstanceView // 정상이 아닌 인스턴스
	CPU, Latency, Memory        string
	CPUChart, LatencyChart      Chart
}

// InstanceView는 정상이 아닌 인스턴스 하나다.
type InstanceView struct {
	Pod, Node, State, Probe string
}

// NodeCard는 노드 카드 하나다.
type NodeCard struct {
	Name, Status, Class, Reason string
	CPU, Memory, Heartbeat      string
	CPUChart, MemoryChart       Chart
}

// IncidentView는 장애 한 건이다. 시각은 "15:04:05 UTC" 형식이고, 없으면 ""다.
type IncidentView struct {
	ID                           uint64
	Severity, Class, State       string
	Title, Target                string
	Affected                     []string
	Started, Detected, Recovered string
	Evidence                     EvidenceView
	Recovery                     *EvidenceView // 복구 근거. 열려 있으면 nil
	Changes                      []ChangeView
}

// EvidenceView는 판정 근거다. 기준값·연속 횟수가 없는 규칙은 ""다.
type EvidenceView struct {
	Note, Source, Metric string
	Threshold, Required  string
	Samples              []SampleView
}

// SampleView는 근거 샘플 하나다. 값이 없으면 "-"다.
type SampleView struct {
	At, Target, Value, Result string
}

// ChangeView는 심각도·원인 분류 변경 기록 하나다.
type ChangeView struct {
	At, Severity, Class, Note string
}

// buildPage는 판정 결과와 메트릭으로 화면 값을 만든다.
func buildPage(in pageInput) Page {
	p := Page{Alerts: alerts(in)}

	// 버튼: 한 버튼을 눌러도 다른 버튼의 값(범위, 자동 갱신)은 유지한다.
	off := ""
	if in.Refresh {
		p.RefreshSec = in.RefreshSec
		p.RefreshLink = Link{Label: "자동 갱신 끄기", URL: "/?range=" + in.Range.Value + "&refresh=off"}
	} else {
		off = "&refresh=off"
		p.RefreshLink = Link{Label: "자동 갱신 켜기", URL: "/?range=" + in.Range.Value}
	}
	for _, r := range ranges {
		p.Ranges = append(p.Ranges, Link{Label: r.Label, URL: "/?range=" + r.Value + off, Active: r.Value == in.Range.Value})
	}

	st := in.State
	if st == nil {
		return p // 판정 정보 없음: 메트릭을 붙일 서비스·노드 목록과 기준값도 없다
	}
	p.HasState = true
	p.Dim = in.StateErr != nil
	p.StateTime = "판정 전"
	if gen := st.GetGeneratedAt(); gen != nil {
		p.StateTime = clock(gen) + " (" + ago(in.Now, gen.AsTime()) + ")"
	}

	sum := st.GetSummary()
	p.NodeCount, p.ServiceCount = int(sum.GetNodes()), int(sum.GetServices())
	p.ServiceSummary = []Count{
		{"UP", "up", sum.GetUp()}, {"WARN", "warn", sum.GetWarn()}, {"DOWN", "down", sum.GetDown()},
		{"SUSPECTED", "suspected", sum.GetSuspected()}, {"UNKNOWN", "unknown", sum.GetUnknown()},
	}
	nodeCount := map[string]uint32{}
	for _, n := range st.GetNodes() {
		nodeCount[nodeStatus(n.GetStatus())]++
	}
	for _, name := range []string{"UP", "WARN", "UNREACHABLE", "SUSPECTED"} {
		p.NodeSummary = append(p.NodeSummary, Count{name, classOf(name), nodeCount[name]})
	}

	// 메트릭은 Detection Engine이 돌려준 서비스·노드에만 붙인다.
	var ids, names []string
	for _, s := range st.GetServices() {
		ids = append(ids, s.GetId())
	}
	for _, n := range st.GetNodes() {
		names = append(names, n.GetName())
	}
	resp := in.Metrics
	if in.MetricsErr != nil || resp == nil {
		resp = &detpb.QueryResponse{} // 메트릭 조회 실패: 현재값과 그래프를 비운다
	}
	m := buildMetrics(resp, in.Now, in.Range.Dur, ids, names)

	// 기준선은 Dashboard에 따로 설정하지 않고 Detection Engine이 준 기준값으로 그린다.
	th := st.GetThresholds()
	line := func(v float64) *float64 {
		if th == nil {
			return nil // 기준값을 주지 않는 Detection Engine이면 기준선을 그리지 않는다
		}
		return &v
	}

	for _, s := range st.GetServices() {
		sm := m.Services[s.GetId()]
		status := serviceStatus(s.GetStatus())
		card := ServiceCard{
			Name: s.GetName(), Status: status, Class: classOf(status), Reason: s.GetReason(),
			CPU: format("%.0f%%", sm.CPU.Last()), Latency: format("%.1fms", sm.Latency.Last()), Memory: format("%.0fMiB", sm.Memory.Last()),
			CPUChart:     newChart(sm.CPU, 100, line(th.GetPodCpuLimitPercent())),
			LatencyChart: newChart(sm.Latency, 0, line(th.GetProbeLatencyMs())),
		}
		for _, inst := range s.GetInstances() {
			card.Total++
			if inst.GetState() == detpb.InstanceState_INSTANCE_STATE_HEALTHY {
				card.Healthy++
				continue
			}
			card.Unhealthy = append(card.Unhealthy, InstanceView{
				Pod: inst.GetPod(), Node: inst.GetNode(),
				State: strings.ToLower(strings.TrimPrefix(inst.GetState().String(), "INSTANCE_STATE_")), Probe: inst.GetProbeResult(),
			})
		}
		p.Services = append(p.Services, card)
	}

	for _, n := range st.GetNodes() {
		nm := m.Nodes[n.GetName()]
		status := nodeStatus(n.GetStatus())
		card := NodeCard{
			Name: n.GetName(), Status: status, Class: classOf(status), Reason: n.GetReason(),
			CPU: format("%.0f%%", nm.CPU.Last()), Memory: format("%.0f%%", nm.Memory.Last()), Heartbeat: "-",
			CPUChart:    newChart(nm.CPU, 100, line(th.GetNodeCpuPercent())),
			MemoryChart: newChart(nm.Memory, 100, line(th.GetNodeMemoryPercent())),
		}
		if hb := n.GetLastHeartbeatAt(); hb != nil {
			card.Heartbeat = ago(in.Now, hb.AsTime())
		}
		p.Nodes = append(p.Nodes, card)
	}

	// 열린 장애를 먼저 보여 준다. 묶음 안에서는 받은 순서(최근 것부터)를 따른다.
	for _, inc := range st.GetIncidents() {
		if inc.GetState() == detpb.IncidentState_INCIDENT_STATE_FIRING {
			p.Open = append(p.Open, incidentView(inc))
		} else {
			p.Closed = append(p.Closed, incidentView(inc))
		}
	}
	return p
}

// alerts는 상단 아래 알림 줄에 띄울 말이다. 관측 실패를 대상 서비스의 장애와 구분해 알린다.
func alerts(in pageInput) []string {
	var out []string
	st := in.State
	if in.StateErr != nil {
		msg := fmt.Sprintf("판정 정보를 가져오지 못함: %v", in.StateErr)
		if st != nil {
			msg += ". 마지막으로 받은 판정 결과를 흐리게 표시합니다."
		}
		out = append(out, msg)
	}
	if st != nil {
		gen := st.GetGeneratedAt()
		obs := st.GetObservation()
		if gen == nil {
			// Detection Engine이 시작 직후라 아직 판정하지 않았다.
			out = append(out, "Detection Engine: "+obs.GetMessage())
		} else {
			if age := in.Now.Sub(gen.AsTime()); age > in.StaleAfter {
				out = append(out, fmt.Sprintf("판정이 %d초 동안 갱신되지 않음", int(age.Seconds())))
			}
			if !obs.GetOk() {
				last := "없음"
				if obs.GetLastSuccessAt() != nil {
					last = clock(obs.GetLastSuccessAt())
				}
				out = append(out, fmt.Sprintf("Detection Engine 관측 실패: %s (마지막 성공 %s)", obs.GetMessage(), last))
			}
		}
	}
	if in.MetricsErr != nil {
		out = append(out, fmt.Sprintf("메트릭을 가져오지 못함: %v", in.MetricsErr))
	}
	return out
}

func incidentView(inc *detpb.Incident) IncidentView {
	sev := strings.ToLower(strings.TrimPrefix(inc.GetSeverity().String(), "SEVERITY_"))
	v := IncidentView{
		ID: inc.GetId(), Severity: sev, Class: classOf(sev), State: "복구",
		Title: inc.GetTitle(), Target: inc.GetTarget(), Affected: inc.GetAffected(),
		Started: clock(inc.GetStartedAt()), Detected: clock(inc.GetDetectedAt()), Recovered: clock(inc.GetRecoveredAt()),
		Evidence: evidenceView(inc.GetEvidence()),
	}
	if inc.GetState() == detpb.IncidentState_INCIDENT_STATE_FIRING {
		v.State = "발생 중"
	}
	if inc.GetRecoveryEvidence() != nil {
		r := evidenceView(inc.GetRecoveryEvidence())
		v.Recovery = &r
	}
	for _, c := range inc.GetChanges() {
		s := strings.ToLower(strings.TrimPrefix(c.GetSeverity().String(), "SEVERITY_"))
		v.Changes = append(v.Changes, ChangeView{At: clock(c.GetAt()), Severity: s, Class: classOf(s), Note: c.GetNote()})
	}
	return v
}

// evidenceView는 판정 근거를 화면 값으로 바꾼다. 근거가 없으면 빈 값이다.
func evidenceView(e *detpb.Evidence) EvidenceView {
	if e == nil {
		return EvidenceView{}
	}
	v := EvidenceView{Note: e.GetNote(), Source: e.GetSource(), Metric: e.GetMetric()}
	if e.Threshold != nil {
		v.Threshold = fmt.Sprintf("%g", e.GetThreshold())
	}
	if e.Required != nil {
		v.Required = fmt.Sprintf("%d회 연속", e.GetRequired())
	}
	for _, s := range e.GetSamples() {
		v.Samples = append(v.Samples, SampleView{
			At: clock(s.GetObservedAt()), Target: s.GetTarget(), Value: format("%g", s.Value), Result: s.GetResult(),
		})
	}
	return v
}

// serviceStatus, nodeStatus는 enum을 화면에 적는 이름(UP, WARN 등)으로 바꾼다.
func serviceStatus(s detpb.ServiceStatus) string {
	return strings.TrimPrefix(s.String(), "SERVICE_STATUS_")
}

func nodeStatus(s detpb.NodeStatus) string {
	return strings.TrimPrefix(s.String(), "NODE_STATUS_")
}

// classOf는 상태·심각도 이름을 상태 색(CSS 클래스)으로 바꾼다. 카드, 요약, 장애 목록에서 같은 색을 쓴다.
func classOf(name string) string {
	switch strings.ToUpper(name) {
	case "UP":
		return "up"
	case "WARN", "WARNING":
		return "warn"
	case "DOWN", "UNREACHABLE", "CRITICAL":
		return "down"
	case "SUSPECTED":
		return "suspected"
	default:
		return "unknown"
	}
}

// format은 값을 글자로 바꾼다. 값이 없으면 0이 아니라 "-"다.
func format(layout string, v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf(layout, *v)
}

// clock은 시각을 UTC로 적는다. 다른 구성 요소의 로그와 같은 기준으로 비교하기 위해서다. 시각이 없으면 ""다.
func clock(t *timestamppb.Timestamp) string {
	if t == nil {
		return ""
	}
	return t.AsTime().UTC().Format("15:04:05") + " UTC"
}

// ago는 t부터 now까지 지난 시간이다.
func ago(now, t time.Time) string {
	sec := int(max(now.Sub(t), 0).Seconds())
	switch {
	case sec < 120:
		return fmt.Sprintf("%d초 전", sec)
	case sec < 2*3600:
		return fmt.Sprintf("%d분 전", sec/60)
	default:
		return fmt.Sprintf("%d시간 전", sec/3600)
	}
}
