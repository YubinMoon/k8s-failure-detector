// Package detect는 Collector 조회 응답과 현재 시각으로 서비스·노드 상태와 장애 기록을 만든다.
// 네트워크와 시계에 기대지 않으므로 테스트에서 응답과 시각을 직접 넣을 수 있다.
package detect

import (
	"slices"
	"strings"
	"time"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// podSample은 Agent 보고 1건(한 노드, 한 관측 시각)에 담긴 Pod 하나의 관측값이다.
type podSample struct {
	At      time.Time // 관측 시각 (Agent 노드 시계)
	Node    string
	Pod     string   // <namespace>/<pod>
	Service string   // <namespace>/<service>
	Phase   string   // Kubernetes API
	Ready   bool     // Kubernetes API
	Result  string   // 헬스체크 결과(ok, timeout 등). 헬스체크 행이 없으면 ""
	Latency *float64 // 헬스체크 지연 ms. 결과가 ok일 때만 있다
	// CPUPercent는 limit이 있는 컨테이너 중 가장 높은 limit 대비 CPU 사용률(%)이다.
	// limit이 있는 컨테이너가 없거나, 그중 하나라도 CPU 값이 없으면 nil이다.
	CPUPercent *float64
}

// nodeSample은 보고 1건의 노드 리소스 값이다. 값이 없으면 nil이다.
type nodeSample struct {
	At     time.Time
	CPU    *float64 // %
	Memory *float64 // %
}

// pathSample은 노드 사이 측정 1건이다(출발 노드 → 대상 노드).
type pathSample struct {
	At       time.Time
	From, To string
	Result   string   // TCP 결과
	Latency  *float64 // TCP 연결 시간 ms. 결과가 ok일 때만 있다
}

// heartbeat는 노드의 가장 최근 Heartbeat다.
type heartbeat struct {
	ReceivedAt time.Time // Collector가 받은 시각 (Collector 시계)
	StartedAt  time.Time // Agent 시작 시각
}

// podRef는 노드의 마지막 보고에 있던 Pod 하나다.
type podRef struct {
	Pod     string // <namespace>/<pod>
	Service string // <namespace>/<service>
}

// samples는 조회 응답 하나를 대상별로 정리한 것이다. 목록은 모두 관측 시각 순서다.
type samples struct {
	pods       map[string][]podSample  // Pod별
	nodes      map[string][]nodeSample // 노드별
	paths      map[string][]pathSample // "출발->대상" 경로별
	heartbeats map[string]heartbeat    // 노드별 가장 최근 Heartbeat
	lastReport map[string]time.Time    // 노드별 마지막 보고의 관측 시각
	lastPods   map[string][]podRef     // 노드별 마지막 보고에 있던 Pod
}

func pathKey(from, to string) string { return from + "->" + to }

// resultName은 proto enum을 문서의 짧은 이름으로 바꾼다(PROBE_RESULT_OK → ok). 0번 값은 ""이다.
func resultName(r pb.ProbeResult) string {
	if r == pb.ProbeResult_PROBE_RESULT_UNSPECIFIED {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(r.String(), "PROBE_RESULT_"))
}

// sampleKey는 같은 보고에 속한 Pod 행을 찾는 열쇠다.
type sampleKey struct {
	node string
	at   int64 // 관측 시각 UnixNano
	pod  string
}

// PodCPUPercent는 같은 보고에 담긴 Pod 하나의 컨테이너 행으로 Pod CPU 사용률(limit 대비 %)을 구한다.
// limit이 있는 컨테이너마다 사용량 ÷ limit × 100을 구해 가장 높은 값을 쓴다.
// limit은 컨테이너마다 걸리므로 합이 아니라 가장 높은 비율로 정한다.
// limit이 있는 컨테이너가 없거나, 그중 하나라도 CPU 값이 비어 있으면 nil이다
// (일부 컨테이너만 보고 정한 값은 실제보다 작을 수 있다).
// Dashboard도 판정과 같은 값을 보여 주기 위해 이 함수를 쓴다.
func PodCPUPercent(containers []*detpb.ContainerRow) *float64 {
	var highest float64
	count := 0 // limit이 있고 CPU 값도 있는 컨테이너 수
	for _, c := range containers {
		// limit이 없는 컨테이너는 비율을 낼 수 없으므로 뺀다. limit이 0 이하인 값도 limit 없음으로 본다.
		limit := c.GetCpuLimitMillicores()
		if c.CpuLimitMillicores == nil || limit <= 0 {
			continue
		}
		if c.CpuMillicores == nil {
			return nil
		}
		ratio := c.GetCpuMillicores() / limit * 100
		if count == 0 || ratio > highest {
			highest = ratio
		}
		count++
	}
	if count == 0 {
		return nil
	}
	return &highest
}

// buildSamples는 조회 응답을 대상별 샘플로 정리한다.
// namespaces가 비어 있지 않으면 그 namespace의 Pod만 남긴다(노드 샘플에는 영향 없음).
func buildSamples(resp *detpb.QueryResponse, namespaces []string) samples {
	s := samples{
		pods:       map[string][]podSample{},
		nodes:      map[string][]nodeSample{},
		paths:      map[string][]pathSample{},
		heartbeats: map[string]heartbeat{},
		lastReport: map[string]time.Time{},
		lastPods:   map[string][]podRef{},
	}

	for _, r := range resp.GetReports() {
		at := r.GetObservedAt().AsTime()
		s.nodes[r.GetNode()] = append(s.nodes[r.GetNode()], nodeSample{At: at, CPU: r.CpuPercent, Memory: r.MemoryPercent})
		if at.After(s.lastReport[r.GetNode()]) {
			s.lastReport[r.GetNode()] = at
		}
	}

	// 1) Pod 행으로 샘플 틀을 만든다. 2) 같은 보고의 컨테이너 CPU 사용률을 구한다. 3) 헬스체크 결과를 붙인다.
	byKey := map[sampleKey]*podSample{}
	var keys []sampleKey // 응답 순서를 지키기 위한 목록
	for _, p := range resp.GetPods() {
		if len(namespaces) > 0 && !slices.Contains(namespaces, p.GetNamespace()) {
			continue
		}
		id := p.GetNamespace() + "/" + p.GetPod()
		at := p.GetObservedAt().AsTime()
		k := sampleKey{node: p.GetNode(), at: at.UnixNano(), pod: id}
		if _, dup := byKey[k]; dup {
			continue
		}
		byKey[k] = &podSample{
			At: at, Node: p.GetNode(), Pod: id, Service: p.GetNamespace() + "/" + p.GetService(),
			Phase: p.GetPhase(), Ready: p.GetReady(),
		}
		keys = append(keys, k)
	}

	containers := map[sampleKey][]*detpb.ContainerRow{}
	for _, c := range resp.GetContainers() {
		k := sampleKey{node: c.GetNode(), at: c.GetObservedAt().AsTime().UnixNano(), pod: c.GetNamespace() + "/" + c.GetPod()}
		if byKey[k] == nil {
			continue // 판정 대상이 아닌 Pod
		}
		containers[k] = append(containers[k], c)
	}

	for _, p := range resp.GetProbes() {
		k := sampleKey{node: p.GetNode(), at: p.GetObservedAt().AsTime().UnixNano(), pod: p.GetTargetPod()}
		if ps := byKey[k]; ps != nil {
			ps.Result = resultName(p.GetResult())
			ps.Latency = p.LatencyMs
		}
	}

	for _, k := range keys {
		ps := byKey[k]
		ps.CPUPercent = PodCPUPercent(containers[k])
		s.pods[ps.Pod] = append(s.pods[ps.Pod], *ps)
	}

	for _, p := range resp.GetNodeProbes() {
		key := pathKey(p.GetNode(), p.GetTargetNode())
		s.paths[key] = append(s.paths[key], pathSample{
			At: p.GetObservedAt().AsTime(), From: p.GetNode(), To: p.GetTargetNode(),
			Result: resultName(p.GetTcpResult()), Latency: p.TcpLatencyMs,
		})
	}

	for _, h := range resp.GetHeartbeats() {
		received := h.GetReceivedAt().AsTime()
		if received.After(s.heartbeats[h.GetNode()].ReceivedAt) {
			s.heartbeats[h.GetNode()] = heartbeat{ReceivedAt: received, StartedAt: h.GetStartedAt().AsTime()}
		}
	}

	// Collector는 관측 시각 순으로 돌려주지만, 판정이 그 순서에 기대므로 여기서 한 번 더 정렬한다.
	for _, list := range s.nodes {
		slices.SortStableFunc(list, func(a, b nodeSample) int { return a.At.Compare(b.At) })
	}
	for _, list := range s.pods {
		slices.SortStableFunc(list, func(a, b podSample) int { return a.At.Compare(b.At) })
	}
	for _, list := range s.paths {
		slices.SortStableFunc(list, func(a, b pathSample) int { return a.At.Compare(b.At) })
	}

	// 노드별 마지막 보고에 있던 Pod 목록. Heartbeat가 끊긴 뒤 그 노드에 있던 인스턴스를 찾는 데 쓴다.
	for _, k := range keys {
		ps := byKey[k]
		if ps.At.Equal(s.lastReport[ps.Node]) {
			s.lastPods[ps.Node] = append(s.lastPods[ps.Node], podRef{Pod: ps.Pod, Service: ps.Service})
		}
	}
	for _, list := range s.lastPods {
		slices.SortFunc(list, func(a, b podRef) int { return strings.Compare(a.Pod, b.Pod) })
	}
	return s
}
