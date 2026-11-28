package detect

import (
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// 테스트 공통 시각과 도우미. 시각은 모두 UTC로 고정한다.
var t0 = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func ts(t time.Time) *timestamppb.Timestamp { return timestamppb.New(t) }

func f64(v float64) *float64 { return &v }

// testConfig는 COLLECTOR_ADDR만 채운 기본 설정이다(N = M = 3, STALE_AFTER 20s).
func testConfig() config.DetectorConfig {
	c, err := config.LoadDetector(func(k string) string {
		if k == "COLLECTOR_ADDR" {
			return "collector:9000"
		}
		return ""
	})
	if err != nil {
		panic(err)
	}
	return c
}

const (
	okResult      = pb.ProbeResult_PROBE_RESULT_OK
	timeoutResult = pb.ProbeResult_PROBE_RESULT_TIMEOUT
	refusedResult = pb.ProbeResult_PROBE_RESULT_REFUSED
	errorResult   = pb.ProbeResult_PROBE_RESULT_ERROR
	naResult      = pb.ProbeResult_PROBE_RESULT_NOT_APPLICABLE
)

// podIn은 보고 1건에 담긴 Pod 하나의 입력이다. 비운 필드는 정상값으로 채운다.
type podIn struct {
	ns, pod, svc string
	phase        string         // 비우면 Running
	notReady     bool           // true면 ready=false
	result       pb.ProbeResult // 비우면 ok
	latency      *float64       // 비우면 result가 ok일 때 2ms
	ctrs         []ctrIn        // 컨테이너. 비우면 CPU 10m, limit 200m인 컨테이너 하나 (5%)
	noProbe      bool           // 헬스체크 행을 넣지 않음
}

// ctrIn은 컨테이너 하나의 CPU 사용량과 limit(millicores)이다. nil이면 값 없음 또는 limit 없음이다.
type ctrIn struct{ cpu, limit *float64 }

// fixture는 Collector Query 응답을 차례로 쌓는다.
type fixture struct{ resp detpb.QueryResponse }

func (f *fixture) report(node string, when time.Time, cpu, mem *float64) {
	f.resp.Reports = append(f.resp.Reports, &detpb.ReportRow{
		AgentId: "agent-" + node, Node: node, ObservedAt: ts(when), ReceivedAt: ts(when),
		CpuPercent: cpu, MemoryPercent: mem,
	})
}

func (f *fixture) heartbeat(node string, when, started time.Time) {
	f.resp.Heartbeats = append(f.resp.Heartbeats, &detpb.HeartbeatRow{
		ReceivedAt: ts(when), AgentId: "agent-" + node, Node: node,
		StartedAt: ts(started), SentAt: ts(when),
	})
}

func (f *fixture) pod(node string, when time.Time, p podIn) {
	if p.ns == "" {
		p.ns = "shop"
	}
	if p.phase == "" {
		p.phase = "Running"
	}
	if p.result == 0 {
		p.result = okResult
	}
	if p.latency == nil && p.result == okResult {
		p.latency = f64(2)
	}
	if p.ctrs == nil {
		p.ctrs = []ctrIn{{cpu: f64(10), limit: f64(200)}}
	}
	f.resp.Pods = append(f.resp.Pods, &detpb.PodRow{
		ObservedAt: ts(when), Node: node, Namespace: p.ns, Pod: p.pod, PodUid: "uid-" + p.pod,
		Service: p.svc, Phase: p.phase, Ready: !p.notReady,
	})
	for i, c := range p.ctrs {
		f.resp.Containers = append(f.resp.Containers, &detpb.ContainerRow{
			ObservedAt: ts(when), Node: node, Namespace: p.ns, Pod: p.pod, Service: p.svc,
			Name: "c" + string(rune('0'+i)), CpuMillicores: c.cpu, CpuLimitMillicores: c.limit,
		})
	}
	if !p.noProbe {
		f.resp.Probes = append(f.resp.Probes, &detpb.ProbeRow{
			ObservedAt: ts(when), Node: node, TargetPod: p.ns + "/" + p.pod, Service: p.svc,
			Source: "agent:" + node, Result: p.result, LatencyMs: p.latency,
		})
	}
}

// nodeIn은 한 판정 주기에 노드 하나가 보내는 보고다. cpu·mem을 비우면 20%, 30%다.
type nodeIn struct {
	name     string
	cpu, mem *float64
	pods     []podIn
	noHB     bool // Heartbeat를 보내지 않음
	noReport bool // 보고를 보내지 않음
	started  int  // Agent 시작 시각(초). 기본 -100
}

// cycle은 sec 시각에 노드마다 보고와 Heartbeat를 넣는다(관측 시각 = 수신 시각).
func (f *fixture) cycle(sec int, nodes ...nodeIn) {
	for _, n := range nodes {
		if !n.noReport {
			cpu, mem := n.cpu, n.mem
			if cpu == nil {
				cpu = f64(20)
			}
			if mem == nil {
				mem = f64(30)
			}
			f.report(n.name, at(sec), cpu, mem)
			for _, p := range n.pods {
				f.pod(n.name, at(sec), p)
			}
		}
		if !n.noHB {
			started := n.started
			if started == 0 {
				started = -100
			}
			f.heartbeat(n.name, at(sec), at(started))
		}
	}
}

// run은 from초부터 to초까지 5초마다 같은 보고를 넣고 판정해 마지막 결과를 돌려준다.
func run(e *Engine, f *fixture, from, to int, nodes ...nodeIn) State {
	var st State
	for sec := from; sec <= to; sec += 5 {
		f.cycle(sec, nodes...)
		st = e.evaluate(&f.resp, at(sec))
	}
	return st
}

// findIncident는 결과에서 (규칙, 대상)의 가장 최근 장애를 찾는다. 없으면 nil.
func findIncident(st State, rule, target string) *Incident {
	for i := range st.Incidents {
		if st.Incidents[i].Rule == rule && st.Incidents[i].Target == target {
			return &st.Incidents[i]
		}
	}
	return nil
}

func findService(st State, id string) *ServiceState {
	for i := range st.Services {
		if st.Services[i].ID == id {
			return &st.Services[i]
		}
	}
	return nil
}

func findNode(st State, name string) *NodeState {
	for i := range st.Nodes {
		if st.Nodes[i].Name == name {
			return &st.Nodes[i]
		}
	}
	return nil
}

func (f *fixture) nodeProbe(from, to string, when time.Time, result pb.ProbeResult, latency *float64) {
	f.resp.NodeProbes = append(f.resp.NodeProbes, &detpb.NodeProbeRow{
		ObservedAt: ts(when), Node: from, TargetNode: to, TcpResult: result, TcpLatencyMs: latency,
	})
}
