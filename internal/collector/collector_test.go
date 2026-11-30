package collector_test

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	_ "modernc.org/sqlite"

	"github.com/YubinMoon/k8s-failure-detector/internal/collector"
	"github.com/YubinMoon/k8s-failure-detector/internal/store"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

type testEnv struct {
	dbPath string
	store  *store.Store
	agent  pb.CollectorClient
	det    detpb.CollectorClient
	clock  *atomic.Int64

	// 서비스 연결 지도용 클라이언트
	agentTopo pb.TopologyClient
	detTopo   detpb.TopologyClient
}

// newTestEnv는 임시 SQLite 저장소와 bufconn(메모리 내 gRPC 연결)을 묶어 테스트용 서버·클라이언트 환경을 만든다.
func newTestEnv(t *testing.T, initialNow time.Time) *testEnv {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "collector.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() { _ = st.Close() })

	var clock atomic.Int64
	clock.Store(initialNow.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, clock.Load()).UTC() }

	srv := collector.NewServer(st, nowFn)
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	pb.RegisterCollectorServer(gs, srv)
	detpb.RegisterCollectorServer(gs, srv)
	pb.RegisterTopologyServer(gs, srv)
	detpb.RegisterTopologyServer(gs, srv)

	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return &testEnv{
		dbPath: dbPath,
		store:  st,
		agent:  pb.NewCollectorClient(conn),
		det:    detpb.NewCollectorClient(conn),
		clock:  &clock,

		agentTopo: pb.NewTopologyClient(conn),
		detTopo:   detpb.NewTopologyClient(conn),
	}
}

func rpcCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func queryAll(t *testing.T, det detpb.CollectorClient) *detpb.QueryResponse {
	t.Helper()
	resp, err := det.Query(rpcCtx(t), &detpb.QueryRequest{
		From: timestamppb.New(time.Unix(0, 0).UTC()),
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	return resp
}

func assertDBEmpty(t *testing.T, det detpb.CollectorClient) {
	t.Helper()
	resp := queryAll(t, det)
	if len(resp.Reports) != 0 || len(resp.Interfaces) != 0 || len(resp.Pods) != 0 ||
		len(resp.Containers) != 0 || len(resp.Probes) != 0 || len(resp.NodeProbes) != 0 ||
		len(resp.Missing) != 0 || len(resp.Heartbeats) != 0 {
		t.Fatalf("expected empty DB, got reports=%d interfaces=%d pods=%d containers=%d probes=%d node_probes=%d missing=%d heartbeats=%d",
			len(resp.Reports), len(resp.Interfaces), len(resp.Pods), len(resp.Containers),
			len(resp.Probes), len(resp.NodeProbes), len(resp.Missing), len(resp.Heartbeats))
	}
}

func validReport(observedAt time.Time, seq uint64) *pb.Report {
	return &pb.Report{
		AgentId:    "agent-a",
		Node:       "node-a",
		Seq:        seq,
		ObservedAt: timestamppb.New(observedAt),
		NodeMetrics: &pb.NodeMetrics{
			CpuPercent:       proto.Float64(12.5),
			CpuCores:         proto.Uint32(4),
			MemoryBytes:      proto.Uint64(1024),
			MemoryTotalBytes: proto.Uint64(4096),
			MemoryPercent:    proto.Float64(25.0),
			Network: []*pb.InterfaceMetrics{
				{
					Iface:    "eth0",
					RxBytes:  proto.Uint64(100),
					TxBytes:  proto.Uint64(200),
					RxBps:    proto.Float64(10.5),
					TxBps:    proto.Float64(20.5),
					RxErrors: proto.Uint64(0),
					TxErrors: proto.Uint64(0),
					RxDrops:  proto.Uint64(0),
					TxDrops:  proto.Uint64(0),
				},
			},
		},
		Pods: []*pb.PodMetrics{
			{
				Namespace: "default",
				Pod:       "web-0",
				PodUid:    "uid-1",
				Service:   "web",
				Workload:  "Deployment/web",
				Phase:     "Running",
				Ready:     true,
				Restarts:  1,
				Network: &pb.PodNetwork{
					RxBytes: proto.Uint64(300),
					TxBytes: proto.Uint64(400),
					RxBps:   proto.Float64(30.5),
					TxBps:   proto.Float64(40.5),
				},
				Containers: []*pb.ContainerMetrics{
					{
						Name:          "app",
						ContainerId:   "containerd://abc",
						CpuMillicores: proto.Float64(50.0),
						MemoryBytes:   proto.Uint64(2048),
					},
				},
			},
		},
		Probes: []*pb.Probe{
			{
				TargetPod:  "default/web-0",
				Service:    "web",
				Source:     "agent:node-a",
				Protocol:   pb.ProbeProtocol_PROBE_PROTOCOL_HTTP.Enum(),
				Address:    proto.String("10.0.0.1:8080"),
				Result:     pb.ProbeResult_PROBE_RESULT_OK,
				LatencyMs:  proto.Float64(1.25),
				HttpStatus: proto.Uint32(200),
			},
		},
		NodeProbes: []*pb.NodeProbe{
			{
				TargetNode:     "node-b",
				TargetAgentPod: "agent-b",
				Address:        "10.0.1.2:9090",
				Tcp: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(0.5),
				},
				Grpc: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(0.8),
				},
			},
		},
		Missing: []*pb.Missing{
			{
				Source: pb.MissingSource_MISSING_SOURCE_PROCFS,
				Target: "node-a",
				Field:  "rx_bps",
				Reason: pb.MissingReason_MISSING_REASON_FIRST_SAMPLE,
			},
		},
	}
}

func validHeartbeat(startedAt, sentAt time.Time, seq uint64) *pb.Heartbeat {
	return &pb.Heartbeat{
		AgentId:        "agent-a",
		Node:           "node-a",
		Seq:            seq,
		StartedAt:      timestamppb.New(startedAt),
		SentAt:         timestamppb.New(sentAt),
		SendFailures:   0,
		DroppedReports: 0,
	}
}

// TestReportValidationRejects는 잘못된 Report 입력을 InvalidArgument로 거부하고 DB에 저장하지 않는지 검증한다.
func TestReportValidationRejects(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 30, 0, 0, time.UTC)

	type tc struct {
		name  string
		batch func() *pb.ReportBatch
	}

	single := func(name string, mutate func(r *pb.Report)) tc {
		return tc{
			name: name,
			batch: func() *pb.ReportBatch {
				r := proto.Clone(validReport(now, 1)).(*pb.Report)
				mutate(r)
				return &pb.ReportBatch{Reports: []*pb.Report{r}}
			},
		}
	}

	cases := []tc{
		// 빈 식별자
		single("empty agent_id", func(r *pb.Report) { r.AgentId = "" }),
		single("empty node", func(r *pb.Report) { r.Node = "" }),
		single("empty interfaces[0].iface", func(r *pb.Report) { r.NodeMetrics.Network[0].Iface = "" }),
		single("empty pods[0].namespace", func(r *pb.Report) { r.Pods[0].Namespace = "" }),
		single("empty pods[0].pod", func(r *pb.Report) { r.Pods[0].Pod = "" }),
		single("empty containers[0].name", func(r *pb.Report) { r.Pods[0].Containers[0].Name = "" }),
		single("empty probes[0].target_pod", func(r *pb.Report) { r.Probes[0].TargetPod = "" }),
		single("empty node_probes[0].target_node", func(r *pb.Report) { r.NodeProbes[0].TargetNode = "" }),
		single("empty missing[0].target", func(r *pb.Report) { r.Missing[0].Target = "" }),
		single("empty missing[0].field", func(r *pb.Report) { r.Missing[0].Field = "" }),

		// 잘못된 시각
		single("observed_at nil", func(r *pb.Report) { r.ObservedAt = nil }),
		single("observed_at negative nanos", func(r *pb.Report) {
			r.ObservedAt = &timestamppb.Timestamp{Seconds: 1000, Nanos: -1}
		}),
		single("observed_at nanos >= 1e9", func(r *pb.Report) {
			r.ObservedAt = &timestamppb.Timestamp{Seconds: 1000, Nanos: 1_000_000_000}
		}),
		single("observed_at before 1677", func(r *pb.Report) {
			r.ObservedAt = &timestamppb.Timestamp{Seconds: -10_000_000_000}
		}),
		single("observed_at after 2262", func(r *pb.Report) {
			r.ObservedAt = &timestamppb.Timestamp{Seconds: 10_000_000_000}
		}),

		// 잘못된 enum
		single("probes[0].protocol unspecified", func(r *pb.Report) {
			r.Probes[0].Protocol = pb.ProbeProtocol_PROBE_PROTOCOL_UNSPECIFIED.Enum()
		}),
		single("probes[0].protocol unknown", func(r *pb.Report) {
			p := pb.ProbeProtocol(99)
			r.Probes[0].Protocol = &p
		}),
		single("probes[0].result unspecified", func(r *pb.Report) {
			r.Probes[0].Result = pb.ProbeResult_PROBE_RESULT_UNSPECIFIED
		}),
		single("probes[0].result unknown", func(r *pb.Report) {
			r.Probes[0].Result = pb.ProbeResult(99)
		}),
		single("node_probes[0].tcp.result unspecified", func(r *pb.Report) {
			r.NodeProbes[0].Tcp.Result = pb.ProbeResult_PROBE_RESULT_UNSPECIFIED
		}),
		single("node_probes[0].tcp.result unknown", func(r *pb.Report) {
			r.NodeProbes[0].Tcp.Result = pb.ProbeResult(99)
		}),
		single("node_probes[0].grpc.result unspecified", func(r *pb.Report) {
			r.NodeProbes[0].Grpc.Result = pb.ProbeResult_PROBE_RESULT_UNSPECIFIED
		}),
		single("node_probes[0].grpc.result unknown", func(r *pb.Report) {
			r.NodeProbes[0].Grpc.Result = pb.ProbeResult(99)
		}),
		single("missing[0].source unspecified", func(r *pb.Report) {
			r.Missing[0].Source = pb.MissingSource_MISSING_SOURCE_UNSPECIFIED
		}),
		single("missing[0].source unknown", func(r *pb.Report) {
			r.Missing[0].Source = pb.MissingSource(99)
		}),
		single("missing[0].reason unspecified", func(r *pb.Report) {
			r.Missing[0].Reason = pb.MissingReason_MISSING_REASON_UNSPECIFIED
		}),
		single("missing[0].reason unknown", func(r *pb.Report) {
			r.Missing[0].Reason = pb.MissingReason(99)
		}),

		// node_probes[0].tcp == nil
		single("node_probes[0].tcp nil", func(r *pb.Report) {
			r.NodeProbes[0].Tcp = nil
		}),

		// nil Report 원소
		{
			name: "nil report element",
			batch: func() *pb.ReportBatch {
				return &pb.ReportBatch{Reports: []*pb.Report{nil}}
			},
		},
	}

	floatMutators := []struct {
		name   string
		mutate func(r *pb.Report, v float64)
	}{
		{"node_metrics.cpu_percent", func(r *pb.Report, v float64) { r.NodeMetrics.CpuPercent = proto.Float64(v) }},
		{"node_metrics.memory_percent", func(r *pb.Report, v float64) { r.NodeMetrics.MemoryPercent = proto.Float64(v) }},
		{"interface.rx_bps", func(r *pb.Report, v float64) { r.NodeMetrics.Network[0].RxBps = proto.Float64(v) }},
		{"pod.network.tx_bps", func(r *pb.Report, v float64) { r.Pods[0].Network.TxBps = proto.Float64(v) }},
		{"container.cpu_millicores", func(r *pb.Report, v float64) { r.Pods[0].Containers[0].CpuMillicores = proto.Float64(v) }},
		{"container.cpu_limit_millicores", func(r *pb.Report, v float64) { r.Pods[0].Containers[0].CpuLimitMillicores = proto.Float64(v) }},
		{"probe.latency_ms", func(r *pb.Report, v float64) { r.Probes[0].LatencyMs = proto.Float64(v) }},
		{"node_probe.tcp.latency_ms", func(r *pb.Report, v float64) { r.NodeProbes[0].Tcp.LatencyMs = proto.Float64(v) }},
		{"node_probe.grpc.latency_ms", func(r *pb.Report, v float64) { r.NodeProbes[0].Grpc.LatencyMs = proto.Float64(v) }},
	}
	badFloats := []struct {
		label string
		val   float64
	}{
		{"NaN", math.NaN()},
		{"+Inf", math.Inf(1)},
		{"-Inf", math.Inf(-1)},
	}
	for _, fm := range floatMutators {
		for _, bf := range badFloats {
			cases = append(cases, single(fmt.Sprintf("%s=%s", fm.name, bf.label), func(r *pb.Report) {
				fm.mutate(r, bf.val)
			}))
		}
	}

	uintMutators := []struct {
		name   string
		mutate func(r *pb.Report, v uint64)
	}{
		{"report.seq", func(r *pb.Report, v uint64) { r.Seq = v }},
		{"node_metrics.memory_bytes", func(r *pb.Report, v uint64) { r.NodeMetrics.MemoryBytes = proto.Uint64(v) }},
		{"node_metrics.memory_total_bytes", func(r *pb.Report, v uint64) { r.NodeMetrics.MemoryTotalBytes = proto.Uint64(v) }},
		{"interface.rx_bytes", func(r *pb.Report, v uint64) { r.NodeMetrics.Network[0].RxBytes = proto.Uint64(v) }},
		{"interface.tx_drops", func(r *pb.Report, v uint64) { r.NodeMetrics.Network[0].TxDrops = proto.Uint64(v) }},
		{"pod.network.rx_bytes", func(r *pb.Report, v uint64) { r.Pods[0].Network.RxBytes = proto.Uint64(v) }},
		{"container.memory_bytes", func(r *pb.Report, v uint64) { r.Pods[0].Containers[0].MemoryBytes = proto.Uint64(v) }},
	}
	badUints := []struct {
		label string
		val   uint64
	}{
		{"1<<63", uint64(1) << 63},
		{"MaxUint64", math.MaxUint64},
	}
	for _, um := range uintMutators {
		for _, bu := range badUints {
			cases = append(cases, single(fmt.Sprintf("%s=%s", um.name, bu.label), func(r *pb.Report) {
				um.mutate(r, bu.val)
			}))
		}
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t, now)
			_, err := env.agent.Report(rpcCtx(t), c.batch())
			if got := status.Code(err); got != codes.InvalidArgument {
				t.Fatalf("Report status = %v (%v), want InvalidArgument", got, err)
			}
			assertDBEmpty(t, env.det)
		})
	}
}

// TestHeartbeatValidationRejects는 잘못된 Heartbeat 입력을 InvalidArgument로 거부하고 DB에 저장하지 않는지 검증한다.
func TestHeartbeatValidationRejects(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 30, 0, 0, time.UTC)
	started := now.Add(-time.Minute)

	cases := []struct {
		name   string
		mutate func(h *pb.Heartbeat)
	}{
		{"empty agent_id", func(h *pb.Heartbeat) { h.AgentId = "" }},
		{"empty node", func(h *pb.Heartbeat) { h.Node = "" }},

		{"started_at nil", func(h *pb.Heartbeat) { h.StartedAt = nil }},
		{"started_at negative nanos", func(h *pb.Heartbeat) {
			h.StartedAt = &timestamppb.Timestamp{Seconds: 1000, Nanos: -1}
		}},
		{"started_at nanos >= 1e9", func(h *pb.Heartbeat) {
			h.StartedAt = &timestamppb.Timestamp{Seconds: 1000, Nanos: 1_000_000_000}
		}},
		{"started_at before 1677", func(h *pb.Heartbeat) {
			h.StartedAt = &timestamppb.Timestamp{Seconds: -10_000_000_000}
		}},
		{"started_at after 2262", func(h *pb.Heartbeat) {
			h.StartedAt = &timestamppb.Timestamp{Seconds: 10_000_000_000}
		}},

		{"sent_at nil", func(h *pb.Heartbeat) { h.SentAt = nil }},
		{"sent_at negative nanos", func(h *pb.Heartbeat) {
			h.SentAt = &timestamppb.Timestamp{Seconds: 1000, Nanos: -1}
		}},
		{"sent_at nanos >= 1e9", func(h *pb.Heartbeat) {
			h.SentAt = &timestamppb.Timestamp{Seconds: 1000, Nanos: 1_000_000_000}
		}},
		{"sent_at before 1677", func(h *pb.Heartbeat) {
			h.SentAt = &timestamppb.Timestamp{Seconds: -10_000_000_000}
		}},
		{"sent_at after 2262", func(h *pb.Heartbeat) {
			h.SentAt = &timestamppb.Timestamp{Seconds: 10_000_000_000}
		}},

		{"seq=1<<63", func(h *pb.Heartbeat) { h.Seq = uint64(1) << 63 }},
		{"seq=MaxUint64", func(h *pb.Heartbeat) { h.Seq = math.MaxUint64 }},
		{"send_failures=1<<63", func(h *pb.Heartbeat) { h.SendFailures = uint64(1) << 63 }},
		{"send_failures=MaxUint64", func(h *pb.Heartbeat) { h.SendFailures = math.MaxUint64 }},
		{"dropped_reports=1<<63", func(h *pb.Heartbeat) { h.DroppedReports = uint64(1) << 63 }},
		{"dropped_reports=MaxUint64", func(h *pb.Heartbeat) { h.DroppedReports = math.MaxUint64 }},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t, now)
			hb := validHeartbeat(started, now, 1)
			c.mutate(hb)
			_, err := env.agent.Heartbeat(rpcCtx(t), hb)
			if got := status.Code(err); got != codes.InvalidArgument {
				t.Fatalf("Heartbeat status = %v (%v), want InvalidArgument", got, err)
			}
			assertDBEmpty(t, env.det)
		})
	}
}

// TestReportBatchAllOrNothing은 묶음에 잘못된 Report가 하나라도 있으면 전체를 거부해 부분 저장이 없는지 검증한다.
func TestReportBatchAllOrNothing(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 30, 0, 0, time.UTC)
	env := newTestEnv(t, now)

	good := validReport(now, 1)
	bad := validReport(now.Add(time.Second), 2)
	bad.Node = ""

	_, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{good, bad}})
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Fatalf("Report status = %v (%v), want InvalidArgument", got, err)
	}
	assertDBEmpty(t, env.det)
}

// TestReportAcceptedEdgeCases는 빈 묶음, 선택 필드 생략, 과거·미래 시각 등 허용되는 경계 사례를 검증한다.
func TestReportAcceptedEdgeCases(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 30, 0, 0, time.UTC)

	t.Run("empty batch nil and slice", func(t *testing.T) {
		env := newTestEnv(t, now)
		if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: nil}); err != nil {
			t.Fatalf("nil reports: %v", err)
		}
		if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{}}); err != nil {
			t.Fatalf("empty reports: %v", err)
		}
		assertDBEmpty(t, env.det)
	})

	t.Run("all optional fields omitted", func(t *testing.T) {
		env := newTestEnv(t, now)
		r := &pb.Report{
			AgentId:     "agent-opt",
			Node:        "node-opt",
			Seq:         0,
			ObservedAt:  timestamppb.New(now),
			NodeMetrics: nil,
			Pods: []*pb.PodMetrics{
				{
					Namespace: "default",
					Pod:       "hostnet-pod",
					Network:   nil,
					Containers: []*pb.ContainerMetrics{
						{Name: "main"},
					},
				},
			},
			Probes: []*pb.Probe{
				{
					TargetPod: "default/loadgen",
					Result:    pb.ProbeResult_PROBE_RESULT_NOT_APPLICABLE,
				},
			},
			NodeProbes: []*pb.NodeProbe{
				{
					TargetNode: "node-b",
					Tcp:        &pb.ProbeOutcome{Result: pb.ProbeResult_PROBE_RESULT_TIMEOUT},
					Grpc:       nil,
				},
			},
		}
		if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{r}}); err != nil {
			t.Fatalf("Report: %v", err)
		}
		resp := queryAll(t, env.det)
		if len(resp.Reports) != 1 || len(resp.Pods) != 1 || len(resp.Containers) != 1 ||
			len(resp.Probes) != 1 || len(resp.NodeProbes) != 1 {
			t.Fatalf("unexpected row counts: reports=%d pods=%d containers=%d probes=%d node_probes=%d",
				len(resp.Reports), len(resp.Pods), len(resp.Containers), len(resp.Probes), len(resp.NodeProbes))
		}
	})

	t.Run("observed_at far in past or future", func(t *testing.T) {
		env := newTestEnv(t, now)
		past := now.Add(-1 * time.Hour)
		future := now.Add(1 * time.Hour)

		rPast := &pb.Report{AgentId: "agent-a", Node: "node-a", Seq: 1, ObservedAt: timestamppb.New(past)}
		rFuture := &pb.Report{AgentId: "agent-b", Node: "node-b", Seq: 1, ObservedAt: timestamppb.New(future)}
		if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{rPast, rFuture}}); err != nil {
			t.Fatalf("Report: %v", err)
		}
		resp := queryAll(t, env.det)
		if len(resp.Reports) != 2 {
			t.Fatalf("reports = %d, want 2", len(resp.Reports))
		}
		if !resp.Reports[0].ObservedAt.AsTime().Equal(past) || !resp.Reports[0].ReceivedAt.AsTime().Equal(now) {
			t.Errorf("past report times = (%v, %v), want (%v, %v)",
				resp.Reports[0].ObservedAt.AsTime(), resp.Reports[0].ReceivedAt.AsTime(), past, now)
		}
		if !resp.Reports[1].ObservedAt.AsTime().Equal(future) || !resp.Reports[1].ReceivedAt.AsTime().Equal(now) {
			t.Errorf("future report times = (%v, %v), want (%v, %v)",
				resp.Reports[1].ObservedAt.AsTime(), resp.Reports[1].ReceivedAt.AsTime(), future, now)
		}
	})

	t.Run("unseen agents and nodes", func(t *testing.T) {
		env := newTestEnv(t, now)
		r1 := &pb.Report{AgentId: "new-agent-1", Node: "new-node-1", Seq: 0, ObservedAt: timestamppb.New(now)}
		r2 := &pb.Report{AgentId: "new-agent-2", Node: "new-node-2", Seq: 0, ObservedAt: timestamppb.New(now.Add(time.Second))}
		if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{r1, r2}}); err != nil {
			t.Fatalf("Report: %v", err)
		}
		if resp := queryAll(t, env.det); len(resp.Reports) != 2 {
			t.Fatalf("reports = %d, want 2", len(resp.Reports))
		}
	})
}

// TestReportNormalizeAndNullVsZero는 명시적 0과 미설정(NULL)이 저장·조회 후에도 구분되어 보존되는지 검증한다.
func TestReportNormalizeAndNullVsZero(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 30, 0, 123456789, time.UTC)
	obs0 := time.Date(2026, 11, 24, 4, 29, 50, 987654321, time.UTC)
	obs1 := time.Date(2026, 11, 24, 4, 29, 55, 111222333, time.UTC)
	hbStart := time.Date(2026, 11, 24, 4, 0, 0, 555666777, time.UTC)
	hbSent := time.Date(2026, 11, 24, 4, 30, 0, 111111111, time.UTC)

	env := newTestEnv(t, now)

	// r0: 모든 optional 필드에 명시적 0 (문자열 optional은 "")
	r0 := &pb.Report{
		AgentId:    "agent-a",
		Node:       "node-a",
		Seq:        0,
		ObservedAt: timestamppb.New(obs0),
		NodeMetrics: &pb.NodeMetrics{
			CpuPercent:       proto.Float64(0),
			CpuCores:         proto.Uint32(0),
			MemoryBytes:      proto.Uint64(0),
			MemoryTotalBytes: proto.Uint64(0),
			MemoryPercent:    proto.Float64(0),
			Network: []*pb.InterfaceMetrics{
				{
					Iface:    "eth0",
					RxBytes:  proto.Uint64(0),
					TxBytes:  proto.Uint64(0),
					RxBps:    proto.Float64(0),
					TxBps:    proto.Float64(0),
					RxErrors: proto.Uint64(0),
					TxErrors: proto.Uint64(0),
					RxDrops:  proto.Uint64(0),
					TxDrops:  proto.Uint64(0),
				},
			},
		},
		Pods: []*pb.PodMetrics{
			{
				Namespace: "shop",
				Pod:       "cart-0",
				PodUid:    "uid-0",
				Service:   "cartservice",
				Workload:  "Deployment/cartservice",
				Phase:     "Running",
				Ready:     false,
				Restarts:  0,
				Network: &pb.PodNetwork{
					RxBytes: proto.Uint64(0),
					TxBytes: proto.Uint64(0),
					RxBps:   proto.Float64(0),
					TxBps:   proto.Float64(0),
				},
				Containers: []*pb.ContainerMetrics{
					{
						Name:          "server",
						ContainerId:   "cid-0",
						CpuMillicores: proto.Float64(0),
						MemoryBytes:   proto.Uint64(0),
					},
				},
			},
		},
		Probes: []*pb.Probe{
			{
				TargetPod:  "shop/cart-0",
				Service:    "cartservice",
				Source:     "agent:node-a",
				Protocol:   pb.ProbeProtocol_PROBE_PROTOCOL_HTTP.Enum(),
				Address:    proto.String(""),
				Result:     pb.ProbeResult_PROBE_RESULT_OK,
				LatencyMs:  proto.Float64(0),
				HttpStatus: proto.Uint32(0),
			},
		},
		NodeProbes: []*pb.NodeProbe{
			{
				TargetNode:     "node-b",
				TargetAgentPod: "agent-b",
				Address:        "10.0.0.2:9090",
				Tcp: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(0),
				},
				Grpc: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(0),
				},
			},
		},
		Missing: []*pb.Missing{
			{
				Source: pb.MissingSource_MISSING_SOURCE_PROCFS,
				Target: "node-a",
				Field:  "sample",
				Reason: pb.MissingReason_MISSING_REASON_FIRST_SAMPLE,
			},
		},
	}

	// r1: 모든 optional 필드를 비움 (NULL)
	r1 := &pb.Report{
		AgentId:    "agent-a",
		Node:       "node-a",
		Seq:        1,
		ObservedAt: timestamppb.New(obs1),
		NodeMetrics: &pb.NodeMetrics{
			Network: []*pb.InterfaceMetrics{{Iface: "eth0"}},
		},
		Pods: []*pb.PodMetrics{
			{
				Namespace: "shop",
				Pod:       "cart-1",
				PodUid:    "uid-1",
				Service:   "cartservice",
				Workload:  "Deployment/cartservice",
				Phase:     "Pending",
				Ready:     true,
				Restarts:  2,
				Network:   &pb.PodNetwork{},
				Containers: []*pb.ContainerMetrics{
					{Name: "server", ContainerId: ""},
				},
			},
		},
		Probes: []*pb.Probe{
			{
				TargetPod: "shop/cart-1",
				Service:   "cartservice",
				Source:    "agent:node-a",
				Result:    pb.ProbeResult_PROBE_RESULT_NOT_APPLICABLE,
			},
		},
		NodeProbes: []*pb.NodeProbe{
			{
				TargetNode:     "node-b",
				TargetAgentPod: "agent-b",
				Address:        "10.0.0.2:9090",
				Tcp:            &pb.ProbeOutcome{Result: pb.ProbeResult_PROBE_RESULT_TIMEOUT},
				Grpc:           nil,
			},
		},
		Missing: []*pb.Missing{
			{
				Source: pb.MissingSource_MISSING_SOURCE_CGROUP,
				Target: "shop/cart-1",
				Field:  "memory_bytes",
				Reason: pb.MissingReason_MISSING_REASON_CGROUP_NOT_FOUND,
			},
		},
	}

	if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{r0, r1}}); err != nil {
		t.Fatalf("Report: %v", err)
	}
	if _, err := env.agent.Heartbeat(rpcCtx(t), validHeartbeat(hbStart, hbSent, 0)); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}

	got := queryAll(t, env.det)
	want := &detpb.QueryResponse{
		Reports: []*detpb.ReportRow{
			{
				AgentId: "agent-a", Node: "node-a", Seq: 0,
				ObservedAt: timestamppb.New(obs0), ReceivedAt: timestamppb.New(now),
				CpuPercent: proto.Float64(0), CpuCores: proto.Uint32(0),
				MemoryBytes: proto.Uint64(0), MemoryTotalBytes: proto.Uint64(0),
				MemoryPercent: proto.Float64(0),
			},
			{
				AgentId: "agent-a", Node: "node-a", Seq: 1,
				ObservedAt: timestamppb.New(obs1), ReceivedAt: timestamppb.New(now),
			},
		},
		Interfaces: []*detpb.InterfaceRow{
			{
				ObservedAt: timestamppb.New(obs0), Node: "node-a", Iface: "eth0",
				RxBytes: proto.Uint64(0), TxBytes: proto.Uint64(0),
				RxBps: proto.Float64(0), TxBps: proto.Float64(0),
				RxErrors: proto.Uint64(0), TxErrors: proto.Uint64(0),
				RxDrops: proto.Uint64(0), TxDrops: proto.Uint64(0),
			},
			{
				ObservedAt: timestamppb.New(obs1), Node: "node-a", Iface: "eth0",
			},
		},
		Pods: []*detpb.PodRow{
			{
				ObservedAt: timestamppb.New(obs0), Node: "node-a",
				Namespace: "shop", Pod: "cart-0", PodUid: "uid-0",
				Service: "cartservice", Workload: "Deployment/cartservice",
				Phase: "Running", Ready: false, Restarts: 0,
				RxBytes: proto.Uint64(0), TxBytes: proto.Uint64(0),
				RxBps: proto.Float64(0), TxBps: proto.Float64(0),
			},
			{
				ObservedAt: timestamppb.New(obs1), Node: "node-a",
				Namespace: "shop", Pod: "cart-1", PodUid: "uid-1",
				Service: "cartservice", Workload: "Deployment/cartservice",
				Phase: "Pending", Ready: true, Restarts: 2,
			},
		},
		Containers: []*detpb.ContainerRow{
			{
				ObservedAt: timestamppb.New(obs0), Node: "node-a",
				Namespace: "shop", Pod: "cart-0", Service: "cartservice",
				Name: "server", ContainerId: "cid-0",
				CpuMillicores: proto.Float64(0), MemoryBytes: proto.Uint64(0),
			},
			{
				ObservedAt: timestamppb.New(obs1), Node: "node-a",
				Namespace: "shop", Pod: "cart-1", Service: "cartservice",
				Name: "server", ContainerId: "",
			},
		},
		Probes: []*detpb.ProbeRow{
			{
				ObservedAt: timestamppb.New(obs0), Node: "node-a",
				TargetPod: "shop/cart-0", Service: "cartservice", Source: "agent:node-a",
				Protocol: pb.ProbeProtocol_PROBE_PROTOCOL_HTTP.Enum(), Address: proto.String(""),
				Result: pb.ProbeResult_PROBE_RESULT_OK, LatencyMs: proto.Float64(0), HttpStatus: proto.Uint32(0),
			},
			{
				ObservedAt: timestamppb.New(obs1), Node: "node-a",
				TargetPod: "shop/cart-1", Service: "cartservice", Source: "agent:node-a",
				Result: pb.ProbeResult_PROBE_RESULT_NOT_APPLICABLE,
			},
		},
		NodeProbes: []*detpb.NodeProbeRow{
			{
				ObservedAt: timestamppb.New(obs0), Node: "node-a",
				TargetNode: "node-b", TargetAgentPod: "agent-b", Address: "10.0.0.2:9090",
				TcpResult: pb.ProbeResult_PROBE_RESULT_OK, TcpLatencyMs: proto.Float64(0),
				GrpcResult: pb.ProbeResult_PROBE_RESULT_OK.Enum(), GrpcLatencyMs: proto.Float64(0),
			},
			{
				ObservedAt: timestamppb.New(obs1), Node: "node-a",
				TargetNode: "node-b", TargetAgentPod: "agent-b", Address: "10.0.0.2:9090",
				TcpResult: pb.ProbeResult_PROBE_RESULT_TIMEOUT,
			},
		},
		Missing: []*detpb.MissingRow{
			{
				ObservedAt: timestamppb.New(obs0), Node: "node-a",
				Source: pb.MissingSource_MISSING_SOURCE_PROCFS, Target: "node-a",
				Field: "sample", Reason: pb.MissingReason_MISSING_REASON_FIRST_SAMPLE,
			},
			{
				ObservedAt: timestamppb.New(obs1), Node: "node-a",
				Source: pb.MissingSource_MISSING_SOURCE_CGROUP, Target: "shop/cart-1",
				Field: "memory_bytes", Reason: pb.MissingReason_MISSING_REASON_CGROUP_NOT_FOUND,
			},
		},
		Heartbeats: []*detpb.HeartbeatRow{
			{
				ReceivedAt: timestamppb.New(now), AgentId: "agent-a", Node: "node-a",
				Seq: 0, StartedAt: timestamppb.New(hbStart), SentAt: timestamppb.New(hbSent),
				SendFailures: 0, DroppedReports: 0,
			},
		},
	}

	if !proto.Equal(got, want) {
		t.Fatalf("QueryResponse mismatch:\ngot:  %v\nwant: %v", got, want)
	}
}

// TestDeduplicationViaRPC는 중복 전송·혼합 묶음·에이전트 재시작·중복 하트비트에 대한 멱등 저장을 검증한다.
func TestDeduplicationViaRPC(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 30, 0, 0, time.UTC)
	env := newTestEnv(t, now)

	r0 := validReport(now, 0)
	r1 := validReport(now.Add(5*time.Second), 1)
	batch1 := &pb.ReportBatch{Reports: []*pb.Report{r0, r1}}

	if _, err := env.agent.Report(rpcCtx(t), batch1); err != nil {
		t.Fatalf("first Report: %v", err)
	}
	if _, err := env.agent.Report(rpcCtx(t), batch1); err != nil {
		t.Fatalf("duplicate Report: %v", err)
	}

	resp := queryAll(t, env.det)
	if len(resp.Reports) != 2 || len(resp.Pods) != 2 || len(resp.Interfaces) != 2 ||
		len(resp.Containers) != 2 || len(resp.Probes) != 2 || len(resp.NodeProbes) != 2 || len(resp.Missing) != 2 {
		t.Fatalf("after duplicate batch, want 2 rows per report table, got reports=%d pods=%d interfaces=%d",
			len(resp.Reports), len(resp.Pods), len(resp.Interfaces))
	}

	// 기존 보고(r1) + 새 보고(r2) 혼합 묶음
	r2 := validReport(now.Add(10*time.Second), 2)
	if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{r1, r2}}); err != nil {
		t.Fatalf("mixed Report: %v", err)
	}
	if resp = queryAll(t, env.det); len(resp.Reports) != 3 || len(resp.Pods) != 3 {
		t.Fatalf("after mixed batch, reports=%d pods=%d, want 3, 3", len(resp.Reports), len(resp.Pods))
	}

	// 같은 agent_id, 같은 seq, 다른 observed_at (Agent 재시작)
	rRestart := validReport(now.Add(15*time.Second), 0)
	if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{rRestart}}); err != nil {
		t.Fatalf("restart Report: %v", err)
	}
	if resp = queryAll(t, env.det); len(resp.Reports) != 4 || len(resp.Pods) != 4 {
		t.Fatalf("after restart report, reports=%d pods=%d, want 4, 4", len(resp.Reports), len(resp.Pods))
	}

	// 같은 Heartbeat 2회 전송
	hb := validHeartbeat(now.Add(-time.Minute), now, 7)
	if _, err := env.agent.Heartbeat(rpcCtx(t), hb); err != nil {
		t.Fatalf("first Heartbeat: %v", err)
	}
	if _, err := env.agent.Heartbeat(rpcCtx(t), hb); err != nil {
		t.Fatalf("duplicate Heartbeat: %v", err)
	}
	if resp = queryAll(t, env.det); len(resp.Heartbeats) != 1 {
		t.Fatalf("heartbeats = %d, want 1", len(resp.Heartbeats))
	}
}

// TestStoreFailureReturnsUnavailable는 저장소 오류(배치 중간 롤백, 닫힌 DB) 시 Unavailable을 반환하는지 검증한다.
func TestStoreFailureReturnsUnavailable(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 30, 0, 0, time.UTC)

	t.Run("mid-batch trigger failure rolls back and returns Unavailable", func(t *testing.T) {
		env := newTestEnv(t, now)

		rawDB, err := sql.Open("sqlite", env.dbPath)
		if err != nil {
			t.Fatalf("sql.Open: %v", err)
		}
		_, err = rawDB.Exec(`CREATE TRIGGER fail_second_report BEFORE INSERT ON reports WHEN NEW.seq = 1 BEGIN SELECT RAISE(ABORT, 'injected'); END;`)
		_ = rawDB.Close()
		if err != nil {
			t.Fatalf("CREATE TRIGGER: %v", err)
		}

		r0 := validReport(now, 0)
		r1 := validReport(now.Add(5*time.Second), 1)
		_, err = env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{r0, r1}})
		if got := status.Code(err); got != codes.Unavailable {
			t.Fatalf("Report status = %v (%v), want Unavailable", got, err)
		}
		assertDBEmpty(t, env.det)
	})

	t.Run("closed store returns Unavailable for Report Heartbeat Query", func(t *testing.T) {
		env := newTestEnv(t, now)
		if err := env.store.Close(); err != nil {
			t.Fatalf("store.Close: %v", err)
		}

		_, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{validReport(now, 0)}})
		if got := status.Code(err); got != codes.Unavailable {
			t.Errorf("Report after Close status = %v (%v), want Unavailable", got, err)
		}

		_, err = env.agent.Heartbeat(rpcCtx(t), validHeartbeat(now.Add(-time.Minute), now, 0))
		if got := status.Code(err); got != codes.Unavailable {
			t.Errorf("Heartbeat after Close status = %v (%v), want Unavailable", got, err)
		}

		_, err = env.det.Query(rpcCtx(t), &detpb.QueryRequest{From: timestamppb.New(now)})
		if got := status.Code(err); got != codes.Unavailable {
			t.Errorf("Query after Close status = %v (%v), want Unavailable", got, err)
		}
	})
}

// TestConcurrentAgentsViaRPC는 여러 에이전트가 동시에 Report와 Heartbeat를 보내도 누락 없이 저장되는지 검증한다.
func TestConcurrentAgentsViaRPC(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 30, 0, 0, time.UTC)
	env := newTestEnv(t, now)

	const numAgents = 6
	const reportsPerAgent = 5
	const hbsPerAgent = 3

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, numAgents*(reportsPerAgent+hbsPerAgent))

	for a := 0; a < numAgents; a++ {
		wg.Add(1)
		go func(agentIdx int) {
			defer wg.Done()
			agentID := fmt.Sprintf("agent-%d", agentIdx)
			node := fmt.Sprintf("node-%d", agentIdx)
			<-start

			for i := 0; i < reportsPerAgent; i++ {
				r := validReport(now.Add(time.Duration(i)*time.Second), uint64(i))
				r.AgentId = agentID
				r.Node = node
				if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{r}}); err != nil {
					errs <- fmt.Errorf("%s report %d: %w", agentID, i, err)
				}
			}
			for i := 0; i < hbsPerAgent; i++ {
				hb := validHeartbeat(now.Add(-time.Minute), now.Add(time.Duration(i)*time.Second), uint64(i))
				hb.AgentId = agentID
				hb.Node = node
				if _, err := env.agent.Heartbeat(rpcCtx(t), hb); err != nil {
					errs <- fmt.Errorf("%s heartbeat %d: %w", agentID, i, err)
				}
			}
		}(a)
	}

	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatal(err)
	}

	resp := queryAll(t, env.det)
	if len(resp.Reports) != numAgents*reportsPerAgent {
		t.Fatalf("reports = %d, want %d", len(resp.Reports), numAgents*reportsPerAgent)
	}
	if len(resp.Heartbeats) != numAgents*hbsPerAgent {
		t.Fatalf("heartbeats = %d, want %d", len(resp.Heartbeats), numAgents*hbsPerAgent)
	}

	perNodeReports := make(map[string]int)
	for _, r := range resp.Reports {
		perNodeReports[r.Node]++
	}
	perNodeHBs := make(map[string]int)
	for _, hb := range resp.Heartbeats {
		perNodeHBs[hb.Node]++
	}
	for a := 0; a < numAgents; a++ {
		node := fmt.Sprintf("node-%d", a)
		if perNodeReports[node] != reportsPerAgent {
			t.Errorf("%s reports = %d, want %d", node, perNodeReports[node], reportsPerAgent)
		}
		if perNodeHBs[node] != hbsPerAgent {
			t.Errorf("%s heartbeats = %d, want %d", node, perNodeHBs[node], hbsPerAgent)
		}
	}
}

// TestQueryRPC는 잘못된 조회 요청 거부, [from, to)/[from, nil) 범위 필터링, 시각 오름차순 반환을 검증한다.
func TestQueryRPC(t *testing.T) {
	base := time.Date(2026, 11, 24, 4, 30, 0, 0, time.UTC)

	t.Run("invalid query requests", func(t *testing.T) {
		env := newTestEnv(t, base)
		badQueries := []struct {
			name string
			req  *detpb.QueryRequest
		}{
			{"from nil", &detpb.QueryRequest{From: nil}},
			{"from negative nanos", &detpb.QueryRequest{From: &timestamppb.Timestamp{Seconds: 1000, Nanos: -1}}},
			{"from nanos >= 1e9", &detpb.QueryRequest{From: &timestamppb.Timestamp{Seconds: 1000, Nanos: 1_000_000_000}}},
			{"from before 1677", &detpb.QueryRequest{From: &timestamppb.Timestamp{Seconds: -10_000_000_000}}},
			{"from after 2262", &detpb.QueryRequest{From: &timestamppb.Timestamp{Seconds: 10_000_000_000}}},
			{"to negative nanos", &detpb.QueryRequest{From: timestamppb.New(base), To: &timestamppb.Timestamp{Seconds: 1000, Nanos: -1}}},
			{"to nanos >= 1e9", &detpb.QueryRequest{From: timestamppb.New(base), To: &timestamppb.Timestamp{Seconds: 1000, Nanos: 1_000_000_000}}},
			{"to before 1677", &detpb.QueryRequest{From: timestamppb.New(base), To: &timestamppb.Timestamp{Seconds: -10_000_000_000}}},
			{"to after 2262", &detpb.QueryRequest{From: timestamppb.New(base), To: &timestamppb.Timestamp{Seconds: 10_000_000_000}}},
			{"from == to", &detpb.QueryRequest{From: timestamppb.New(base), To: timestamppb.New(base)}},
			{"from > to", &detpb.QueryRequest{From: timestamppb.New(base.Add(time.Second)), To: timestamppb.New(base)}},
		}
		for _, tc := range badQueries {
			t.Run(tc.name, func(t *testing.T) {
				_, err := env.det.Query(rpcCtx(t), tc.req)
				if got := status.Code(err); got != codes.InvalidArgument {
					t.Fatalf("Query status = %v (%v), want InvalidArgument", got, err)
				}
			})
		}
	})

	t.Run("range boundaries and ascending order", func(t *testing.T) {
		env := newTestEnv(t, base)
		t1 := base.Add(10 * time.Second)
		t2 := base.Add(20 * time.Second)
		t3 := base.Add(30 * time.Second)
		t4 := base.Add(40 * time.Second)

		// 시간 역순/혼합으로 전송해도 조회 시 시각 오름차순으로 돌아와야 한다.
		sendAt := func(ts time.Time, seq uint64) {
			env.clock.Store(ts.UnixNano())
			if _, err := env.agent.Report(rpcCtx(t), &pb.ReportBatch{Reports: []*pb.Report{validReport(ts, seq)}}); err != nil {
				t.Fatalf("Report seq=%d: %v", seq, err)
			}
			if _, err := env.agent.Heartbeat(rpcCtx(t), validHeartbeat(base, ts, seq)); err != nil {
				t.Fatalf("Heartbeat seq=%d: %v", seq, err)
			}
		}
		sendAt(t3, 3)
		sendAt(t1, 1)
		sendAt(t4, 4)
		sendAt(t2, 2)

		assertQueryTimes := func(t *testing.T, label string, resp *detpb.QueryResponse, want []time.Time) {
			t.Helper()
			check := func(table string, got []time.Time) {
				t.Helper()
				if len(got) != len(want) {
					t.Fatalf("%s.%s len = %d, want %d", label, table, len(got), len(want))
				}
				for i := 0; i < len(want); i++ {
					if !got[i].Equal(want[i]) {
						t.Errorf("%s.%s[%d] = %v, want %v", label, table, i, got[i], want[i])
					}
				}
			}

			reportTimes := make([]time.Time, len(resp.Reports))
			for i, r := range resp.Reports {
				reportTimes[i] = r.ObservedAt.AsTime()
			}
			check("Reports", reportTimes)

			ifaceTimes := make([]time.Time, len(resp.Interfaces))
			for i, r := range resp.Interfaces {
				ifaceTimes[i] = r.ObservedAt.AsTime()
			}
			check("Interfaces", ifaceTimes)

			podTimes := make([]time.Time, len(resp.Pods))
			for i, r := range resp.Pods {
				podTimes[i] = r.ObservedAt.AsTime()
			}
			check("Pods", podTimes)

			containerTimes := make([]time.Time, len(resp.Containers))
			for i, r := range resp.Containers {
				containerTimes[i] = r.ObservedAt.AsTime()
			}
			check("Containers", containerTimes)

			probeTimes := make([]time.Time, len(resp.Probes))
			for i, r := range resp.Probes {
				probeTimes[i] = r.ObservedAt.AsTime()
			}
			check("Probes", probeTimes)

			nodeProbeTimes := make([]time.Time, len(resp.NodeProbes))
			for i, r := range resp.NodeProbes {
				nodeProbeTimes[i] = r.ObservedAt.AsTime()
			}
			check("NodeProbes", nodeProbeTimes)

			missingTimes := make([]time.Time, len(resp.Missing))
			for i, r := range resp.Missing {
				missingTimes[i] = r.ObservedAt.AsTime()
			}
			check("Missing", missingTimes)

			hbTimes := make([]time.Time, len(resp.Heartbeats))
			for i, r := range resp.Heartbeats {
				hbTimes[i] = r.ReceivedAt.AsTime()
			}
			check("Heartbeats", hbTimes)
		}

		// [t2, t4): t2 포함, t3 포함, t4 제외
		bounded, err := env.det.Query(rpcCtx(t), &detpb.QueryRequest{
			From: timestamppb.New(t2),
			To:   timestamppb.New(t4),
		})
		if err != nil {
			t.Fatalf("Query [t2, t4): %v", err)
		}
		assertQueryTimes(t, "bounded", bounded, []time.Time{t2, t3})

		// [t2, nil): t2 이후 끝 제한 없이 전체 반환
		unbounded, err := env.det.Query(rpcCtx(t), &detpb.QueryRequest{
			From: timestamppb.New(t2),
			To:   nil,
		})
		if err != nil {
			t.Fatalf("Query [t2, nil): %v", err)
		}
		assertQueryTimes(t, "unbounded", unbounded, []time.Time{t2, t3, t4})
	})
}
