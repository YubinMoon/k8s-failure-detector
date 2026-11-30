package dashboard

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// 서비스 토폴로지 화면 값: 관측 상태(수집 실패·연결 없음), 서비스 칸, 선, namespace 필터, 버튼 주소.
// 선은 Pod가 실제로 맺은 연결(소켓) 관측에서, 칸은 Detection Engine의 Pod 목록과 연결의 양 끝에서 나온다.

// defaultTopoRange는 서비스 토폴로지의 기본 표시 범위다. 기존 화면의 기본값(15분)과 다르다.
const defaultTopoRange = "5m"

// topoInput은 서비스 토폴로지 화면을 만드는 재료다.
type topoInput struct {
	Now        time.Time
	Range      rangeOption
	Namespace  string // 보여 줄 namespace. ""이면 전체
	Refresh    bool   // 자동 갱신 여부 (refresh=off이면 false)
	RefreshSec int    // 자동 갱신 주기(초)
	Rule       edgeRule

	State    *detpb.State // 화면에 쓸 판정 결과. 받은 적이 없으면 nil
	StateErr error        // 이번 요청의 Detection Engine 조회 오류. State가 있으면 마지막으로 받은 결과다
	Conns    *detpb.QueryConnectionsResponse
	ConnsErr error
}

// TopoPage는 서비스 토폴로지 템플릿에 넘기는 화면 값이다. 템플릿은 계산하지 않고 이 값을 그대로 적는다.
type TopoPage struct {
	RefreshSec  int    // 0이면 자동 갱신 태그를 넣지 않는다
	Ranges      []Link // 표시 범위 버튼
	RefreshLink Link
	Namespaces  []Link // namespace 칩: 전체 + 관측된 namespace
	Alerts      []string
	Clock       string  // 기준 시각(요청 시각, UTC)
	EdgeSummary []Count // 상태별 선 수: 정상, 지연, 실패, 오래됨
	Counts      string  // 칸 수: 서비스와 외부 주소 (예: 서비스 14 · 외부 주소 1)

	// 범례에 적는 판정 기준
	RuleRTT   string // 지연 기준 RTT (예: 100 ms)
	RuleCount int    // 연속 횟수
	RuleStale string // 오래됨 기준 (예: 20초)

	Width, Height int // 지도 SVG 크기(px). 칸이 없으면 0
	BoxW, BoxH    int // 서비스 칸 크기(px)
	Boxes         []TopoBox
	Edges         []TopoEdge
}

// TopoBox는 지도의 칸(서비스나 외부 주소) 하나다.
type TopoBox struct {
	ID, Name string
	NameLen  int    // 이름이 칸보다 넓을 때 글자 폭을 좁힐 길이(SVG textLength, px). 좁히지 않으면 0
	Class    string // 상태 색: up, warn, down, suspected, unknown(판정 결과), none(감시 대상 아님·판정 정보 없음), ext(외부 주소)
	Icon     string // 상태 아이콘 모양(UP 등). 판정 결과가 없는 칸은 ""
	Status   string // 둘째 줄: 상태 글자
	Obs      string // 셋째 줄: 연결 관측 상태
	Dashed   bool   // 점선 테두리: 연결 없음(Pod는 있지만 범위 안에 연결이 없음)
	Hatch    bool   // 빗금: 수집 실패(연결을 읽지 못해 연결이 있는지 모름)
	X, Y     int    // 왼쪽 위 좌표(px)
	Tip      string
}

// TopoEdge는 지도의 선 하나다.
type TopoEdge struct {
	From, To string // 양 끝 칸 ID. 마우스를 올린 칸의 선을 찾을 때 쓴다
	Class    string // ok(정상, 회색), slow(지연, 주황), fail(실패, 빨강 점선)
	Width    int    // 굵기 단계 1~3 (연결 1개, 2~3개, 4개 이상)
	Stale    bool   // 오래됨(최근 관측 없음): 흐리게 그린다
	Path     string // SVG path의 d 값
	LX, LY   int    // 라벨 가운데 위치
	Label    string // 최근 RTT 또는 "연결 실패". 오래된 선이면 마지막 관측이 몇 초 전인지 적는다
	Tip      string
}

// boxInfo는 배치하기 전의 칸 하나다.
type boxInfo struct {
	ID, Name string
	Service  *detpb.Service // 판정 결과의 서비스. 감시 대상 밖이거나 외부 주소 칸이면 nil
	Remote   string         // 외부 주소 칸의 주소. 서비스 칸이면 ""
	Out, In  int            // 범위 안에 관측된 나가는·들어오는 선 수(namespace 필터와 관계없이 센다)
}

// parseTopoRange는 서비스 토폴로지의 표시 범위를 고른다. 목록은 기존 화면과 같고, 값이 없거나 목록에 없으면 5분이다.
func parseTopoRange(v string) rangeOption {
	for _, r := range ranges {
		if r.Value == v {
			return r
		}
	}
	return parseRange(defaultTopoRange)
}

// topoURL은 서비스 토폴로지 주소를 만든다. ns는 빈 값이어도 적는다:
// "전체"를 고른 주소(ns=)와 기본 namespace(TOPOLOGY_NAMESPACE)를 쓰는 주소(ns 없음)를 구분하기 위해서다.
func topoURL(rng, ns string, refresh bool) string {
	q := url.Values{}
	q.Set("range", rng)
	q.Set("ns", ns)
	if !refresh {
		q.Set("refresh", "off")
	}
	return "/topology?" + q.Encode()
}

// buildTopology는 판정 결과와 연결 조회 결과로 서비스 토폴로지 화면 값을 만든다.
func buildTopology(in topoInput) TopoPage {
	p := TopoPage{
		Alerts: topoAlerts(in), Clock: in.Now.UTC().Format("15:04:05") + " UTC",
		RuleRTT: fmt.Sprintf("%g ms", in.Rule.RTTMs), RuleCount: in.Rule.Consecutive, RuleStale: dur(in.Rule.StaleAfter),
		BoxW: boxW, BoxH: boxH,
	}
	// 버튼: 한 버튼을 눌러도 다른 버튼의 값(범위, namespace, 자동 갱신)은 유지한다.
	if in.Refresh {
		p.RefreshSec = in.RefreshSec
		p.RefreshLink = Link{Label: "자동 갱신 끄기", URL: topoURL(in.Range.Value, in.Namespace, false)}
	} else {
		p.RefreshLink = Link{Label: "자동 갱신 켜기", URL: topoURL(in.Range.Value, in.Namespace, true)}
	}
	for _, r := range ranges {
		p.Ranges = append(p.Ranges, Link{Label: r.Label, URL: topoURL(r.Value, in.Namespace, in.Refresh), Active: r.Value == in.Range.Value})
	}

	// 1) 선. Collector 조회에 실패하면 그리지 않는다.
	var all []edge
	if in.ConnsErr == nil {
		all = judgeEdges(in.Conns.GetConnections(), in.Rule, in.Now)
	}
	var drawn []edge // namespace 필터: 고른 namespace에서 나가는 선만 그린다
	for _, e := range all {
		if in.Namespace == "" || e.FromNS == in.Namespace {
			drawn = append(drawn, e)
		}
	}
	p.Namespaces = namespaceChips(in, all)

	// 2) 칸: 고른 namespace의 감시 대상 서비스(점선 칸이 될 수 있다) + 그린 선의 양 끝
	services := map[string]*detpb.Service{}
	for _, s := range in.State.GetServices() {
		services[s.GetId()] = s
	}
	boxes := map[string]*boxInfo{}
	add := func(id string) *boxInfo {
		if b := boxes[id]; b != nil {
			return b
		}
		b := &boxInfo{ID: id, Service: services[id]}
		_, b.Name, _ = strings.Cut(id, "/")
		if b.Service != nil {
			b.Name = b.Service.GetName()
		}
		boxes[id] = b
		return b
	}
	for _, s := range in.State.GetServices() {
		if ns, _, _ := strings.Cut(s.GetId(), "/"); in.Namespace == "" || ns == in.Namespace {
			add(s.GetId())
		}
	}
	for _, e := range drawn {
		add(e.From)
		if to := add(e.To); e.Remote != "" {
			to.Remote, to.Name = e.Remote, "외부 주소"
		}
	}
	for _, e := range all { // 칸의 테두리(연결 관측 여부)는 필터와 관계없이 실제 관측으로 정한다
		if b := boxes[e.From]; b != nil {
			b.Out++
		}
		if b := boxes[e.To]; b != nil {
			b.In++
		}
	}
	if len(boxes) == 0 {
		return p
	}

	// 3) 배치: 이름순으로 열을 정하고, 열마다 이름순으로 위에서 아래로 놓는다.
	list := make([]*boxInfo, 0, len(boxes))
	for _, b := range boxes {
		list = append(list, b)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Name != list[j].Name {
			return list[i].Name < list[j].Name
		}
		return list[i].ID < list[j].ID
	})
	ids := make([]string, len(list))
	for i, b := range list {
		ids[i] = b.ID
	}
	keys := make([]edgeKey, len(drawn))
	for i, e := range drawn {
		keys[i] = edgeKey{e.From, e.To}
	}
	cols := layoutColumns(ids, keys)
	nCols := 0
	for _, c := range cols {
		nCols = max(nCols, c+1)
	}
	byCol := make([][]*boxInfo, nCols)
	for _, b := range list {
		byCol[cols[b.ID]] = append(byCol[cols[b.ID]], b)
	}
	maxRows := 0
	for _, c := range byCol {
		maxRows = max(maxRows, len(c))
	}
	p.Width = 2*mapPad + nCols*boxW + (nCols-1)*colGap
	p.Height = 2*mapPad + maxRows*boxH + (maxRows-1)*rowGap

	unseen := map[string]string{}
	if in.ConnsErr == nil {
		unseen = unseenPods(in.State, in.Conns, in.Now, in.Rule.StaleAfter)
	}
	pos := map[string]TopoBox{}
	for c, colBoxes := range byCol {
		top := mapPad + (maxRows-len(colBoxes))*(boxH+rowGap)/2 // 칸이 적은 열은 세로 가운데에 둔다
		for r, b := range colBoxes {
			v := boxView(b, in, unseen)
			v.X, v.Y = mapPad+c*(boxW+colGap), top+r*(boxH+rowGap)
			p.Boxes = append(p.Boxes, v)
			pos[b.ID] = v
		}
	}

	// 4) 선 그리기와 상태별 개수
	names := map[string]string{}
	ext := 0
	for _, b := range list {
		names[b.ID] = b.Name
		if b.Remote != "" {
			names[b.ID] = "외부 주소 " + b.Remote
			ext++
		}
	}
	p.Counts = fmt.Sprintf("서비스 %d", len(list)-ext)
	if ext > 0 {
		p.Counts += fmt.Sprintf(" · 외부 주소 %d", ext)
	}
	var count [3]uint32
	var stale uint32
	for _, e := range drawn {
		c, label := edgeCurve(pos[e.From], pos[e.To], cols[e.From], cols[e.To])
		p.Edges = append(p.Edges, TopoEdge{
			From: e.From, To: e.To, Class: levelClass(e.Level), Width: edgeWidth(e), Stale: e.Stale,
			Path: c.path(), LX: label.X, LY: label.Y, Label: edgeLabel(e, in.Now), Tip: edgeTip(e, names, in),
		})
		count[e.Level]++
		if e.Stale {
			stale++
		}
	}
	spreadLabels(p.Edges)
	p.EdgeSummary = []Count{{"정상", "ok", count[levelOK]}, {"지연", "slow", count[levelSlow]}, {"실패", "fail", count[levelFail]}, {"오래됨", "stale", stale}}
	return p
}

// namespaceChips는 namespace 칩이다: 전체 + 관측된 namespace(감시 대상 서비스와 연결을 연 Pod의 namespace) 이름순.
func namespaceChips(in topoInput, all []edge) []Link {
	seen := map[string]bool{}
	for _, s := range in.State.GetServices() {
		if ns, _, found := strings.Cut(s.GetId(), "/"); found {
			seen[ns] = true
		}
	}
	for _, e := range all {
		seen[e.FromNS] = true
	}
	if in.Namespace != "" {
		seen[in.Namespace] = true // 관측되지 않은 namespace를 골랐어도 지금 고른 값을 보여 준다
	}
	var names []string
	for ns := range seen {
		names = append(names, ns)
	}
	sort.Strings(names)
	out := []Link{{Label: "전체", URL: topoURL(in.Range.Value, "", in.Refresh), Active: in.Namespace == ""}}
	for _, ns := range names {
		out = append(out, Link{Label: ns, URL: topoURL(in.Range.Value, ns, in.Refresh), Active: ns == in.Namespace})
	}
	return out
}

// unseenPods는 연결을 수집하지 못한 Pod와 그 이유다. 키는 Pod ID(<namespace>/<pod>)다.
// Pod 목록은 Detection Engine의 서비스별 인스턴스(Pod와 노드)를 쓴다.
// Pod가 있는 노드의 마지막 연결 보고가 staleAfter보다 오래됐거나, 그 보고에 그 Pod나 노드 전체의 missing이 있으면 수집 실패 Pod다.
func unseenPods(st *detpb.State, resp *detpb.QueryConnectionsResponse, now time.Time, staleAfter time.Duration) map[string]string {
	last := map[string]time.Time{} // 노드 → 마지막 연결 보고 시각
	for _, r := range resp.GetReports() {
		if t := r.GetObservedAt().AsTime(); t.After(last[r.GetNode()]) {
			last[r.GetNode()] = t
		}
	}
	out := map[string]string{}
	for _, s := range st.GetServices() {
		for _, inst := range s.GetInstances() {
			if why := podUnseen(inst, last, resp.GetMissing(), now, staleAfter); why != "" {
				out[inst.GetPod()] = why
			}
		}
	}
	return out
}

// podUnseen은 Pod 하나의 연결을 수집하지 못한 이유다. 수집했으면 ""다.
func podUnseen(inst *detpb.Instance, last map[string]time.Time, missing []*detpb.MissingRow, now time.Time, staleAfter time.Duration) string {
	node := inst.GetNode()
	t, found := last[node]
	switch {
	case node == "":
		return "노드 정보 없음"
	case !found:
		return node + "의 연결 보고 없음"
	case now.Sub(t) > staleAfter:
		return node + "의 마지막 연결 보고 " + ago(now, t)
	}
	// 마지막 보고의 missing만 본다. 그 전 보고에서 읽지 못했어도 지금은 읽었기 때문이다.
	for _, m := range missing {
		if m.GetNode() != node || !m.GetObservedAt().AsTime().Equal(t) {
			continue
		}
		switch m.GetTarget() {
		case inst.GetPod():
			return "연결을 읽지 못함 (" + missingCause(m) + ")"
		case node: // Kubernetes 목록 조회에 실패해 그 노드의 연결 행을 하나도 보내지 않았다
			return node + " 전체 연결을 읽지 못함 (" + missingCause(m) + ")"
		}
	}
	return ""
}

// missingCause는 missing의 출처와 사유를 소문자 이름으로 적는다(예: pod_netns · read_error).
func missingCause(m *detpb.MissingRow) string {
	src := strings.TrimPrefix(m.GetSource().String(), "MISSING_SOURCE_")
	reason := strings.TrimPrefix(m.GetReason().String(), "MISSING_REASON_")
	return strings.ToLower(src + " · " + reason)
}

// boxView는 칸의 글자와 툴팁을 정한다(위치는 배치에서 정한다).
func boxView(b *boxInfo, in topoInput, unseen map[string]string) TopoBox {
	v := TopoBox{ID: b.ID}
	v.Name, v.NameLen = fitName(b.Name, b.Service != nil) // 판정 결과가 있는 서비스 칸에만 상태 아이콘이 있다
	var lines []string
	switch {
	case b.Remote != "":
		v.Class, v.Status = "ext", b.Remote
		lines = append(lines, "외부 주소 · "+b.Remote, "클러스터의 Service·Pod 목록에 없는 상대 주소")
	case b.Service != nil:
		status := serviceStatus(b.Service.GetStatus())
		v.Class, v.Icon, v.Status = classOf(status), status, status
		lines = append(lines, b.Name+" · "+status, b.ID)
		if r := b.Service.GetReason(); r != "" {
			lines = append(lines, r)
		}
		lines = append(lines, "상태: Detection Engine 판정 (Active Probe 헬스체크·리소스)")
	case in.State == nil:
		v.Class, v.Status = "none", "판정 정보 없음"
		lines = append(lines, b.Name+" · 판정 정보 없음", b.ID, "Detection Engine에서 판정 결과를 받지 못해 상태 색을 칠하지 않습니다")
	default:
		v.Class, v.Status = "none", "감시 대상 아님"
		lines = append(lines, b.Name+" · 감시 대상 아님", b.ID, "Detection Engine이 감시하는 namespace 밖의 서비스라 상태 색이 없습니다")
	}

	// 관측 상태: 연결을 수집하지 못한 Pod를 먼저 가린 뒤, 연결이 있는지 본다.
	pods := b.Service.GetInstances()
	var miss []string
	for _, inst := range pods {
		if why, found := unseen[inst.GetPod()]; found {
			miss = append(miss, inst.GetPod()+" · "+inst.GetNode()+" · "+why)
		}
	}
	switch {
	case in.ConnsErr != nil:
		v.Obs, v.Hatch = "수집 실패", true
		lines = append(lines, "연결 정보를 가져오지 못함")
	case b.Out+b.In > 0:
		v.Obs = edgeCounts(b)
		if len(miss) > 0 {
			v.Obs = fmt.Sprintf("수집 실패 Pod %d개", len(miss))
		}
		lines = append(lines, fmt.Sprintf("이 시간 범위의 연결: 나가는 연결 %d · 들어오는 연결 %d", b.Out, b.In))
	case len(pods) > 0 && len(miss) == len(pods):
		v.Obs, v.Hatch = "수집 실패", true
		lines = append(lines, "모든 Pod의 연결을 수집하지 못함 (연결이 있는지 모름. 연결 없음과 다름)")
	default:
		v.Obs, v.Dashed = "연결 없음", true
		if len(miss) > 0 {
			v.Obs += fmt.Sprintf(" · 수집 실패 Pod %d개", len(miss))
		}
		lines = append(lines, "이 시간 범위에 연결 없음")
	}
	if b.Service != nil {
		if len(pods) == 0 {
			lines = append(lines, "인스턴스 없음")
		} else {
			lines = append(lines, fmt.Sprintf("Pod %d개 · 수집 실패 %d개", len(pods), len(miss)))
			lines = append(lines, miss...)
		}
	}
	v.Tip = strings.Join(lines, "\n")
	return v
}

// edgeCounts는 칸 셋째 줄의 선 수다(예: 나감 2 · 들어옴 1). 0인 쪽은 적지 않는다.
func edgeCounts(b *boxInfo) string {
	var parts []string
	if b.Out > 0 {
		parts = append(parts, fmt.Sprintf("나감 %d", b.Out))
	}
	if b.In > 0 {
		parts = append(parts, fmt.Sprintf("들어옴 %d", b.In))
	}
	return strings.Join(parts, " · ")
}

// levelClass, levelName은 선 상태의 CSS 클래스와 화면 이름이다.
func levelClass(l edgeLevel) string {
	return [...]string{"ok", "slow", "fail"}[l]
}

func levelName(l edgeLevel) string {
	return [...]string{"정상", "지연", "실패"}[l]
}

// edgeLabel은 선 라벨이다. 실패면 "연결 실패", 아니면 최근 RTT다.
// 오래된 선(최근 관측 없음)은 라벨이 열 사이에 들어가게 마지막 관측이 몇 초 전인지만 적는다. 상태와 값은 선 색과 툴팁에 있다.
func edgeLabel(e edge, now time.Time) string {
	switch {
	case e.Stale:
		return "마지막 " + ago(now, e.Last)
	case e.Level == levelFail:
		return "연결 실패"
	case e.RTT != nil:
		return ms(*e.RTT)
	}
	return ""
}

// edgeTip은 선 툴팁이다: 연결 수, RTT, 응답 없는 연결 시도·재전송 수, 마지막 관측 시각, 상태가 정해진 근거.
func edgeTip(e edge, names map[string]string, in topoInput) string {
	rtt := "RTT 없음"
	if e.RTT != nil {
		rtt = "RTT " + ms(*e.RTT) + " (최근 가장 큰 값)"
	}
	lines := []string{
		names[e.From] + " → " + names[e.To] + " · " + levelName(e.Level),
		fmt.Sprintf("열린 연결 %d · 응답 없는 연결 시도 %d · 재전송 중 %d", e.Established, e.Connecting, e.Retransmitting),
		rtt,
		"마지막 관측 " + e.Last.UTC().Format("15:04:05") + " UTC (" + ago(in.Now, e.Last) + ")",
	}
	if e.Stale {
		lines = append(lines, fmt.Sprintf("오래됨: %s 넘게 새로 관측되지 않아 마지막 상태를 유지합니다", dur(in.Rule.StaleAfter)))
	}
	d := e.Decider
	basis := fmt.Sprintf("근거: %s · 실패·지연이 %d회 연속된 적 없음", d.Pod, in.Rule.Consecutive)
	if !d.Since.IsZero() {
		basis = fmt.Sprintf("근거: %s · %s UTC부터 %s", d.Pod, d.Since.UTC().Format("15:04:05"), levelName(d.Level))
	}
	recent := make([]string, len(d.Recent))
	for i, l := range d.Recent {
		recent[i] = levelName(l)
	}
	lines = append(lines, basis, fmt.Sprintf("최근 %d회: %s", len(recent), strings.Join(recent, " · ")),
		fmt.Sprintf("기준: RTT %g ms 이상이면 지연, 응답 없는 연결 시도·재전송이면 실패, 같은 결과가 %d회 연속이면 바뀜", in.Rule.RTTMs, in.Rule.Consecutive))
	if e.Pods > 1 {
		lines = append(lines, fmt.Sprintf("연결을 연 Pod %d개 중 가장 나쁜 상태", e.Pods))
	}
	return strings.Join(lines, "\n")
}

// topoAlerts는 알림 줄에 띄울 말이다. 한쪽 조회가 실패해도 다른 쪽 결과로 화면을 만들고 실패를 알린다.
func topoAlerts(in topoInput) []string {
	var out []string
	if in.StateErr != nil {
		msg := fmt.Sprintf("판정 정보를 가져오지 못함: %v", in.StateErr)
		if in.State != nil {
			msg += ". 마지막으로 받은 판정 결과로 상태 색을 칠합니다."
		} else {
			msg += ". 서비스 칸에 상태 색을 칠하지 않습니다."
		}
		out = append(out, msg)
	}
	if in.ConnsErr != nil {
		out = append(out, fmt.Sprintf("연결 정보를 가져오지 못함: %v. 선을 그리지 않고 서비스 칸을 모두 수집 실패로 표시합니다.", in.ConnsErr))
	}
	return out
}
