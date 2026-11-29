package dashboard

import (
	"fmt"
	"strings"
	"time"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// 노드·서비스 칸: 화면에는 값 한 줄만 두고 자세한 값은 툴팁(Tip)에 둔다.

// ValuePart는 칸 안의 값 하나다. Class는 over(기준 이상), bad(실패), dim(값 없음) 중 하나이거나 ""다.
type ValuePart struct {
	Text, Class string
}

// ServiceTile은 서비스 칸 하나다. 화면에는 값 한 줄만 두고 인스턴스·이유·메모리는 툴팁(Tip)에 둔다.
type ServiceTile struct {
	ID, Name, Status, Class string
	Problem                 bool   // 정상이 아님(칸에 상태 배경을 칠한다)
	Target                  string // 장애 대상 이름(service:ns/name). 장애에 마우스를 올리면 이 값으로 칸을 찾는다
	Values                  []ValuePart
	Tip                     string
}

// NodeTile은 노드 칸 하나다.
type NodeTile struct {
	Name, Status, Class string
	Problem             bool
	Target              string // node:이름
	Aff                 string // 이 노드와 이 노드에 인스턴스가 있는 서비스들(공백으로 구분)
	Values              []ValuePart
	Tip                 string
}

// serviceValues는 서비스 칸의 값 한 줄이다. 앞은 응답 지연(실패면 실패 결과), 뒤는 CPU다.
// 값이 하나도 없으면 0이 아니라 "관측 불가"로 적는다.
func serviceValues(insts []*detpb.Instance, sm ServiceMetrics, th *detpb.Thresholds) []ValuePart {
	if len(insts) == 0 {
		return []ValuePart{{"인스턴스 없음", "bad"}}
	}
	var out []ValuePart
	switch fail, lat := lastFail(sm.Fail), sm.Latency.Last(); {
	case fail != "":
		out = append(out, ValuePart{fail, "bad"}) // 마지막 구간에 실패한 인스턴스가 있다
	case lat != nil:
		out = append(out, ValuePart{ms(*lat), over(*lat, th.GetProbeLatencyMs(), th)})
	case hasPending(insts):
		out = append(out, ValuePart{"준비 중", "dim"})
	}
	if cpu := sm.CPU.Last(); cpu != nil {
		out = append(out, ValuePart{pct(*cpu), over(*cpu, th.GetPodCpuLimitPercent(), th)})
	}
	if len(out) == 0 {
		return []ValuePart{{"관측 불가", "dim"}}
	}
	return out
}

// lastFail은 마지막 구간의 헬스체크 실패 결과다.
func lastFail(fails []string) string {
	if len(fails) == 0 {
		return ""
	}
	return fails[len(fails)-1]
}

func hasPending(insts []*detpb.Instance) bool {
	for _, inst := range insts {
		if inst.GetState() == detpb.InstanceState_INSTANCE_STATE_PENDING {
			return true
		}
	}
	return false
}

// serviceTip은 서비스 칸의 툴팁이다: 이름·상태, 이유, 인스턴스마다 Pod·노드·상태, 메모리.
func serviceTip(s *detpb.Service, status string, sm ServiceMetrics) string {
	lines := []string{s.GetName() + " · " + status}
	if r := s.GetReason(); r != "" {
		lines = append(lines, r)
	}
	if len(s.GetInstances()) == 0 {
		lines = append(lines, "인스턴스 없음")
	}
	for _, inst := range s.GetInstances() {
		line := inst.GetPod() + " · " + inst.GetNode() + " · " + instanceLabel(inst.GetState())
		if r := inst.GetProbeResult(); r != "" && r != "ok" {
			line += " (" + r + ")"
		}
		lines = append(lines, line)
	}
	if v := sm.Memory.Last(); v != nil {
		lines = append(lines, "메모리 "+mibText(*v))
	}
	return strings.Join(lines, "\n")
}

func instanceLabel(s detpb.InstanceState) string {
	switch s {
	case detpb.InstanceState_INSTANCE_STATE_HEALTHY:
		return "정상"
	case detpb.InstanceState_INSTANCE_STATE_FAILING:
		return "실패"
	case detpb.InstanceState_INSTANCE_STATE_PENDING:
		return "준비 중"
	case detpb.InstanceState_INSTANCE_STATE_UNOBSERVABLE:
		return "관측 불가"
	default:
		return "알 수 없음"
	}
}

// nodeTile은 노드 칸을 만든다. 평소에는 CPU·메모리를, 연락이 끊긴 노드는 Heartbeat 경과 시간을 먼저 적는다.
func nodeTile(n *detpb.Node, services []*detpb.Service, nm NodeMetrics, th *detpb.Thresholds, now time.Time) NodeTile {
	status := nodeStatus(n.GetStatus())
	t := NodeTile{Name: n.GetName(), Status: status, Class: classOf(status), Problem: status != "UP", Target: "node:" + n.GetName()}

	if status == "UNREACHABLE" || status == "SUSPECTED" {
		hb := "HB 없음"
		if at := n.GetLastHeartbeatAt(); at != nil {
			hb = "HB " + dur(now.Sub(at.AsTime()))
		}
		t.Values = append(t.Values, ValuePart{hb, "bad"})
	}
	cpu, mem := nm.CPU.Last(), nm.Memory.Last()
	if cpu != nil {
		t.Values = append(t.Values, ValuePart{"CPU " + pct(*cpu), over(*cpu, th.GetNodeCpuPercent(), th)})
	}
	if mem != nil {
		t.Values = append(t.Values, ValuePart{"메모리 " + pct(*mem), over(*mem, th.GetNodeMemoryPercent(), th)})
	}
	if cpu == nil && mem == nil {
		t.Values = append(t.Values, ValuePart{"수집 없음", "dim"})
	}

	// 영향 대상: 이 노드와, 이 노드에 인스턴스가 하나라도 있는 서비스
	aff := []string{t.Target}
	for _, s := range services {
		for _, inst := range s.GetInstances() {
			if inst.GetNode() == n.GetName() {
				aff = append(aff, "service:"+s.GetId())
				break
			}
		}
	}
	t.Aff = strings.Join(aff, " ")

	lines := []string{n.GetName() + " · " + status}
	if r := n.GetReason(); r != "" {
		lines = append(lines, r)
	}
	if hb := n.GetLastHeartbeatAt(); hb != nil {
		lines = append(lines, "마지막 Heartbeat "+clock(hb)+" ("+ago(now, hb.AsTime())+")")
	} else {
		lines = append(lines, "Heartbeat 받은 적 없음")
	}
	if st := n.GetAgentStartedAt(); st != nil {
		lines = append(lines, "Agent 시작 "+clock(st))
	}
	if nm.SendFailures != nil {
		lines = append(lines, fmt.Sprintf("전송 실패 %d회", *nm.SendFailures))
	}
	if nm.RxBps != nil || nm.TxBps != nil {
		lines = append(lines, "네트워크 수신 "+rate(nm.RxBps)+" · 송신 "+rate(nm.TxBps))
	}
	if len(nm.Peers) > 0 {
		lines = append(lines, "다른 노드에서 TCP 연결")
		for _, peer := range nm.Peers {
			v := peer.Result
			if peer.Result == "ok" && peer.Ms != nil {
				v = ms(*peer.Ms)
			}
			lines = append(lines, peer.From+" → "+v)
		}
	}
	t.Tip = strings.Join(lines, "\n")
	return t
}

// over는 값이 기준 이상이면 "over"다. 기준값을 받지 못했으면(th == nil) 표시하지 않는다.
func over(v, limit float64, th *detpb.Thresholds) string {
	if th == nil || v < limit {
		return ""
	}
	return "over"
}
