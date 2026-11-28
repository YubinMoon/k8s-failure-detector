package main

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/detect"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// fakeCollector는 정해 둔 응답을 돌려주는 가짜 Collector gRPC 서버다.
type fakeCollector struct {
	detpb.UnimplementedCollectorServer
	resp *detpb.QueryResponse
}

func (c *fakeCollector) Query(context.Context, *detpb.QueryRequest) (*detpb.QueryResponse, error) {
	return c.resp, nil
}

// dialBuf는 bufconn 리스너에 붙는 gRPC 클라이언트 연결을 만든다.
func dialBuf(t *testing.T, lis *bufconn.Listener) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// queryResponse는 node-a에 정상 cartservice Pod 하나가 3회 보고된 응답이다.
func queryResponse(now time.Time) *detpb.QueryResponse {
	resp := &detpb.QueryResponse{}
	for i := 2; i >= 0; i-- {
		at := timestamppb.New(now.Add(-time.Duration(i) * 5 * time.Second))
		cpu, lat := 10.0, 2.0
		resp.Reports = append(resp.Reports, &detpb.ReportRow{AgentId: "agent-a", Node: "node-a", ObservedAt: at, ReceivedAt: at})
		resp.Pods = append(resp.Pods, &detpb.PodRow{ObservedAt: at, Node: "node-a", Namespace: "shop", Pod: "cart-1", Service: "cartservice", Phase: "Running", Ready: true})
		resp.Containers = append(resp.Containers, &detpb.ContainerRow{ObservedAt: at, Node: "node-a", Namespace: "shop", Pod: "cart-1", Name: "server", CpuMillicores: &cpu})
		resp.Probes = append(resp.Probes, &detpb.ProbeRow{ObservedAt: at, Node: "node-a", TargetPod: "shop/cart-1", Service: "cartservice", Result: pb.ProbeResult_PROBE_RESULT_OK, LatencyMs: &lat})
		resp.Heartbeats = append(resp.Heartbeats, &detpb.HeartbeatRow{ReceivedAt: at, AgentId: "agent-a", Node: "node-a", StartedAt: timestamppb.New(now.Add(-time.Hour)), SentAt: at})
	}
	return resp
}

// 가짜 Collector로 판정 루프를 돌리고, GetState·health로 결과를 확인한 뒤 종료 신호로 멈춘다.
func TestServe(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	colLis := bufconn.Listen(1 << 20)
	colSrv := grpc.NewServer()
	detpb.RegisterCollectorServer(colSrv, &fakeCollector{resp: queryResponse(now)})
	go func() { _ = colSrv.Serve(colLis) }()
	t.Cleanup(colSrv.Stop)

	cfg, err := config.LoadDetector(func(k string) string {
		return map[string]string{"COLLECTOR_ADDR": "collector:9000"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.EvalInterval = 20 * time.Millisecond // 테스트에서만 검증 범위보다 짧게 쓴다

	detLis := bufconn.Listen(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, detLis, detpb.NewCollectorClient(dialBuf(t, colLis)), func() time.Time { return now })
	}()

	conn := dialBuf(t, detLis)
	health := healthpb.NewHealthClient(conn)
	detector := detpb.NewDetectorClient(conn)

	var st *detpb.State
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rpcCtx, rpcCancel := context.WithTimeout(context.Background(), time.Second)
		h, herr := health.Check(rpcCtx, &healthpb.HealthCheckRequest{})
		got, err := detector.GetState(rpcCtx, &detpb.GetStateRequest{})
		rpcCancel()
		if herr == nil && h.GetStatus() == healthpb.HealthCheckResponse_SERVING && err == nil && got.GetObservation().GetOk() {
			st = got
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st == nil {
		t.Fatal("판정 결과를 받지 못했다")
	}
	if len(st.Services) != 1 || st.Services[0].Status != detpb.ServiceStatus_SERVICE_STATUS_UP || st.Summary.GetUp() != 1 {
		t.Errorf("서비스 = %v, 요약 = %v", st.Services, st.Summary)
	}
	if !st.GeneratedAt.AsTime().Equal(now) || len(st.Nodes) != 1 || st.Nodes[0].Status != detpb.NodeStatus_NODE_STATUS_UP {
		t.Errorf("결과 = %v", st)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve 종료 오류: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("종료 신호 뒤 serve가 끝나지 않았다")
	}
}

func TestNewGRPCServer(t *testing.T) {
	gs, hs := newGRPCServer(detect.NewEngine(config.DetectorConfig{IncidentHistory: 1}, nil, nil))
	info := gs.GetServiceInfo()
	for _, name := range []string{"detection.Detector", "grpc.health.v1.Health"} {
		if _, ok := info[name]; !ok {
			t.Errorf("%s가 등록되지 않았다", name)
		}
	}
	resp, err := hs.Check(context.Background(), &healthpb.HealthCheckRequest{})
	if err != nil || resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Errorf("health = %v, %v", resp, err)
	}
}

// 값이 없는 항목은 0으로 채우지 않고 비운다.
func TestToProtoEmptyValues(t *testing.T) {
	st := toProto(detect.State{
		Observation: detect.Observation{Message: "아직 판정하지 않음"},
		Services: []detect.ServiceState{{ID: "shop/cart", Name: "cart", Status: detect.StatusSuspected,
			Instances: []detect.InstanceState{{Pod: "shop/cart-1", Node: "node-c", State: detect.InstanceUnobservable}}}},
		Nodes:     []detect.NodeState{{Name: "node-c", Status: detect.StatusUnreachable}},
		Incidents: []detect.Incident{{ID: 1, Rule: detect.RuleNodeUnreachable, Severity: detect.Critical, State: detect.Firing}},
	})
	if st.GeneratedAt != nil || st.Observation.LastSuccessAt != nil || st.Observation.Ok {
		t.Errorf("빈 시각은 nil이어야 한다: %v", st)
	}
	if in := st.Services[0].Instances[0]; in.ProbeResult != nil || in.State != detpb.InstanceState_INSTANCE_STATE_UNOBSERVABLE {
		t.Errorf("인스턴스 = %v", in)
	}
	if st.Services[0].Status != detpb.ServiceStatus_SERVICE_STATUS_SUSPECTED {
		t.Errorf("서비스 상태 = %v", st.Services[0].Status)
	}
	if n := st.Nodes[0]; n.LastHeartbeatAt != nil || n.AgentStartedAt != nil || n.Status != detpb.NodeStatus_NODE_STATUS_UNREACHABLE {
		t.Errorf("노드 = %v", n)
	}
	inc := st.Incidents[0]
	if inc.RecoveredAt != nil || inc.RecoveryEvidence != nil || inc.Evidence.Threshold != nil || inc.Evidence.Required != nil {
		t.Errorf("열린 장애의 빈 항목 = %v", inc)
	}
	if inc.Rule != detpb.Rule_RULE_NODE_UNREACHABLE || inc.Severity != detpb.Severity_SEVERITY_CRITICAL || inc.State != detpb.IncidentState_INCIDENT_STATE_FIRING {
		t.Errorf("enum 변환 = %v", inc)
	}
}

func TestToProtoValues(t *testing.T) {
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	limit, value := 150.0, 0.0
	ev := detect.Evidence{Source: "cgroup", Metric: "pod_cpu_limit_percent", Threshold: &limit, Required: 3, Note: "n",
		Samples: []detect.EvidenceSample{{ObservedAt: at, Target: "shop/cart-1", Value: &value, Result: "ok"}}}
	st := toProto(detect.State{
		GeneratedAt: at,
		Thresholds:  detect.Thresholds{NodeCPUPercent: 90, NodeMemoryPercent: 85, PodCPULimitPercent: 80, ProbeLatencyMs: 100},
		Summary:     detect.Summary{Nodes: 1, Services: 2, Up: 1, Warn: 1},
		Services:    []detect.ServiceState{{Instances: []detect.InstanceState{{ProbeResult: "timeout", State: detect.InstanceFailing}}}},
		Incidents: []detect.Incident{{
			ID: 7, Rule: detect.RuleCPUHigh, Severity: detect.Warning, State: detect.Resolved,
			StartedAt: at, DetectedAt: at, LastViolationAt: at, RecoveredAt: at.Add(time.Minute),
			Affected: []string{"service:shop/cart"}, Evidence: ev, RecoveryEvidence: &ev,
			Changes: []detect.Change{{At: at, Severity: detect.Critical, Note: "warning → critical"}},
		}},
	})
	if st.Summary.Nodes != 1 || st.Summary.Services != 2 || st.Summary.Up != 1 || st.Summary.Warn != 1 {
		t.Errorf("요약 = %v", st.Summary)
	}
	if th := st.Thresholds; th.GetNodeCpuPercent() != 90 || th.GetNodeMemoryPercent() != 85 ||
		th.GetPodCpuLimitPercent() != 80 || th.GetProbeLatencyMs() != 100 {
		t.Errorf("기준값 = %v", th)
	}
	if p := st.Services[0].Instances[0].ProbeResult; p == nil || *p != "timeout" {
		t.Errorf("probe_result = %v", p)
	}
	inc := st.Incidents[0]
	if inc.Id != 7 || !inc.RecoveredAt.AsTime().Equal(at.Add(time.Minute)) || inc.RecoveryEvidence == nil || inc.State != detpb.IncidentState_INCIDENT_STATE_RESOLVED {
		t.Errorf("장애 = %v", inc)
	}
	if inc.Evidence.GetThreshold() != 150 || inc.Evidence.GetRequired() != 3 {
		t.Errorf("근거 = %v", inc.Evidence)
	}
	// 0도 측정값이므로 비우지 않는다.
	if s := inc.Evidence.Samples[0]; s.Value == nil || *s.Value != 0 || s.GetResult() != "ok" {
		t.Errorf("근거 샘플 = %v", s)
	}
	if c := inc.Changes[0]; c.Severity != detpb.Severity_SEVERITY_CRITICAL || c.Note != "warning → critical" {
		t.Errorf("변경 기록 = %v", c)
	}
}
