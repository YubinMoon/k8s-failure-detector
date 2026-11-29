package detect

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// fakeCollector는 정해 둔 응답이나 오류를 돌려주는 Collector 클라이언트다.
type fakeCollector struct {
	resp     *detpb.QueryResponse
	err      error
	req      *detpb.QueryRequest
	deadline time.Duration // 호출 시점에 남은 제한 시간
}

func (c *fakeCollector) Query(ctx context.Context, req *detpb.QueryRequest, _ ...grpc.CallOption) (*detpb.QueryResponse, error) {
	c.req = req
	if d, ok := ctx.Deadline(); ok {
		c.deadline = time.Until(d)
	}
	return c.resp, c.err
}

func TestStepQueryAndObservationFailure(t *testing.T) {
	var f fixture
	for sec := 0; sec <= 10; sec += 5 {
		f.cycle(sec, nodeIn{name: "node-a", pods: []podIn{cart("cart-1", podIn{result: refusedResult})}})
	}
	client := &fakeCollector{resp: &f.resp}
	clock := at(10)
	e := NewEngine(testConfig(), client, func() time.Time { return clock })

	if st := e.State(); st.Observation.OK || st.Observation.Message == "" {
		t.Errorf("판정 전 관측 상태 = %+v", st.Observation)
	}

	e.Step()
	if !client.req.GetFrom().AsTime().Equal(at(10).Add(-60*time.Second)) || client.req.To != nil {
		t.Errorf("조회 구간 = %v ~ %v, 기대 now-LOOKBACK ~ 비움", client.req.GetFrom().AsTime(), client.req.To)
	}
	if client.deadline <= 0 || client.deadline > 3*time.Second {
		t.Errorf("조회 제한 시간 = %v, 기대 QUERY_TIMEOUT(3s) 이하", client.deadline)
	}
	ok := e.State()
	if !ok.Observation.OK || findIncident(ok, RuleServiceUnavailable, cartTarget) == nil {
		t.Fatalf("판정 결과 = %+v", ok)
	}

	// 조회가 실패하면 상태와 장애를 바꾸지 않고 관측 상태만 실패로 바꾼다.
	client.err = status.Error(codes.Unavailable, "connection refused")
	clock = at(15)
	e.Step()
	st := e.State()
	if st.Observation.OK || !st.Observation.LastSuccessAt.Equal(at(10)) || !strings.Contains(st.Observation.Message, "Collector 조회 실패") {
		t.Errorf("관측 상태 = %+v", st.Observation)
	}
	if !st.GeneratedAt.Equal(at(15)) {
		t.Errorf("generated_at = %v, 기대 %v", st.GeneratedAt, at(15))
	}
	if len(st.Services) != 1 || st.Services[0].Status != StatusDown || len(st.Incidents) != len(ok.Incidents) {
		t.Errorf("조회 실패 주기에 상태가 바뀌었다: %+v", st)
	}

	// 조회가 다시 되면 판정을 이어 간다.
	client.err = nil
	clock = at(16)
	e.Step()
	if st := e.State(); !st.Observation.OK || !st.Observation.LastSuccessAt.Equal(at(16)) {
		t.Errorf("다시 성공한 관측 상태 = %+v", st.Observation)
	}
}

// 메트릭 기준값은 판정 전, 판정 성공, 조회 실패의 어느 결과에도 설정값 그대로 담긴다.
func TestStateThresholds(t *testing.T) {
	cfg := testConfig()
	cfg.NodeCPUHighPercent, cfg.NodeMemoryHighPercent, cfg.PodCPUHighPercent, cfg.ProbeLatencyHighMs = 91, 92, 81, 120
	want := Thresholds{NodeCPUPercent: 91, NodeMemoryPercent: 92, PodCPULimitPercent: 81, ProbeLatencyMs: 120}

	var f fixture
	f.cycle(0, nodeIn{name: "node-a"})
	client := &fakeCollector{resp: &f.resp}
	e := NewEngine(cfg, client, func() time.Time { return at(0) })
	if got := e.State().Thresholds; got != want {
		t.Errorf("판정 전 기준값 = %+v, 기대 %+v", got, want)
	}
	e.Step()
	if got := e.State().Thresholds; got != want {
		t.Errorf("판정 뒤 기준값 = %+v, 기대 %+v", got, want)
	}
	client.err = status.Error(codes.Unavailable, "connection refused")
	e.Step()
	if st := e.State(); st.Observation.OK || st.Thresholds != want {
		t.Errorf("조회 실패 주기 기준값 = %+v, 기대 %+v", st.Thresholds, want)
	}
}

// Collector 조회가 실패했다가 돌아온 직후에는, 아직 다시 연결하지 못해 Heartbeat가 오지 않은 노드에
// 연락 두절을 열지 않는다. 관측이 돌아온 지 STALE_AFTER가 지나도 오지 않으면 그때 연다.
func TestNoUnreachableRightAfterQueryResumes(t *testing.T) {
	var f fixture
	for sec := 0; sec <= 10; sec += 5 {
		f.cycle(sec, threeNodes("")...)
	}
	client := &fakeCollector{resp: &f.resp}
	clock := at(10)
	e := NewEngine(testConfig(), client, func() time.Time { return clock })
	e.Step()

	// 15~45초: Collector 중단. Agent도 Heartbeat를 보내지 못한다.
	client.err = status.Error(codes.Unavailable, "connection refused")
	for sec := 15; sec <= 45; sec += 5 {
		clock = at(sec)
		e.Step()
	}

	// 50초에 Collector가 돌아왔다. node-a·node-b는 다시 연결했고 node-c는 아직이다.
	client.err = nil
	for sec := 50; sec <= 70; sec += 5 {
		f.cycle(sec, threeNodes("node-c")...)
		clock = at(sec)
		e.Step()
		if inc := findIncident(e.State(), RuleNodeUnreachable, "node:node-c"); inc != nil {
			t.Fatalf("%d초: 관측이 돌아온 지 STALE_AFTER 안인데 열었다: %+v", sec, inc)
		}
	}
	f.cycle(75, threeNodes("node-c")...)
	clock = at(75)
	e.Step()
	if findIncident(e.State(), RuleNodeUnreachable, "node:node-c") == nil {
		t.Error("관측이 돌아온 지 STALE_AFTER가 지나도 Heartbeat가 없는데 열지 않았다")
	}
}

// 모든 Heartbeat가 끊겼다가(전체 두절) 일부 노드부터 돌아올 때도 같다.
func TestNoUnreachableRightAfterAllHeartbeatsReturn(t *testing.T) {
	e := NewEngine(testConfig(), nil, nil)
	var f fixture
	run(e, &f, 0, 10, threeNodes("")...)
	if st := e.evaluate(&f.resp, at(40)); st.Observation.OK {
		t.Fatal("전체 두절인데 관측 상태가 정상이다")
	}

	f.cycle(45, threeNodes("node-c")...)
	if st := e.evaluate(&f.resp, at(45)); findIncident(st, RuleNodeUnreachable, "node:node-c") != nil {
		t.Fatal("전체 두절이 끝난 직후인데 열었다")
	}
	f.cycle(70, threeNodes("node-c")...)
	if st := e.evaluate(&f.resp, at(70)); findIncident(st, RuleNodeUnreachable, "node:node-c") == nil {
		t.Error("전체 두절이 끝난 지 STALE_AFTER가 지나도 Heartbeat가 없는데 열지 않았다")
	}
}
