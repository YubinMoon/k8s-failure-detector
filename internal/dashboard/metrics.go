package dashboard

import (
	"sort"
	"strings"
	"time"

	"github.com/YubinMoon/k8s-failure-detector/internal/detect"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// bucketSize는 그래프 점 하나가 맡는 구간의 길이다.
// 노드마다 관측 시각이 달라서, 같은 구간에 든 샘플을 한 점으로 묶는다.
const bucketSize = 10 * time.Second

const mib = 1024 * 1024

// Series는 그래프 하나의 점 목록이다. 구간마다 점 하나이고, 값이 없는 구간은 nil이다(0으로 채우지 않는다).
type Series []*float64

// Last는 마지막 점(카드에 적는 현재값)이다. 마지막 구간이 비어 있으면 nil이다.
func (s Series) Last() *float64 {
	if len(s) == 0 {
		return nil
	}
	return s[len(s)-1]
}

// ServiceMetrics는 서비스 하나의 그래프 점이다.
type ServiceMetrics struct {
	CPU     Series   // CPU 사용률(limit 대비 %), 인스턴스 중 최대
	Latency Series   // 헬스체크 지연(ms), 결과가 ok인 것 중 인스턴스 최대
	Memory  Series   // 메모리(MiB), 인스턴스 합
	Fail    []string // 구간별 헬스체크 실패 결과(timeout 등). 실패한 인스턴스가 없으면 ""
}

// NodeMetrics는 노드 하나의 그래프 점과 최근 값이다.
type NodeMetrics struct {
	CPU    Series // %
	Memory Series // %

	// 아래는 범위 안 마지막 값이다. 노드 칸의 툴팁에만 쓴다. 값이 없으면 nil이다.
	RxBps, TxBps *float64 // 마지막 보고의 인터페이스 수신·송신 합(bytes/s)
	SendFailures *uint64  // 마지막 Heartbeat의 누적 전송 실패 수
	Peers        []PeerRTT
}

// PeerRTT는 다른 노드의 Agent가 이 노드로 잰 마지막 TCP 연결 결과다.
type PeerRTT struct {
	From, Result string
	Ms           *float64
}

// Metrics는 화면에 그릴 서비스·노드별 그래프 점이다.
type Metrics struct {
	Services map[string]ServiceMetrics // 키: <namespace>/<service>
	Nodes    map[string]NodeMetrics    // 키: 노드 이름
}

// buckets는 [now − 표시 범위, now)를 10초 구간으로 나눈 것이다.
// 마지막 구간이 요청 시각에서 끝나게 해서, 막 시작한 구간 때문에 현재값이 비는 일이 없게 한다.
type buckets struct {
	start, end time.Time
	n          int // 구간 수
}

func newBuckets(now time.Time, rng time.Duration) buckets {
	return buckets{start: now.Add(-rng), end: now, n: int(rng / bucketSize)}
}

// index는 t가 들어가는 구간 번호다. 범위 밖이면 -1이다.
// 구간은 시작을 포함하고 끝을 제외한다(Collector 조회 기간과 같은 규칙).
func (b buckets) index(t time.Time) int {
	if t.Before(b.start) || !t.Before(b.end) {
		return -1
	}
	return int(t.Sub(b.start) / bucketSize)
}

// podKey는 같은 보고에 담긴 Pod 하나를 가리킨다(Detection Engine과 같은 묶음).
type podKey struct {
	node string
	at   int64  // 관측 시각 UnixNano
	pod  string // <namespace>/<pod>
}

// podPoint는 같은 보고에 담긴 Pod 하나의 값이다. 값이 없으면 nil이다.
type podPoint struct {
	at                   time.Time
	service              string // <namespace>/<service>
	cpu, latency, memory *float64
	fail                 string // 헬스체크 실패 결과. 성공이거나 해당 없음이면 ""
}

// buildMetrics는 조회 응답을 서비스·노드별 그래프 점으로 바꾼다.
// services, nodes(Detection Engine이 돌려준 대상)에 있는 것만 계산한다.
func buildMetrics(resp *detpb.QueryResponse, now time.Time, rng time.Duration, services, nodes []string) Metrics {
	b := newBuckets(now, rng)
	m := Metrics{Services: map[string]ServiceMetrics{}, Nodes: map[string]NodeMetrics{}}
	for _, id := range services {
		m.Services[id] = ServiceMetrics{CPU: make(Series, b.n), Latency: make(Series, b.n), Memory: make(Series, b.n), Fail: make([]string, b.n)}
	}
	for _, name := range nodes {
		m.Nodes[name] = NodeMetrics{CPU: make(Series, b.n), Memory: make(Series, b.n)}
	}

	// 노드: 구간마다 그 구간의 마지막 보고 값을 쓴다.
	nodeAt := map[string][]time.Time{} // 노드별로 각 구간에 쓴 샘플의 관측 시각
	for _, r := range resp.GetReports() {
		nm, found := m.Nodes[r.GetNode()]
		t := r.GetObservedAt().AsTime()
		i := b.index(t)
		if !found || i < 0 {
			continue
		}
		if nodeAt[r.GetNode()] == nil {
			nodeAt[r.GetNode()] = make([]time.Time, b.n)
		}
		if used := nodeAt[r.GetNode()][i]; !used.IsZero() && t.Before(used) {
			continue // 같은 구간에 더 늦은 샘플이 이미 있다
		}
		nodeAt[r.GetNode()][i] = t
		nm.CPU[i], nm.Memory[i] = r.CpuPercent, r.MemoryPercent
	}

	// 서비스: 1) 같은 보고의 Pod·컨테이너·헬스체크 행을 Pod 점 하나로 묶는다.
	points := map[podKey]*podPoint{}
	for _, p := range resp.GetPods() {
		svc := p.GetNamespace() + "/" + p.GetService()
		t := p.GetObservedAt().AsTime()
		if _, found := m.Services[svc]; !found || b.index(t) < 0 {
			continue
		}
		k := podKey{node: p.GetNode(), at: t.UnixNano(), pod: p.GetNamespace() + "/" + p.GetPod()}
		if points[k] == nil {
			points[k] = &podPoint{at: t, service: svc}
		}
	}
	containers := map[podKey][]*detpb.ContainerRow{}
	for _, c := range resp.GetContainers() {
		k := podKey{node: c.GetNode(), at: c.GetObservedAt().AsTime().UnixNano(), pod: c.GetNamespace() + "/" + c.GetPod()}
		if points[k] != nil {
			containers[k] = append(containers[k], c)
		}
	}
	for _, p := range resp.GetProbes() {
		k := podKey{node: p.GetNode(), at: p.GetObservedAt().AsTime().UnixNano(), pod: p.GetTargetPod()}
		// 실패한 헬스체크는 지연 값이 없다. 실패 결과는 따로 남겨 그래프 위쪽에 표시한다.
		pt := points[k]
		if pt == nil {
			continue
		}
		if p.GetResult() == pb.ProbeResult_PROBE_RESULT_OK {
			pt.latency = p.LatencyMs
		} else if failed(p.GetResult()) {
			pt.fail = resultName(p.GetResult())
		}
	}
	for k, pt := range points {
		pt.cpu = detect.PodCPUPercent(containers[k]) // Detection Engine의 서비스 CPU 규칙과 같은 값
		pt.memory = memoryMiB(containers[k])
	}

	// 2) 서비스·구간마다 Pod별로 그 구간의 마지막 점만 남긴다.
	type slot struct {
		service string
		i       int
	}
	latest := map[slot]map[string]*podPoint{} // (서비스, 구간) → Pod → 마지막 점
	for k, pt := range points {
		s := slot{service: pt.service, i: b.index(pt.at)}
		if latest[s] == nil {
			latest[s] = map[string]*podPoint{}
		}
		if old := latest[s][k.pod]; old == nil || pt.at.After(old.at) {
			latest[s][k.pod] = pt
		}
	}

	// 3) 인스턴스 값을 서비스 값으로 합친다. CPU·지연은 최대, 메모리는 합이다.
	for s, pods := range latest {
		var cpu, latency, memory []*float64
		fail := ""
		for _, pod := range sortedKeys(pods) { // 실패 결과가 여럿이면 Pod 이름순 첫 번째를 쓴다
			pt := pods[pod]
			cpu = append(cpu, pt.cpu)
			latency = append(latency, pt.latency)
			memory = append(memory, pt.memory)
			if fail == "" {
				fail = pt.fail
			}
		}
		sm := m.Services[s.service]
		sm.CPU[s.i] = highest(cpu)
		sm.Latency[s.i] = highest(latency)
		sm.Memory[s.i] = total(memory)
		sm.Fail[s.i] = fail
	}

	addNodeDetails(resp, b, m.Nodes)
	return m
}

// addNodeDetails는 노드 칸 툴팁에 쓰는 마지막 값(네트워크, 다른 노드에서 잰 연결, 전송 실패)을 채운다.
func addNodeDetails(resp *detpb.QueryResponse, b buckets, nodes map[string]NodeMetrics) {
	// 네트워크: 노드마다 마지막 관측 시각의 인터페이스 값을 더한다.
	lastIface := map[string]time.Time{}
	for _, r := range resp.GetInterfaces() {
		if t := r.GetObservedAt().AsTime(); b.index(t) >= 0 && t.After(lastIface[r.GetNode()]) {
			lastIface[r.GetNode()] = t
		}
	}
	for _, r := range resp.GetInterfaces() {
		nm, found := nodes[r.GetNode()]
		if !found || !r.GetObservedAt().AsTime().Equal(lastIface[r.GetNode()]) {
			continue
		}
		nm.RxBps, nm.TxBps = add(nm.RxBps, r.RxBps), add(nm.TxBps, r.TxBps)
		nodes[r.GetNode()] = nm
	}

	// 다른 노드에서 잰 연결: (대상 노드, 출발 노드)마다 마지막 행을 쓴다.
	type pair struct{ to, from string }
	lastProbe := map[pair]*detpb.NodeProbeRow{}
	for _, r := range resp.GetNodeProbes() {
		k := pair{to: r.GetTargetNode(), from: r.GetNode()}
		t := r.GetObservedAt().AsTime()
		if old := lastProbe[k]; b.index(t) >= 0 && (old == nil || t.After(old.GetObservedAt().AsTime())) {
			lastProbe[k] = r
		}
	}
	for k, r := range lastProbe {
		if nm, found := nodes[k.to]; found {
			nm.Peers = append(nm.Peers, PeerRTT{From: k.from, Result: resultName(r.GetTcpResult()), Ms: r.TcpLatencyMs})
			nodes[k.to] = nm
		}
	}
	for name, nm := range nodes {
		sort.Slice(nm.Peers, func(i, j int) bool { return nm.Peers[i].From < nm.Peers[j].From })
		nodes[name] = nm
	}

	// 전송 실패: 노드마다 마지막으로 받은 Heartbeat의 값이다.
	lastHB := map[string]time.Time{}
	for _, r := range resp.GetHeartbeats() {
		nm, found := nodes[r.GetNode()]
		t := r.GetReceivedAt().AsTime()
		if !found || b.index(t) < 0 || !t.After(lastHB[r.GetNode()]) {
			continue
		}
		lastHB[r.GetNode()] = t
		v := r.GetSendFailures()
		nm.SendFailures = &v
		nodes[r.GetNode()] = nm
	}
}

// add는 두 값의 합이다. 한쪽이 비어 있으면 다른 쪽을 쓴다.
func add(a, b *float64) *float64 {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	v := *a + *b
	return &v
}

// failed는 헬스체크 결과가 실패인지 본다. 성공, 해당 없음(열린 포트 없음), 0번 값은 실패가 아니다.
func failed(r pb.ProbeResult) bool {
	return r != pb.ProbeResult_PROBE_RESULT_OK && r != pb.ProbeResult_PROBE_RESULT_NOT_APPLICABLE &&
		r != pb.ProbeResult_PROBE_RESULT_UNSPECIFIED
}

// resultName은 proto enum을 짧은 이름으로 바꾼다(PROBE_RESULT_TIMEOUT → timeout). Detection Engine과 같은 이름이다.
func resultName(r pb.ProbeResult) string {
	if r == pb.ProbeResult_PROBE_RESULT_UNSPECIFIED {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(r.String(), "PROBE_RESULT_"))
}

// sortedKeys는 맵의 키를 이름순으로 돌려준다(결과를 매번 같게 하기 위해서다).
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// memoryMiB는 Pod 하나의 컨테이너 메모리 합(MiB)이다.
// 컨테이너가 없거나 하나라도 값이 비어 있으면 nil이다(일부만 더한 값은 실제보다 작다).
func memoryMiB(containers []*detpb.ContainerRow) *float64 {
	if len(containers) == 0 {
		return nil
	}
	var sum uint64
	for _, c := range containers {
		if c.MemoryBytes == nil {
			return nil
		}
		sum += c.GetMemoryBytes()
	}
	v := float64(sum) / mib
	return &v
}

// highest는 값이 있는 것 중 가장 큰 값이다. 모두 비어 있으면 nil이다.
func highest(values []*float64) *float64 {
	var out *float64
	for _, v := range values {
		if v != nil && (out == nil || *v > *out) {
			out = v
		}
	}
	return out
}

// total은 값의 합이다. 하나라도 비어 있으면 nil이다(일부만 더한 값은 실제보다 작다).
func total(values []*float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	var sum float64
	for _, v := range values {
		if v == nil {
			return nil
		}
		sum += *v
	}
	return &sum
}
