package dashboard

import (
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// rangeOption은 화면 위쪽의 표시 범위 버튼 하나다.
type rangeOption struct {
	Label string // 버튼 글자
	Value string // 주소의 range 값
	Dur   time.Duration
	Tick  time.Duration // 그래프·타임라인의 시간 눈금 간격
}

// ranges는 고를 수 있는 표시 범위다. 화면 구성에 묶인 값이라 상수로 둔다.
// 15분보다 긴 범위는 갱신할 때마다 읽는 양이 커서 두지 않는다.
var ranges = []rangeOption{
	{Label: "1분", Value: "1m", Dur: time.Minute, Tick: 20 * time.Second},
	{Label: "5분", Value: "5m", Dur: 5 * time.Minute, Tick: time.Minute},
	{Label: "15분", Value: "15m", Dur: 15 * time.Minute, Tick: 5 * time.Minute},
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

// colorCount는 서비스 선 색의 개수다(CSS의 --k1 ~ --k12). 서비스가 더 많으면 처음 색부터 다시 쓴다.
const colorCount = 12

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
	Focus      string        // 범례에서 고정한 서비스 ID (주소의 focus 값)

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

	// 판정 줄
	Verdict      Verdict
	Pipeline     Pipeline
	Scope        string // 관측 대상 네임스페이스
	HasState     bool   // 판정 결과를 받은 적이 있음
	Dim          bool   // 이번 조회에 실패해 마지막 결과를 보여 줌(흐리게 표시)
	StateClock   string // 마지막 판정 시각 (UTC)
	StateAge     string // 마지막 판정부터 지난 시간
	NodeCount    int
	ServiceCount int

	ServiceSummary []Count // 상태별 서비스 수
	NodeSummary    []Count // 상태별 노드 수
	Nodes          []NodeTile
	Services       []ServiceTile

	// 추이 그래프
	Focus      string // 고정한 서비스 ID. 없으면 ""
	Legend     []LegendItem
	Charts     []TrendChart
	TimeTicks  []AxisTick // 그래프·타임라인 아래 시각
	ChartStart int64      // 첫 구간의 시작 시각(Unix 밀리초). 마우스 툴팁이 시각을 적을 때 쓴다
	BucketMs   int64      // 구간 길이(밀리초)

	// 장애
	Timeline Timeline
	Open     []IncidentView // 진행 중인 장애
	Closed   []IncidentView // 최근 복구한 장애
}

// Link는 화면 위쪽 버튼 하나다. 버튼은 링크라서 누르면 서버가 화면을 새로 만든다.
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

// Verdict는 판정 줄 맨 앞의 전체 판정이다. Icon은 상태 아이콘 모양(UP, WARN, DOWN, UNKNOWN 등)이다.
type Verdict struct {
	Label, Sub, Class, Icon string
}

// Pipeline은 수집 경로(Agent → Collector → Detection Engine → Dashboard) 상태 칩이다.
type Pipeline struct {
	Label, Class, Tip string
}

// LegendItem은 범례의 서비스 하나다. URL은 누르면 그 서비스만 남기는(이미 고정했으면 해제하는) 주소다.
type LegendItem struct {
	ID, Name string
	Color    int
	On       bool
	URL      string
}

// buildPage는 판정 결과와 메트릭으로 화면 값을 만든다.
func buildPage(in pageInput) Page {
	p := Page{Alerts: alerts(in), Verdict: verdictOf(in), Pipeline: pipelineOf(in)}
	st := in.State
	if st != nil {
		p.Focus = knownService(st, in.Focus) // 판정 결과에 없는 서비스는 고정하지 않는다
	}

	// 버튼: 한 버튼을 눌러도 다른 버튼의 값(범위, 자동 갱신, 고정한 서비스)은 유지한다.
	if in.Refresh {
		p.RefreshSec = in.RefreshSec
		p.RefreshLink = Link{Label: "자동 갱신 끄기", URL: pageURL(in.Range.Value, p.Focus, false)}
	} else {
		p.RefreshLink = Link{Label: "자동 갱신 켜기", URL: pageURL(in.Range.Value, p.Focus, true)}
	}
	for _, r := range ranges {
		p.Ranges = append(p.Ranges, Link{Label: r.Label, URL: pageURL(r.Value, p.Focus, in.Refresh), Active: r.Value == in.Range.Value})
	}

	if st == nil {
		return p // 판정 정보 없음: 메트릭을 붙일 서비스·노드 목록과 기준값도 없다
	}
	p.HasState = true
	p.Dim = in.StateErr != nil
	p.Scope = scopeOf(st)
	p.StateClock = "판정 전"
	if gen := st.GetGeneratedAt(); gen != nil {
		p.StateClock, p.StateAge = clock(gen), ago(in.Now, gen.AsTime())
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
		resp = &detpb.QueryResponse{} // 메트릭 조회 실패: 값과 그래프를 비운다
	}
	m := buildMetrics(resp, in.Now, in.Range.Dur, ids, names)
	th := st.GetThresholds() // 기준값은 Dashboard에 따로 설정하지 않고 Detection Engine 값을 쓴다

	for _, n := range st.GetNodes() {
		p.Nodes = append(p.Nodes, nodeTile(n, st.GetServices(), m.Nodes[n.GetName()], th, in.Now))
	}
	for i, s := range st.GetServices() {
		status := serviceStatus(s.GetStatus())
		sm := m.Services[s.GetId()]
		p.Services = append(p.Services, ServiceTile{
			ID: s.GetId(), Name: s.GetName(), Status: status, Class: classOf(status), Problem: status != "UP",
			Target: "service:" + s.GetId(), Values: serviceValues(s.GetInstances(), sm, th), Tip: serviceTip(s, status, sm),
		})
		on := s.GetId() == p.Focus
		next := s.GetId() // 범례를 누르면 그 서비스를 고정하고, 이미 고정한 서비스면 해제한다
		if on {
			next = ""
		}
		p.Legend = append(p.Legend, LegendItem{
			ID: s.GetId(), Name: s.GetName(), Color: i%colorCount + 1, On: on, URL: pageURL(in.Range.Value, next, in.Refresh),
		})
	}

	p.Charts = buildCharts(st, m, in)
	p.TimeTicks = timeTicks(in.Now, in.Range)
	p.ChartStart, p.BucketMs = in.Now.Add(-in.Range.Dur).UnixMilli(), bucketSize.Milliseconds()

	// 열린 장애를 먼저 보여 준다. 묶음 안에서는 받은 순서(최근 것부터)를 따른다.
	p.Timeline = buildTimeline(st.GetIncidents(), in.Now, in.Range.Dur)
	for _, inc := range st.GetIncidents() {
		if inc.GetState() == detpb.IncidentState_INCIDENT_STATE_FIRING {
			p.Open = append(p.Open, incidentView(inc, in.Now))
		} else {
			p.Closed = append(p.Closed, incidentView(inc, in.Now))
		}
	}
	return p
}

// pageURL은 화면 주소를 만든다. 값은 url.Values로 인코딩한다(서비스 ID의 /는 %2F가 된다).
func pageURL(rng, focus string, refresh bool) string {
	q := url.Values{}
	q.Set("range", rng)
	if focus != "" {
		q.Set("focus", focus)
	}
	if !refresh {
		q.Set("refresh", "off")
	}
	return "/?" + q.Encode()
}

// knownService는 id가 판정 결과의 서비스이면 그대로, 아니면 ""를 돌려준다.
func knownService(st *detpb.State, id string) string {
	for _, s := range st.GetServices() {
		if s.GetId() == id {
			return id
		}
	}
	return ""
}

// scopeOf는 서비스 ID(ns/name)에서 관측 대상 네임스페이스를 모은다.
func scopeOf(st *detpb.State) string {
	seen := map[string]bool{}
	var out []string
	for _, s := range st.GetServices() {
		ns, _, found := strings.Cut(s.GetId(), "/")
		if found && !seen[ns] {
			seen[ns] = true
			out = append(out, ns)
		}
	}
	return strings.Join(out, ", ")
}

// verdictOf는 전체 판정을 정한다. 순서: 판정 정보 없음 → 판정 전 → 관측 실패 → 장애 → 주의 → 정상.
// 관측 실패는 대상 서비스의 장애와 구분하려고 따로 둔다(그동안 새 장애를 판정하지 못한다).
func verdictOf(in pageInput) Verdict {
	st := in.State
	if st == nil {
		return Verdict{Label: "판정 정보 없음", Sub: "Detection Engine 응답 없음", Class: "unknown", Icon: "UNKNOWN"}
	}
	obs := st.GetObservation()
	if st.GetGeneratedAt() == nil {
		return Verdict{Label: "판정 전", Sub: obs.GetMessage(), Class: "unknown", Icon: "UNKNOWN"}
	}
	if !obs.GetOk() {
		sub := "마지막 성공 없음"
		if t := obs.GetLastSuccessAt(); t != nil {
			sub = hms(t) + " 판정 기준"
		}
		return Verdict{Label: "관측 실패", Sub: sub, Class: "obs", Icon: "UNKNOWN"}
	}

	var crit, warn int
	for _, inc := range st.GetIncidents() {
		if inc.GetState() != detpb.IncidentState_INCIDENT_STATE_FIRING {
			continue
		}
		if inc.GetSeverity() == detpb.Severity_SEVERITY_CRITICAL {
			crit++
		} else {
			warn++
		}
	}
	switch {
	case crit > 0:
		sub := fmt.Sprintf("critical %d", crit)
		if warn > 0 {
			sub += fmt.Sprintf(" · warning %d", warn)
		}
		return Verdict{Label: "장애", Sub: sub + " 진행 중", Class: "down", Icon: "DOWN"}
	case warn > 0:
		return Verdict{Label: "주의", Sub: fmt.Sprintf("warning %d 진행 중", warn), Class: "warn", Icon: "WARN"}
	case !allUp(st):
		return Verdict{Label: "주의", Sub: "정상이 아닌 서비스·노드 있음", Class: "warn", Icon: "WARN"}
	}
	return Verdict{Label: "정상", Sub: "진행 중 장애 없음", Class: "up", Icon: "UP"}
}

// allUp은 모든 서비스·노드가 UP인지 본다.
func allUp(st *detpb.State) bool {
	for _, s := range st.GetServices() {
		if s.GetStatus() != detpb.ServiceStatus_SERVICE_STATUS_UP {
			return false
		}
	}
	for _, n := range st.GetNodes() {
		if n.GetStatus() != detpb.NodeStatus_NODE_STATUS_UP {
			return false
		}
	}
	return true
}

// pipelineOf는 수집 경로 칩을 정한다. 순서: 판정 조회 실패 → 판정 전 → 수집(관측) 실패 → 메트릭 조회 실패 → 정상.
// 툴팁에는 단계마다 결과를 적는다.
func pipelineOf(in pageInput) Pipeline {
	st, obs := in.State, in.State.GetObservation()
	lines := []string{"수집 경로", "Agent → Collector → Detection Engine → Dashboard"}
	switch {
	case in.StateErr != nil:
		lines = append(lines, "판정 조회: 실패 ("+in.StateErr.Error()+")")
	default:
		lines = append(lines, "판정 조회: 정상")
	}
	switch {
	case st == nil:
		lines = append(lines, "Detection Engine 관측: 알 수 없음")
	case st.GetGeneratedAt() == nil:
		lines = append(lines, "Detection Engine 관측: 판정 전")
	case !obs.GetOk():
		lines = append(lines, "Detection Engine 관측: 실패 ("+obs.GetMessage()+")")
	default:
		lines = append(lines, "Detection Engine 관측: 정상 (마지막 성공 "+clock(obs.GetLastSuccessAt())+")")
	}
	switch {
	case in.MetricsErr != nil:
		lines = append(lines, "메트릭 조회: 실패 ("+in.MetricsErr.Error()+")")
	case st == nil:
		lines = append(lines, "메트릭 조회: 하지 않음")
	default:
		lines = append(lines, "메트릭 조회: 정상")
	}

	p := Pipeline{Tip: strings.Join(lines, "\n")}
	switch {
	case in.StateErr != nil || st == nil:
		p.Label, p.Class = "판정 조회 실패", "down"
	case st.GetGeneratedAt() == nil:
		p.Label, p.Class = "판정 전", "unknown"
	case !obs.GetOk():
		p.Label, p.Class = "수집 실패", "down"
	case in.MetricsErr != nil:
		p.Label, p.Class = "메트릭 조회 실패", "warn"
	default:
		p.Label, p.Class = "수집 정상", "up"
	}
	return p
}

// alerts는 판정 줄 아래 알림 줄에 띄울 말이다. 관측 실패를 대상 서비스의 장애와 구분해 알린다.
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
				out = append(out, fmt.Sprintf("Detection Engine 관측 실패: %s (마지막 성공 %s). 대상 서비스의 장애가 아니라 수집 경로의 문제입니다.", obs.GetMessage(), last))
			}
		}
	}
	if in.MetricsErr != nil {
		out = append(out, fmt.Sprintf("메트릭을 가져오지 못함: %v", in.MetricsErr))
	}
	return out
}

// --- 추이 그래프 ---

// buildCharts는 응답 지연·CPU·메모리 그래프를 만든다. 그래프마다 서비스 전체를 같은 색 번호로 그린다.
func buildCharts(st *detpb.State, m Metrics, in pageInput) []TrendChart {
	th := st.GetThresholds()
	line := func(v float64) *float64 {
		if th == nil {
			return nil // 기준값을 주지 않는 Detection Engine이면 기준선을 그리지 않는다
		}
		return &v
	}
	var lat, cpu, mem []lineInput
	for i, s := range st.GetServices() {
		sm := m.Services[s.GetId()]
		base := lineInput{ID: s.GetId(), Name: s.GetName(), Color: i%colorCount + 1}
		l, c, mm := base, base, base
		l.Values, l.Fails = sm.Latency, sm.Fail // 헬스체크 실패는 응답 지연 그래프 위쪽에 표시한다
		c.Values, mm.Values = sm.CPU, sm.Memory
		lat, cpu, mem = append(lat, l), append(cpu, c), append(mem, mm)
	}

	latC := newTrend(lat, 0, 10, line(th.GetProbeLatencyMs()))
	latC.Kind, latC.Title, latC.Note = "lat", "응답 지연", "ms"
	latC.Shades = shades(st.GetIncidents(), in, detpb.Rule_RULE_SERVICE_UNAVAILABLE, detpb.Rule_RULE_LATENCY_HIGH)

	cpuC := newTrend(cpu, 100, 0, line(th.GetPodCpuLimitPercent()))
	cpuC.Kind, cpuC.Title, cpuC.Note = "cpu", "CPU", "limit 대비 %"
	cpuC.Shades = shades(st.GetIncidents(), in, detpb.Rule_RULE_CPU_HIGH)

	memC := newTrend(mem, 0, 50, nil)
	memC.Kind, memC.Title, memC.Note = "mem", "메모리", "MiB · 인스턴스 합"

	if th != nil {
		latC.Note += fmt.Sprintf(" · 기준 %g", th.GetProbeLatencyMs())
		cpuC.Note += fmt.Sprintf(" · 기준 %g", th.GetPodCpuLimitPercent())
	}
	return []TrendChart{latC, cpuC, memC}
}

// shades는 그래프에 칠할 장애 구간(발생 ~ 복구, 진행 중이면 지금까지)이다. 서비스 대상 장애만 칠한다.
func shades(incs []*detpb.Incident, in pageInput, rules ...detpb.Rule) []Span {
	start := in.Now.Add(-in.Range.Dur)
	var out []Span
	for _, inc := range incs {
		if !strings.HasPrefix(inc.GetTarget(), "service:") || !hasRule(rules, inc.GetRule()) || inc.GetStartedAt() == nil {
			continue
		}
		end := in.Now
		if r := inc.GetRecoveredAt(); r != nil {
			end = r.AsTime()
		}
		x0, x1 := spanX(inc.GetStartedAt().AsTime(), start, in.Range.Dur), spanX(end, start, in.Range.Dur)
		if x1 > x0 {
			out = append(out, Span{X: x0, W: x1 - x0, Class: severityName(inc.GetSeverity())})
		}
	}
	return out
}

func hasRule(rules []detpb.Rule, r detpb.Rule) bool {
	for _, x := range rules {
		if x == r {
			return true
		}
	}
	return false
}

// timeTicks는 그래프 아래 시각 눈금이다. 시계의 눈금 간격 경계에 맞추고,
// 양 끝 가까이(4% 안, 92% 밖)는 글자가 잘리거나 타임라인의 "지금"과 겹치므로 뺀다.
func timeTicks(now time.Time, r rangeOption) []AxisTick {
	start := now.Add(-r.Dur)
	layout := "15:04"
	if r.Tick < time.Minute {
		layout = "15:04:05"
	}
	var out []AxisTick
	for t := start.Truncate(r.Tick); t.Before(now); t = t.Add(r.Tick) {
		if pos := float64(t.Sub(start)) / float64(r.Dur) * 100; pos >= 4 && pos <= 92 {
			out = append(out, AxisTick{Pos: pos, Label: t.UTC().Format(layout)})
		}
	}
	return out
}
