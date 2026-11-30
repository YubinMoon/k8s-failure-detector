package dashboard

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// fakeCollector는 호출을 기록하고, 호출마다 보고 행 하나(node = 호출 순번)를 돌려주는 Collector 클라이언트다.
type fakeCollector struct {
	reqs      []*detpb.QueryRequest
	deadlines []time.Time
	failAt    int                  // 이 순번(1부터)의 호출에서 실패한다. 0이면 실패하지 않는다
	resp      *detpb.QueryResponse // 있으면 호출마다 이 응답을 돌려준다
}

func (f *fakeCollector) Query(ctx context.Context, req *detpb.QueryRequest, _ ...grpc.CallOption) (*detpb.QueryResponse, error) {
	f.reqs = append(f.reqs, req)
	d, _ := ctx.Deadline()
	f.deadlines = append(f.deadlines, d)
	if len(f.reqs) == f.failAt {
		return nil, errors.New("unavailable")
	}
	if f.resp != nil {
		return f.resp, nil
	}
	return &detpb.QueryResponse{Reports: []*detpb.ReportRow{{Node: fmt.Sprint(len(f.reqs))}}}, nil
}

// fakeTopology는 호출을 기록하고 정해 둔 연결 조회 결과나 오류를 돌려주는 Collector 클라이언트(detection.Topology)다.
type fakeTopology struct {
	reqs     []*detpb.QueryRequest
	deadline time.Time
	resp     *detpb.QueryConnectionsResponse
	err      error
}

func (f *fakeTopology) QueryConnections(ctx context.Context, req *detpb.QueryRequest, _ ...grpc.CallOption) (*detpb.QueryConnectionsResponse, error) {
	f.reqs = append(f.reqs, req)
	f.deadline, _ = ctx.Deadline()
	return f.resp, f.err
}

// fakeDetector는 정해 둔 결과나 오류를 돌려주는 Detection Engine 클라이언트다.
type fakeDetector struct {
	state    *detpb.State
	err      error
	deadline time.Time
}

func (f *fakeDetector) GetState(ctx context.Context, _ *detpb.GetStateRequest, _ ...grpc.CallOption) (*detpb.State, error) {
	f.deadline, _ = ctx.Deadline()
	return f.state, f.err
}

// within은 제한 시각이 "호출 시작 + timeout"인지 본다. 호출 시작은 before와 after 사이에 있다.
func within(t *testing.T, deadline, before, after time.Time, timeout time.Duration) {
	t.Helper()
	if deadline.Before(before.Add(timeout)) || deadline.After(after.Add(timeout)) {
		t.Errorf("제한 시각 = %v, 기대 %v ~ %v", deadline, before.Add(timeout), after.Add(timeout))
	}
}

// 범위를 1분씩 나눠 차례로 조회하고 결과를 이어 붙인다. 마지막 조각은 짧을 수 있다.
func TestFetchMetricsChunks(t *testing.T) {
	c := &fakeCollector{}
	resp, err := fetchMetrics(context.Background(), c, at(0), at(150), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]time.Time{{at(0), at(60)}, {at(60), at(120)}, {at(120), at(150)}}
	if len(c.reqs) != len(want) {
		t.Fatalf("조회 %d번, 기대 %d번", len(c.reqs), len(want))
	}
	for i, w := range want {
		if from, to := c.reqs[i].GetFrom().AsTime(), c.reqs[i].GetTo().AsTime(); !from.Equal(w[0]) || !to.Equal(w[1]) {
			t.Errorf("조각 %d = %v ~ %v, 기대 %v ~ %v", i, from, to, w[0], w[1])
		}
	}
	if len(resp.Reports) != 3 || resp.Reports[0].Node != "1" || resp.Reports[2].Node != "3" {
		t.Errorf("이어 붙인 결과 = %v", resp.Reports)
	}

	// 범위가 1분으로 나눠떨어지면 빈 조각을 조회하지 않는다.
	c = &fakeCollector{}
	if _, err := fetchMetrics(context.Background(), c, at(0), at(120), time.Second); err != nil || len(c.reqs) != 2 {
		t.Errorf("조회 %d번, 기대 2번 (err=%v)", len(c.reqs), err)
	}
}

// 제한 시간은 조각마다가 아니라 전체에 한 번 적용한다.
func TestFetchMetricsTimeout(t *testing.T) {
	c := &fakeCollector{}
	before := time.Now()
	if _, err := fetchMetrics(context.Background(), c, at(0), at(180), 2*time.Second); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	for i, d := range c.deadlines {
		if !d.Equal(c.deadlines[0]) {
			t.Errorf("조각 %d의 제한 시각이 다르다: %v, %v", i, d, c.deadlines[0])
		}
	}
	within(t, c.deadlines[0], before, after, 2*time.Second)
}

// 조각 하나라도 실패하면 거기서 멈추고 전체를 실패로 돌려준다(일부 구간만 그리지 않는다).
func TestFetchMetricsPartialFailure(t *testing.T) {
	c := &fakeCollector{failAt: 2}
	resp, err := fetchMetrics(context.Background(), c, at(0), at(180), time.Second)
	if err == nil || resp != nil {
		t.Errorf("결과 = %v, 오류 = %v, 기대 오류만", resp, err)
	}
	if len(c.reqs) != 2 {
		t.Errorf("실패 뒤에도 조회했다: %d번", len(c.reqs))
	}
}

func TestFetchState(t *testing.T) {
	d := &fakeDetector{state: &detpb.State{Observation: &detpb.Observation{Ok: true}}}
	before := time.Now()
	st, err := fetchState(context.Background(), d, time.Second)
	if err != nil || !st.GetObservation().GetOk() {
		t.Errorf("결과 = %v, 오류 = %v", st, err)
	}
	within(t, d.deadline, before, time.Now(), time.Second)
	d = &fakeDetector{err: errors.New("connection refused")}
	if _, err := fetchState(context.Background(), d, time.Second); err == nil {
		t.Error("오류를 돌려주지 않았다")
	}
}

// 연결 조회는 기존 화면처럼 1분씩 나누지 않고 범위 전체를 한 번에 받는다.
func TestFetchConnections(t *testing.T) {
	f := &fakeTopology{resp: &detpb.QueryConnectionsResponse{Reports: []*detpb.ConnectionReportRow{{Node: "node-a"}}}}
	before := time.Now()
	resp, err := fetchConnections(context.Background(), f, at(0), at(900), time.Second)
	if err != nil || len(resp.GetReports()) != 1 {
		t.Fatalf("결과 = %v, 오류 = %v", resp, err)
	}
	if len(f.reqs) != 1 || !f.reqs[0].GetFrom().AsTime().Equal(at(0)) || !f.reqs[0].GetTo().AsTime().Equal(at(900)) {
		t.Errorf("조회 = %v", f.reqs)
	}
	within(t, f.deadline, before, time.Now(), time.Second)

	f = &fakeTopology{err: errors.New("unavailable")}
	if _, err := fetchConnections(context.Background(), f, at(0), at(60), time.Second); err == nil || !strings.Contains(err.Error(), "query connections") {
		t.Errorf("오류 = %v", err)
	}
}
