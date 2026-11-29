package detect

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// mark는 샘플 하나가 규칙 조건에 대해 어떤지를 나타낸다.
type mark int

const (
	skip mark = iota // 값이 없어 위반으로도 정상으로도 세지 않음
	good             // 정상
	bad              // 위반
)

// point는 규칙 하나로 평가한 샘플 하나다. 근거(Evidence)의 샘플로도 쓴다.
type point struct {
	At     time.Time
	Target string   // Pod, 노드, 경로
	Value  *float64 // 측정값 (ms, %)
	Result string   // 결과 분류 (ok, timeout 등)
	Mark   mark
}

// verdict는 대상 하나의 판정 결과다.
type verdict int

const (
	verdictKeep    verdict = iota // 위반·정상이 섞였거나 샘플이 부족: 아무것도 바꾸지 않음
	verdictFire                   // 최근 N개가 모두 위반: 발생
	verdictRecover                // 최근 M개가 모두 정상: 복구
	verdictStale                  // 값이 있는 최근 샘플이 없거나 오래됨: 관측 불가, 판정 보류
)

// judgment는 judge의 결과다.
type judgment struct {
	Verdict verdict
	Start   time.Time // 발생일 때: 연속 위반이 시작된 샘플의 관측 시각
	LastBad time.Time // 발생일 때: 마지막 위반 샘플의 관측 시각
	Recent  []point   // 발생·복구일 때: 판정에 쓴 최근 N개 또는 M개
	Last    mark      // 보류가 아니면: 값이 있는 마지막 샘플의 표시 (위반이 이어지는 중인지 볼 때 쓴다)
}

// judge는 관측 시각 순서의 점 목록에서 최근 N개·M개 연속 여부로 발생·복구·유지를 정한다.
// 연속 횟수를 따로 보관하지 않고 매 판정마다 데이터에서 다시 센다.
func judge(points []point, now time.Time, n, m int, staleAfter time.Duration) judgment {
	// 값이 없는 샘플은 누락을 0이나 정상으로 보지 않기 위해 건너뛴다.
	var valued []point
	for _, p := range points {
		if p.Mark != skip {
			valued = append(valued, p)
		}
	}
	if len(valued) == 0 {
		return judgment{Verdict: verdictStale}
	}
	last := len(valued) - 1
	if now.Sub(valued[last].At) > staleAfter {
		return judgment{Verdict: verdictStale}
	}

	// 끝에서부터 같은 표시가 몇 개 이어지는지 센다.
	run := 0
	for i := last; i >= 0 && valued[i].Mark == valued[last].Mark; i-- {
		run++
	}
	j := judgment{Verdict: verdictKeep, Last: valued[last].Mark}
	switch {
	case valued[last].Mark == bad && run >= n:
		j.Verdict = verdictFire
		j.Start = valued[last-run+1].At
		j.LastBad = valued[last].At
		j.Recent = valued[len(valued)-n:]
	case valued[last].Mark == good && run >= m:
		j.Verdict = verdictRecover
		j.Recent = valued[len(valued)-m:]
	}
	return j
}

// overPoint는 값이 기준 이상이면 위반, 미만이면 정상, 값이 없으면 건너뛰는 점을 만든다.
func overPoint(at time.Time, target string, v *float64, limit float64) point {
	p := point{At: at, Target: target, Value: v, Mark: skip}
	if v != nil {
		p.Mark = good
		if *v >= limit {
			p.Mark = bad
		}
	}
	return p
}

// evidenceOf는 판정에 쓴 점을 근거 샘플로 바꾼다.
func evidenceOf(points []point) []EvidenceSample {
	var out []EvidenceSample
	for _, p := range points {
		out = append(out, EvidenceSample{ObservedAt: p.At, Target: p.Target, Value: p.Value, Result: p.Result})
	}
	return out
}

// --- 4.1 리소스 과부하: 노드 ---

// checkNodeResources는 노드 CPU·메모리 사용률 규칙을 평가한다.
func (e *Engine) checkNodeResources(s samples, now time.Time) {
	for _, node := range sortedKeys(e.nodes) {
		var cpu, mem []point
		for _, ns := range s.nodes[node] {
			cpu = append(cpu, overPoint(ns.At, node, ns.CPU, e.cfg.NodeCPUHighPercent))
			mem = append(mem, overPoint(ns.At, node, ns.Memory, e.cfg.NodeMemoryHighPercent))
		}
		e.checkNodeMetric(node, RuleCPUHigh, "node_cpu_percent", "CPU", e.cfg.NodeCPUHighPercent, cpu, now)
		e.checkNodeMetric(node, RuleMemoryHigh, "node_memory_percent", "메모리", e.cfg.NodeMemoryHighPercent, mem, now)
	}
}

func (e *Engine) checkNodeMetric(node, rule, metric, label string, limit float64, points []point, now time.Time) {
	target := "node:" + node
	j := e.judge(points, now)
	ev := Evidence{Source: "procfs", Metric: metric, Threshold: &limit, Samples: evidenceOf(j.Recent)}
	switch j.Verdict {
	case verdictFire:
		ev.Required = e.cfg.FireCount
		ev.Note = fmt.Sprintf("%s 사용률 %d회 연속 %g%% 이상", label, e.cfg.FireCount, limit)
		e.book.fire(Finding{
			Rule: rule, Target: target, Severity: Warning, Title: node + " " + label + " 과부하",
			StartedAt: j.Start, LastViolationAt: j.LastBad, Affected: []string{target}, Evidence: ev,
		}, now)
	case verdictRecover:
		ev.Required = e.cfg.RecoverCount
		ev.Note = fmt.Sprintf("%s 사용률 %d회 연속 %g%% 미만", label, e.cfg.RecoverCount, limit)
		e.book.resolve(rule, target, ev, now)
	}
}

// --- 서비스 인스턴스 ---

// 인스턴스 상태
const (
	InstanceHealthy      = "healthy"      // 최근 M개 헬스체크가 모두 정상
	InstanceFailing      = "failing"      // 최근 N개 헬스체크가 모두 실패
	InstancePending      = "pending"      // 정상·실패가 섞였거나 샘플이 부족 (새 Pod 등)
	InstanceUnobservable = "unobservable" // Heartbeat가 끊긴 노드에 있거나 최근 샘플이 오래됨
)

// instance는 서비스 인스턴스(Pod) 하나의 이번 판정 결과다.
type instance struct {
	Pod, Node string
	State     string
	Last      podSample // 헬스체크 결과가 있는 가장 최근 샘플. 관측 불가이면 비어 있다
	avail     judgment  // 4.2 헬스체크 결과
	cpu       judgment  // 4.1 Pod CPU 사용률(limit 대비)
	latency   judgment  // 4.3 헬스체크 지연
}

// instances는 서비스별 인스턴스 목록을 만든다.
// 인스턴스는 각 노드의 마지막 보고에 있던 Pod다. 살아 있는 노드의 이전 보고에만 있던 Pod는 이미 사라진 것으로 본다.
func (e *Engine) instances(s samples, down map[string]bool, now time.Time) map[string][]instance {
	out := map[string][]instance{}
	for _, node := range sortedKeys(e.nodes) {
		n := e.nodes[node]
		// Heartbeat가 끊겼거나 보고가 오래된 노드의 Pod는 지금 상태를 알 수 없다.
		blind := down[node] || now.Sub(n.LastReport) > e.cfg.StaleAfter
		for _, ref := range n.Pods {
			in := instance{Pod: ref.Pod, Node: node, State: InstanceUnobservable}
			if !blind {
				var avail, cpu, lat []point
				for _, ps := range s.pods[ref.Pod] {
					if ps.Node != node {
						continue
					}
					avail = append(avail, availPoint(ps))
					cpu = append(cpu, overPoint(ps.At, ps.Pod, ps.CPUPercent, e.cfg.PodCPUHighPercent))
					lat = append(lat, latencyPoint(ps, e.cfg.ProbeLatencyHighMs))
					if ps.Result != "" {
						in.Last = ps
					}
				}
				in.avail, in.cpu, in.latency = e.judge(avail, now), e.judge(cpu, now), e.judge(lat, now)
				switch in.avail.Verdict {
				case verdictFire:
					in.State = InstanceFailing
				case verdictRecover:
					in.State = InstanceHealthy
				case verdictKeep:
					in.State = InstancePending
				}
			}
			out[ref.Service] = append(out[ref.Service], in)
		}
	}
	return out
}

// availPoint는 헬스체크 결과로 인스턴스 샘플을 정상·실패로 나눈다(4.2절).
func availPoint(ps podSample) point {
	p := point{At: ps.At, Target: ps.Pod, Result: ps.Result, Mark: skip}
	switch ps.Result {
	case "ok":
		p.Mark = good
	case "timeout", "refused", "http_error", "grpc_not_serving", "error":
		p.Mark = bad
	case "not_applicable":
		// 헬스체크를 하지 않은 Pod는 Kubernetes가 알려 준 phase와 ready로 정한다.
		p.Mark = bad
		if ps.Phase == "Running" && ps.Ready {
			p.Mark = good
		}
	}
	return p
}

// latencyPoint는 결과가 ok인 헬스체크의 지연만 쓴다. 실패한 헬스체크는 지연 값이 없으므로 건너뛴다.
func latencyPoint(ps podSample, limit float64) point {
	if ps.Result != "ok" {
		return point{At: ps.At, Target: ps.Pod, Mark: skip}
	}
	return overPoint(ps.At, ps.Pod, ps.Latency, limit)
}

// --- 서비스 규칙 ---

// checkServices는 알려진 서비스마다 서비스 규칙을 평가한다.
func (e *Engine) checkServices(insts map[string][]instance, now time.Time) {
	for _, id := range sortedKeys(e.services) {
		list := insts[id]
		e.checkAvailability(id, list, now)
		e.checkPerInstance(id, list, instanceRule{
			rule: RuleCPUHigh, source: "cgroup", metric: "pod_cpu_limit_percent", limit: e.cfg.PodCPUHighPercent,
			label: "Pod CPU 사용률(limit 대비)", unit: "%", title: "CPU 과부하",
			pick: func(in instance) judgment { return in.cpu },
		}, now)
		e.checkPerInstance(id, list, instanceRule{
			rule: RuleLatencyHigh, source: "agent_probe", metric: "probe_latency_ms", limit: e.cfg.ProbeLatencyHighMs,
			label: "헬스체크 지연", unit: "ms", title: "응답 지연",
			pick: func(in instance) judgment { return in.latency },
		}, now)
	}
}

// --- 4.2 서비스 중단과 통신 실패 ---

// checkAvailability는 service_unavailable 규칙을 평가한다.
func (e *Engine) checkAvailability(id string, list []instance, now time.Time) {
	target := "service:" + id
	svc := e.services[id]
	var failing, healthy []instance
	for _, in := range list {
		switch in.State {
		case InstanceFailing:
			failing = append(failing, in)
		case InstanceHealthy:
			healthy = append(healthy, in)
		}
	}

	switch {
	case len(list) == 0:
		// 인스턴스 없음. 관측 불가 노드에 남은 인스턴스가 있었다면 unobservable 인스턴스로 목록에 들어 있다.
		if now.Sub(svc.LastSeen) > e.cfg.StaleAfter {
			e.book.fire(Finding{
				Rule: RuleServiceUnavailable, Target: target, Severity: Critical,
				Title:     svc.Name + " 실행 중인 인스턴스 없음",
				StartedAt: svc.LastSeen, LastViolationAt: now, Affected: []string{target},
				Evidence: Evidence{
					Source: "kubernetes_api", Metric: "instances",
					Note: "실행 중인 인스턴스 없음 (마지막 관측 " + svc.LastSeen.Format(time.RFC3339) + ")",
				},
			}, now)
		}
	case len(failing) == len(list):
		e.book.fire(e.unavailableFinding(id, failing, len(list), Critical), now)
	case len(failing) > 0 && len(healthy) > 0:
		e.book.fire(e.unavailableFinding(id, failing, len(list), Warning), now)
	case len(failing) == 0 && len(healthy) > 0:
		var recent []point
		for _, in := range healthy {
			recent = append(recent, in.avail.Recent...)
		}
		e.book.resolve(RuleServiceUnavailable, target, Evidence{
			Source: "agent_probe", Metric: "probe_result", Required: e.cfg.RecoverCount,
			Note:    fmt.Sprintf("healthy 인스턴스 %d개, failing 없음", len(healthy)),
			Samples: evidenceOf(recent),
		}, now)
	}
	// 그 밖(failing과 pending·관측 불가 인스턴스만 있음)은 판정할 근거가 부족하므로 바꾸지 않는다.
}

// unavailableFinding은 failing 인스턴스로 장애 내용을 만든다. 원인은 첫 failing 인스턴스의 최신 샘플로 정한다.
func (e *Engine) unavailableFinding(id string, failing []instance, total int, severity string) Finding {
	target := "service:" + id
	first := failing[0]
	cause := failureCause(first.Last)
	title := e.services[id].Name + " " + cause
	if severity == Warning {
		title = e.services[id].Name + " 일부 인스턴스 " + cause
	}

	ev := Evidence{Source: "agent_probe", Metric: "probe_result", Required: e.cfg.FireCount}
	result := strings.ToUpper(first.Last.Result)
	if first.Last.Result == "not_applicable" {
		// 헬스체크를 하지 않은 Pod는 Kubernetes가 알려 준 phase와 ready로 판정했다.
		ev.Source = "kubernetes_api"
		result = "phase=" + first.Last.Phase
	}
	ev.Note = fmt.Sprintf("%s: %s %d회 연속, ready=%t → %s (실패 인스턴스 %d/%d)",
		first.Pod, result, e.cfg.FireCount, first.Last.Ready, cause, len(failing), total)

	f := Finding{Rule: RuleServiceUnavailable, Target: target, Severity: severity, Title: title, Affected: []string{target}}
	for _, in := range failing {
		if f.StartedAt.IsZero() || in.avail.Start.Before(f.StartedAt) {
			f.StartedAt = in.avail.Start
		}
		if in.avail.LastBad.After(f.LastViolationAt) {
			f.LastViolationAt = in.avail.LastBad
		}
		ev.Samples = append(ev.Samples, evidenceOf(in.avail.Recent)...)
		if !slices.Contains(f.Affected, "node:"+in.Node) {
			f.Affected = append(f.Affected, "node:"+in.Node)
		}
	}
	f.Evidence = ev
	return f
}

// failureCause는 실패 샘플의 결과와 ready 값으로 원인을 나눈다.
func failureCause(ps podSample) string {
	switch {
	case ps.Result == "timeout" && ps.Ready:
		// kubelet은 준비 상태로 보지만 Agent는 Pod 네트워크로 응답을 받지 못했다. 네트워크 차단을 의심한다.
		return "통신 실패"
	case ps.Result == "timeout":
		// kubelet의 readiness 확인도 실패했다. 프로세스 정지나 과부하로 본다.
		return "서비스 중단 (응답 없음)"
	default:
		// refused, grpc_not_serving, http_error, error, 실행 중이 아니거나 준비되지 않은 Pod
		return "서비스 중단"
	}
}

// instanceRule은 인스턴스마다 판정해 서비스 장애로 묶는 규칙(Pod CPU, 응답 지연)의 정의다.
type instanceRule struct {
	rule, source, metric string
	limit                float64
	label, unit, title   string // 근거 문장과 제목에 쓰는 말
	pick                 func(instance) judgment
}

// checkPerInstance는 인스턴스 중 하나라도 발생이면 서비스 장애를 열고, 판정할 수 있는 모든 인스턴스가 복구이면 닫는다.
// Pod 단위로 열지 않는 이유: Pod가 다시 만들어지면 이름이 바뀌어 옛 Pod의 장애를 닫을 근거가 사라진다.
func (e *Engine) checkPerInstance(id string, list []instance, r instanceRule, now time.Time) {
	target := "service:" + id
	var fired []instance
	var recovered []point
	undecided := 0
	for _, in := range list {
		if in.State == InstanceUnobservable {
			continue
		}
		j := r.pick(in)
		switch j.Verdict {
		case verdictFire:
			fired = append(fired, in)
		case verdictRecover:
			recovered = append(recovered, j.Recent...)
		case verdictKeep:
			undecided++
		}
	}

	limit := r.limit
	ev := Evidence{Source: r.source, Metric: r.metric, Threshold: &limit}
	switch {
	case len(fired) > 0:
		f := Finding{Rule: r.rule, Target: target, Severity: Warning, Title: e.services[id].Name + " " + r.title, Affected: []string{target}}
		var pods []string
		for _, in := range fired {
			j := r.pick(in)
			if f.StartedAt.IsZero() || j.Start.Before(f.StartedAt) {
				f.StartedAt = j.Start
			}
			if j.LastBad.After(f.LastViolationAt) {
				f.LastViolationAt = j.LastBad
			}
			ev.Samples = append(ev.Samples, evidenceOf(j.Recent)...)
			pods = append(pods, in.Pod+"("+in.Node+")")
			if !slices.Contains(f.Affected, "node:"+in.Node) {
				f.Affected = append(f.Affected, "node:"+in.Node)
			}
		}
		ev.Required = e.cfg.FireCount
		ev.Note = fmt.Sprintf("%s: %s %d회 연속 %g%s 이상", strings.Join(pods, ", "), r.label, e.cfg.FireCount, limit, r.unit)
		f.Evidence = ev
		e.book.fire(f, now)
	case undecided == 0 && len(recovered) > 0:
		ev.Required = e.cfg.RecoverCount
		ev.Note = fmt.Sprintf("모든 인스턴스: %s %d회 연속 %g%s 미만", r.label, e.cfg.RecoverCount, limit, r.unit)
		ev.Samples = evidenceOf(recovered)
		e.book.resolve(r.rule, target, ev, now)
	}
}

// --- 4.5 노드 연락 두절 ---

// checkNodeUnreachable은 Heartbeat가 STALE_AFTER 넘게 끊긴 노드에 장애를 열고, 다시 오면 닫는다.
// 샘플 개수가 아니라 시간으로 판정한다. Heartbeat가 끊기면 셀 샘플 자체가 없기 때문이다.
func (e *Engine) checkNodeUnreachable(s samples, down map[string]bool, now time.Time) {
	limit := e.cfg.StaleAfter.Seconds()
	for _, name := range sortedKeys(e.nodes) {
		n := e.nodes[name]
		target := "node:" + name
		age := now.Sub(n.LastHeartbeat).Seconds()
		var evSamples []EvidenceSample
		if !n.LastHeartbeat.IsZero() {
			evSamples = append(evSamples, EvidenceSample{ObservedAt: n.LastHeartbeat, Target: name, Value: &age})
		}

		if !down[name] {
			note := "Heartbeat 수신 재개"
			if n.Restarted {
				note += ", Agent 재시작 (started_at " + n.StartedAt.Format(time.RFC3339) + ")"
			}
			e.book.resolve(RuleNodeUnreachable, target, Evidence{
				Source: "heartbeat", Metric: "heartbeat_age_seconds", Threshold: &limit, Note: note, Samples: evSamples,
			}, now)
			n.Restarted = false
			continue
		}

		// 관측이 돌아온 직후에는 Agent가 아직 다시 연결하는 중일 수 있으므로 새로 열지 않는다.
		// 이미 열린 장애는 아래에서 그대로 이어 간다.
		if e.book.find(RuleNodeUnreachable, target) == nil && now.Sub(e.resumedAt) <= e.cfg.StaleAfter {
			continue
		}

		// 다른 노드의 Agent가 이 노드로 측정한 최근 TCP 결과로 원인을 나눈다.
		measured, reached := 0, 0
		for _, from := range sortedKeys(e.nodes) {
			list := s.paths[pathKey(from, name)]
			if from == name || down[from] || len(list) == 0 {
				continue
			}
			last := list[len(list)-1]
			if now.Sub(last.At) > e.cfg.StaleAfter {
				continue
			}
			measured++
			if last.Result == "ok" || last.Result == "refused" {
				reached++
			}
			evSamples = append(evSamples, EvidenceSample{
				ObservedAt: last.At, Target: "path:" + pathKey(from, name), Value: last.Latency, Result: last.Result,
			})
		}
		severity, label := Warning, StatusSuspected
		var why string
		switch {
		case measured == 0:
			why = "다른 노드의 측정 없음, 판단 근거 부족"
		case reached > 0:
			// 노드에는 닿는다: Agent가 멈췄거나(refused) Collector로 보내지 못한다(ok).
			why = "다른 노드에서 닿음, Agent 정지 또는 Collector 전송 실패 의심"
		default:
			severity, label = Critical, StatusUnreachable
			why = "다른 노드에서도 닿지 않음 (timeout·error)"
		}

		started := n.LastHeartbeat
		heard := fmt.Sprintf("마지막 Heartbeat %.0f초 전 (기준 %.0f초)", age, limit)
		if started.IsZero() {
			started, heard = n.LastReport, "Heartbeat 수신 기록 없음"
		}
		e.book.fire(Finding{
			Rule: RuleNodeUnreachable, Target: target, Severity: severity,
			Title: name + " 연락 두절 (" + label + ")",
			// started_at은 마지막 Heartbeat 수신 시각, last_violation_at은 끊김을 확인한 마지막 판정 시각이다.
			StartedAt: started, LastViolationAt: now,
			Affected: e.nodeAffected(name),
			Evidence: Evidence{
				Source: "heartbeat", Metric: "heartbeat_age_seconds", Threshold: &limit,
				Note: heard + ", " + why, Samples: evSamples,
			},
		}, now)
	}
}

// --- 4.4 노드 사이 통신 ---

// pathPoint는 노드 사이 측정 1건을 위반·정상으로 나눈다.
func pathPoint(ps pathSample, limit float64) point {
	p := point{At: ps.At, Target: "path:" + pathKey(ps.From, ps.To), Value: ps.Latency, Result: ps.Result, Mark: skip}
	switch ps.Result {
	case "timeout", "error":
		p.Mark = bad
	case "ok":
		if ps.Latency != nil {
			p.Mark = good
			if *ps.Latency >= limit {
				p.Mark = bad
			}
		}
	}
	// refused는 노드에는 닿았지만 상대 Agent가 없다는 뜻이므로 세지 않는다.
	return p
}

// judgedPath는 경로 하나의 이번 판정 결과다.
type judgedPath struct {
	from, to string
	j        judgment
}

// checkNodeNetwork는 경로마다 판정한 뒤, 원인 하나에 장애가 여러 개 생기지 않도록 다음 순서로 묶는다.
//  1. 연락 두절 노드와 오가는 경로는 따로 열지 않는다.
//  2. 노드 X로 들어오는 경로가 측정한 출발 노드 모두(2개 이상)에서 발생이면 노드 X에 장애 하나를 연다.
//  3. 앞에서 묶이지 않은 위반 경로는 경로마다 연다. 단, 양 끝 노드 중 하나가 노드 문제로 번지는 중이면 이번에는 열지 않는다.
func (e *Engine) checkNodeNetwork(s samples, down map[string]bool, now time.Time) {
	limit := e.cfg.NodeRTTHighMs
	var paths []judgedPath
	for _, key := range sortedKeys(s.paths) {
		list := s.paths[key]
		from, to := list[0].From, list[0].To
		if down[from] || down[to] {
			continue
		}
		var points []point
		for _, ps := range list {
			points = append(points, pathPoint(ps, limit))
		}
		j := e.judge(points, now)
		// 위반이 시작된 뒤로 대상 노드의 Heartbeat가 한 번도 오지 않았으면 노드가 멈췄을 수 있다.
		// 측정값 규칙(10~20초)이 Heartbeat 규칙(15~25초)보다 먼저 판정되므로, 여기서 열지 않고 4.5절의 판정을 기다린다.
		if j.Verdict == verdictFire && e.nodes[to] != nil && e.nodes[to].LastHeartbeat.Before(j.Start) {
			j = judgment{Verdict: verdictKeep}
		}
		paths = append(paths, judgedPath{from: from, to: to, j: j})
	}

	// forming은 노드 문제로 번지는 중인 노드다. 들어오는 경로(2개 이상)의 마지막 샘플이 모두 위반이지만
	// 아직 모두 N회에 이르지는 않았다. 경로마다 측정 시각이 달라 위반 횟수가 한 주기씩 어긋날 수 있으므로,
	// 먼저 N회에 이른 경로의 장애를 따로 열지 않고 노드 장애로 묶일 때까지 기다린다. 기다림은 최대 N-1주기다.
	forming := map[string]bool{}
	for _, x := range sortedKeys(e.nodes) {
		if down[x] {
			continue
		}
		target := "node:" + x
		var incoming, touching []judgedPath // 판정 보류(stale) 경로는 뺀다
		fired, lastBad := 0, 0
		for _, p := range paths {
			if p.j.Verdict == verdictStale || (p.to != x && p.from != x) {
				continue
			}
			touching = append(touching, p)
			if p.to == x {
				incoming = append(incoming, p)
				if p.j.Verdict == verdictFire {
					fired++
				}
				if p.j.Last == bad {
					lastBad++
				}
			}
		}
		if len(incoming) >= 2 && lastBad == len(incoming) && fired < len(incoming) {
			forming[x] = true
		}

		if len(incoming) >= 2 && fired == len(incoming) {
			// 노드 X에서 나가는 경로의 위반도 이 장애에 묶는다.
			f := Finding{Rule: RuleNodeNetwork, Target: target, Severity: Warning, Title: x + " 네트워크 저하", Affected: e.nodeAffected(x)}
			ev := Evidence{Source: "node_probe", Metric: "tcp_latency_ms", Threshold: &limit, Required: e.cfg.FireCount}
			for _, p := range touching {
				if p.j.Verdict != verdictFire {
					continue
				}
				if f.StartedAt.IsZero() || p.j.Start.Before(f.StartedAt) {
					f.StartedAt = p.j.Start
				}
				if p.j.LastBad.After(f.LastViolationAt) {
					f.LastViolationAt = p.j.LastBad
				}
				ev.Samples = append(ev.Samples, evidenceOf(p.j.Recent)...)
			}
			ev.Note = fmt.Sprintf("%s로 들어오는 경로 %d개 모두 %d회 연속 위반 (TCP timeout·error 또는 연결 시간 %gms 이상)",
				x, len(incoming), e.cfg.FireCount, limit)
			f.Evidence = ev
			e.book.fire(f, now)
			continue
		}

		// 이 노드와 오가는 경로가 모두 복구이면 닫는다.
		recovered := len(touching) > 0
		var recent []point
		for _, p := range touching {
			if p.j.Verdict != verdictRecover {
				recovered = false
			}
			recent = append(recent, p.j.Recent...)
		}
		if recovered {
			e.book.resolve(RuleNodeNetwork, target, Evidence{
				Source: "node_probe", Metric: "tcp_latency_ms", Threshold: &limit, Required: e.cfg.RecoverCount,
				Note:    fmt.Sprintf("%s와 오가는 경로 %d개 모두 %d회 연속 정상", x, len(touching), e.cfg.RecoverCount),
				Samples: evidenceOf(recent),
			}, now)
		}
	}

	for _, p := range paths {
		target := "path:" + pathKey(p.from, p.to)
		ev := Evidence{Source: "node_probe", Metric: "tcp_latency_ms", Threshold: &limit}
		switch p.j.Verdict {
		case verdictFire:
			// 양 끝 노드 중 하나에 노드 네트워크 장애가 열려 있으면 그 장애에 묶인다.
			if e.book.find(RuleNodeNetwork, "node:"+p.from) != nil || e.book.find(RuleNodeNetwork, "node:"+p.to) != nil {
				continue
			}
			// 양 끝 노드 중 하나가 노드 문제로 번지는 중이면 다음 판정을 기다린다.
			if forming[p.from] || forming[p.to] {
				continue
			}
			ev.Required = e.cfg.FireCount
			ev.Note = fmt.Sprintf("%d회 연속 위반 (TCP timeout·error 또는 연결 시간 %gms 이상)", e.cfg.FireCount, limit)
			ev.Samples = evidenceOf(p.j.Recent)
			e.book.fire(Finding{
				Rule: RuleNodeNetwork, Target: target, Severity: Warning, Title: p.from + " → " + p.to + " 통신 저하",
				StartedAt: p.j.Start, LastViolationAt: p.j.LastBad,
				Affected: []string{"node:" + p.from, "node:" + p.to}, Evidence: ev,
			}, now)
		case verdictRecover:
			ev.Required = e.cfg.RecoverCount
			ev.Note = fmt.Sprintf("%d회 연속 정상", e.cfg.RecoverCount)
			ev.Samples = evidenceOf(p.j.Recent)
			e.book.resolve(RuleNodeNetwork, target, ev, now)
		}
	}
}
