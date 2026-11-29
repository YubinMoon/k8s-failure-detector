package detect

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// Engine은 판정 주기마다 Collector를 조회해 판정하고, 마지막 결과를 보관한다.
type Engine struct {
	cfg    config.DetectorConfig
	client detpb.CollectorClient
	now    func() time.Time

	// 판정 주기 사이에 들고 있는 것. 판정 루프 고루틴 하나에서만 읽고 쓴다.
	book        *book                     // 열린 장애와 최근 닫힌 장애
	nodes       map[string]*nodeMemory    // 알려진 노드: Heartbeat나 보고를 한 번이라도 받은 노드
	services    map[string]*serviceMemory // 알려진 서비스: 보고에 한 번이라도 나온 서비스
	lastSuccess time.Time                 // 마지막으로 판정을 마친 시각

	// resumedAt은 관측이 끊겼다가(Collector 조회 실패, 모든 Heartbeat 끊김) 돌아온 시각이다.
	// 끊긴 동안에는 Collector가 Heartbeat를 받지 못했고, 돌아온 뒤 Agent가 다시 연결하기까지 노드마다 몇 초씩 차이가 난다.
	// 그래서 이 시각부터 STALE_AFTER 동안은 연락 두절 장애를 새로 열지 않는다(checkNodeUnreachable).
	resumedAt time.Time
	lost      bool // 직전 판정이 관측 실패였음

	// 마지막 판정 결과. 판정 루프가 통째로 바꾸고 GetState가 읽는다.
	// 한 번 만든 결과는 고치지 않으므로 잠금은 바꾸고 읽는 순간에만 잡는다.
	mu    sync.Mutex
	state State
}

// nodeMemory는 노드 하나에 대해 주기 사이에 기억하는 값이다.
type nodeMemory struct {
	LastHeartbeat time.Time // 마지막 Heartbeat 수신 시각 (Collector 시계). LOOKBACK보다 오래 끊겨도 기억한다
	StartedAt     time.Time // 마지막 Heartbeat의 Agent 시작 시각
	Restarted     bool      // 직전 판정 이후 Agent 시작 시각이 바뀜 (연락 두절 복구 근거에 적는다)
	LastReport    time.Time // 마지막 보고의 관측 시각 (노드 시계)
	Pods          []podRef  // 마지막 보고에 있던 Pod. Heartbeat가 끊긴 노드의 인스턴스를 찾는 데 쓴다
}

// serviceMemory는 서비스 하나에 대해 기억하는 값이다.
type serviceMemory struct {
	Name     string    // 화면용 서비스 이름 (namespace 제외)
	LastSeen time.Time // 마지막으로 보고에 나온 관측 시각
}

// NewEngine은 판정 엔진을 만든다. now가 nil이면 time.Now를 쓴다.
func NewEngine(cfg config.DetectorConfig, client detpb.CollectorClient, now func() time.Time) *Engine {
	if now == nil {
		now = time.Now
	}
	e := &Engine{
		cfg: cfg, client: client, now: now,
		book:     newBook(cfg.IncidentHistory),
		nodes:    map[string]*nodeMemory{},
		services: map[string]*serviceMemory{},
	}
	// 판정 전에도 기준값은 알 수 있으므로 처음 결과에 넣어 둔다.
	// 조회 실패 주기의 결과는 이전 결과를 복사하므로 기준값이 그대로 남는다.
	e.state = State{Observation: Observation{Message: "아직 판정하지 않음"}, Thresholds: e.thresholds()}
	return e
}

// thresholds는 설정에서 메트릭 규칙의 기준값을 꺼낸다.
func (e *Engine) thresholds() Thresholds {
	return Thresholds{
		NodeCPUPercent:     e.cfg.NodeCPUHighPercent,
		NodeMemoryPercent:  e.cfg.NodeMemoryHighPercent,
		PodCPULimitPercent: e.cfg.PodCPUHighPercent,
		ProbeLatencyMs:     e.cfg.ProbeLatencyHighMs,
	}
}

// State는 마지막 판정 결과를 돌려준다. 여러 고루틴에서 불러도 된다.
func (e *Engine) State() State {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state
}

// Step은 판정 한 주기를 실행하고 결과를 바꾼다.
// 종료 신호로 조회가 취소되어 관측 실패로 보이지 않도록 제한 시간만 건다.
func (e *Engine) Step() {
	now := e.now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), e.cfg.QueryTimeout)
	defer cancel()
	// to를 비워 from 이후 전체를 읽는다.
	resp, err := e.client.Query(ctx, &detpb.QueryRequest{From: timestamppb.New(now.Add(-e.cfg.Lookback))})

	if err != nil {
		// 관측 실패: 상태와 장애를 바꾸지 않고 관측 상태만 실패로 바꾼다.
		slog.Warn("collector query failed", "err", err)
		e.lost = true
		e.setState(e.unobserved("Collector 조회 실패: "+err.Error(), now))
		return
	}
	e.evaluate(resp, now)
}

// setState는 마지막 판정 결과를 통째로 바꾼다.
func (e *Engine) setState(st State) {
	e.mu.Lock()
	e.state = st
	e.mu.Unlock()
}

// evaluate는 조회 응답 하나로 판정 한 주기를 실행하고, 새 결과를 보관한 뒤 돌려준다.
func (e *Engine) evaluate(resp *detpb.QueryResponse, now time.Time) State {
	s := buildSamples(resp, e.cfg.TargetNamespaces)
	e.remember(s)

	// Heartbeat로 노드 연락 상태를 먼저 정한다. 연락이 끊긴 노드의 Pod는 이후 단계에서 관측 불가로 다룬다.
	down := map[string]bool{}
	for name, n := range e.nodes {
		if now.Sub(n.LastHeartbeat) > e.cfg.StaleAfter {
			down[name] = true
		}
	}
	if len(down) > 0 && len(down) == len(e.nodes) {
		// 전체 두절: 노드 장애가 아니라 Collector나 Detection Engine 쪽 관측 문제로 본다.
		// 노드 장애를 열지 않고, 열린 장애와 상태도 그대로 둔다.
		e.lost = true
		st := e.unobserved("모든 Agent의 Heartbeat 수신 중단", now)
		e.setState(st)
		return st
	}
	if e.lost {
		// 관측이 이번 판정에서 돌아왔다.
		e.lost = false
		e.resumedAt = now
	}

	e.checkNodeUnreachable(s, down, now)
	e.checkNodeResources(s, now)
	insts := e.instances(s, down, now)
	e.checkServices(insts, now)
	e.checkNodeNetwork(s, down, now)

	e.lastSuccess = now
	st := e.buildState(insts, now)
	e.setState(st)
	return st
}

// unobserved는 판정하지 못한 주기의 결과다. 마지막 결과를 그대로 두고 관측 상태만 바꾼다.
// 이전 결과의 목록은 고치지 않으므로 그대로 함께 써도 된다.
func (e *Engine) unobserved(message string, now time.Time) State {
	st := e.State()
	st.GeneratedAt = now
	st.Observation = Observation{OK: false, LastSuccessAt: e.lastSuccess, Message: message}
	return st
}

// remember는 이번 조회에서 본 노드·서비스와 노드별 마지막 Heartbeat·보고를 기억한다.
func (e *Engine) remember(s samples) {
	node := func(name string) *nodeMemory {
		n := e.nodes[name]
		if n == nil {
			n = &nodeMemory{}
			e.nodes[name] = n
		}
		return n
	}
	for name, last := range s.lastReport {
		n := node(name)
		if last.After(n.LastReport) {
			n.LastReport = last
			n.Pods = s.lastPods[name]
		}
	}
	for name, hb := range s.heartbeats {
		n := node(name)
		if hb.ReceivedAt.After(n.LastHeartbeat) {
			// Agent가 다시 시작하면 started_at이 바뀐다.
			if !n.StartedAt.IsZero() && !hb.StartedAt.Equal(n.StartedAt) {
				n.Restarted = true
			}
			n.LastHeartbeat = hb.ReceivedAt
			n.StartedAt = hb.StartedAt
		}
	}
	for _, list := range s.pods {
		for _, ps := range list {
			svc := e.services[ps.Service]
			if svc == nil {
				svc = &serviceMemory{Name: serviceName(ps.Service)}
				e.services[ps.Service] = svc
			}
			if ps.At.After(svc.LastSeen) {
				svc.LastSeen = ps.At
			}
		}
	}
}

// nodeAffected는 노드와, 그 노드의 마지막 보고에 인스턴스가 있던 서비스를 영향 대상 표기로 돌려준다.
func (e *Engine) nodeAffected(node string) []string {
	out := []string{"node:" + node}
	for _, ref := range e.nodes[node].Pods {
		if t := "service:" + ref.Service; !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// judge는 설정의 N, M, STALE_AFTER로 judge를 부른다.
func (e *Engine) judge(points []point, now time.Time) judgment {
	return judge(points, now, e.cfg.FireCount, e.cfg.RecoverCount, e.cfg.StaleAfter)
}

// sortedKeys는 map의 키를 정렬해 돌려준다. 판정 순서(장애 번호)를 항상 같게 하기 위해 쓴다.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
