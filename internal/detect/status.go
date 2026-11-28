package detect

import (
	"slices"
	"strings"
	"time"
)

// 서비스·노드 상태
const (
	StatusUp          = "UP"
	StatusWarn        = "WARN"
	StatusDown        = "DOWN"        // 서비스만
	StatusUnknown     = "UNKNOWN"     // 서비스만
	StatusUnreachable = "UNREACHABLE" // 노드만
	StatusSuspected   = "SUSPECTED"
)

// State는 판정 한 주기의 결과다. Dashboard가 GetState로 가져간다.
type State struct {
	GeneratedAt time.Time // 이 결과를 만든 판정 시각
	Observation Observation
	Thresholds  Thresholds // 메트릭 판정 기준값. Dashboard가 그래프 기준선을 그리는 데 쓴다
	Summary     Summary
	Services    []ServiceState
	Nodes       []NodeState
	Incidents   []Incident // 열린 장애 전부와 최근 닫힌 장애, 최근 것부터
}

// Thresholds는 메트릭 규칙의 기준값(설정값)이다.
// Dashboard에 같은 값을 따로 설정하면 한쪽만 바뀌었을 때 기준선과 실제 판정이 어긋나므로 여기서 함께 준다.
type Thresholds struct {
	NodeCPUPercent     float64 // NODE_CPU_HIGH_PERCENT
	NodeMemoryPercent  float64 // NODE_MEMORY_HIGH_PERCENT
	PodCPULimitPercent float64 // POD_CPU_HIGH_PERCENT
	ProbeLatencyMs     float64 // PROBE_LATENCY_HIGH_MS
}

// Observation은 관측 상태다. 관측 실패는 대상 서비스의 장애와 구분해 여기에만 표시한다.
type Observation struct {
	OK            bool
	LastSuccessAt time.Time // 마지막으로 판정을 마친 시각. 한 번도 못 했으면 비어 있다
	Message       string
}

// Summary는 전체 요약이다.
type Summary struct {
	Nodes, Services                    int
	Up, Warn, Down, Suspected, Unknown int // 상태별 서비스 수
}

// ServiceState는 서비스 하나의 상태다.
type ServiceState struct {
	ID        string // <namespace>/<service>
	Name      string
	Status    string // UP | WARN | DOWN | SUSPECTED | UNKNOWN
	Reason    string // 상태 이유 한 줄
	Instances []InstanceState
}

// InstanceState는 인스턴스(Pod) 하나의 상태다.
type InstanceState struct {
	Pod, Node   string
	State       string // healthy | failing | pending | unobservable
	ProbeResult string // 가장 최근 헬스체크 결과. 없으면 ""
}

// NodeState는 노드 하나의 상태다.
type NodeState struct {
	Name            string
	Status          string // UP | WARN | UNREACHABLE | SUSPECTED
	Reason          string
	LastHeartbeatAt time.Time // 비어 있으면 Heartbeat를 받은 적 없음
	AgentStartedAt  time.Time
}

// buildState는 이번 판정의 인스턴스와 장애 기록으로 결과를 만든다.
func (e *Engine) buildState(insts map[string][]instance, now time.Time) State {
	st := State{GeneratedAt: now, Observation: Observation{OK: true, LastSuccessAt: now}, Thresholds: e.thresholds()}

	netDegraded := map[string]bool{} // 네트워크 저하 장애가 열린 노드
	for _, name := range sortedKeys(e.nodes) {
		n := e.nodes[name]
		status, reason := e.nodeStatus(name)
		st.Nodes = append(st.Nodes, NodeState{
			Name: name, Status: status, Reason: reason,
			LastHeartbeatAt: n.LastHeartbeat, AgentStartedAt: n.StartedAt,
		})
		if e.book.find(RuleNodeNetwork, "node:"+name) != nil {
			netDegraded[name] = true
		}
	}

	for _, id := range sortedKeys(e.services) {
		list := insts[id]
		ss := ServiceState{ID: id, Name: e.services[id].Name}
		for _, in := range list {
			ss.Instances = append(ss.Instances, InstanceState{Pod: in.Pod, Node: in.Node, State: in.State, ProbeResult: in.Last.Result})
		}
		ss.Status, ss.Reason = e.serviceStatus(id, list, netDegraded)
		st.Services = append(st.Services, ss)
		switch ss.Status {
		case StatusUp:
			st.Summary.Up++
		case StatusWarn:
			st.Summary.Warn++
		case StatusDown:
			st.Summary.Down++
		case StatusSuspected:
			st.Summary.Suspected++
		default:
			st.Summary.Unknown++
		}
	}

	st.Summary.Nodes = len(st.Nodes)
	st.Summary.Services = len(st.Services)
	st.Incidents = e.book.snapshot()
	return st
}

// serviceStatus는 서비스 상태와 이유를 정한다. 조건이 겹치면 DOWN, SUSPECTED, WARN, UP 순으로 앞선 것을 쓴다.
func (e *Engine) serviceStatus(id string, list []instance, netDegraded map[string]bool) (string, string) {
	target := "service:" + id
	var warning *Incident
	for _, rule := range []string{RuleServiceUnavailable, RuleCPUHigh, RuleLatencyHigh} {
		inc := e.book.find(rule, target)
		if inc == nil {
			continue
		}
		if inc.Severity == Critical {
			return StatusDown, inc.Evidence.Note
		}
		if warning == nil {
			warning = inc
		}
	}

	healthy, unobservable := 0, 0
	var blindNodes []string // 관측 불가 인스턴스가 있는 노드
	for _, in := range list {
		switch in.State {
		case InstanceHealthy:
			healthy++
		case InstanceUnobservable:
			unobservable++
			if !slices.Contains(blindNodes, in.Node) {
				blindNodes = append(blindNodes, in.Node)
			}
		}
	}

	if len(list) > 0 && unobservable == len(list) {
		return StatusSuspected, "모든 인스턴스 관측 불가 (" + strings.Join(blindNodes, ", ") + ")"
	}
	if warning != nil {
		return StatusWarn, warning.Evidence.Note
	}
	for _, in := range list {
		if netDegraded[in.Node] {
			return StatusWarn, in.Node + " 네트워크 저하"
		}
	}
	if unobservable > 0 {
		return StatusWarn, "일부 인스턴스 관측 불가 (" + strings.Join(blindNodes, ", ") + ")"
	}
	if healthy > 0 {
		return StatusUp, ""
	}
	return StatusUnknown, "판정할 샘플 부족"
}

// nodeStatus는 노드 상태와 이유를 정한다. UNREACHABLE, SUSPECTED, WARN, UP 순이다.
func (e *Engine) nodeStatus(name string) (string, string) {
	target := "node:" + name
	if inc := e.book.find(RuleNodeUnreachable, target); inc != nil {
		if inc.Severity == Critical {
			return StatusUnreachable, inc.Evidence.Note
		}
		return StatusSuspected, inc.Evidence.Note
	}
	for _, rule := range []string{RuleCPUHigh, RuleMemoryHigh, RuleNodeNetwork} {
		if inc := e.book.find(rule, target); inc != nil {
			return StatusWarn, inc.Title
		}
	}
	return StatusUp, ""
}

// serviceName은 <namespace>/<service>에서 서비스 이름만 꺼낸다.
func serviceName(id string) string {
	_, name, _ := strings.Cut(id, "/")
	return name
}
