package main

import (
	"context"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/store"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// dialAgentClient는 Agent와 같은 keepalive 설정으로 테스트용 gRPC 클라이언트를 연결하고 종료 시 닫는다.
func dialAgentClient(t *testing.T, addr string) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                10 * time.Second,
			Timeout:             3 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient(%q): %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// startServe는 임의의 빈 포트에서 serve를 백그라운드로 띄우고 주소·취소 함수·오류 채널을 돌려준다.
func startServe(t *testing.T, cfg config.CollectorConfig, now func() time.Time, retInterval time.Duration) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	cfg.GRPCPort = lis.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		errCh <- serve(ctx, cfg, lis, now, retInterval)
	}()
	t.Cleanup(func() {
		cancel()
		_ = lis.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})
	return lis.Addr().String(), cancel, errCh
}

// waitForServing은 Health 상태가 SERVING이 될 때까지 주기적으로 확인하며 서버 조기 종료를 감시한다.
func waitForServing(t *testing.T, conn *grpc.ClientConn, errCh <-chan error) {
	t.Helper()
	hc := healthpb.NewHealthClient(conn)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("serve exited unexpectedly: %v", err)
		default:
		}
		rpcCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		resp, err := hc.Check(rpcCtx, &healthpb.HealthCheckRequest{})
		cancel()
		if err == nil && resp.GetStatus() == healthpb.HealthCheckResponse_SERVING {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("server did not become SERVING in time")
}

// TestServeLifecycleAndHealth는 Report·Heartbeat·Query 왕복과 종료 후 DB 데이터 보존을 검증한다.
func TestServeLifecycleAndHealth(t *testing.T) {
	now := time.Date(2026, 11, 24, 4, 30, 0, 0, time.UTC)
	dbPath := filepath.Join(t.TempDir(), "collector.db")
	cfg := config.CollectorConfig{
		DBPath:    dbPath,
		Retention: 24 * time.Hour,
	}

	addr, cancel, errCh := startServe(t, cfg, func() time.Time { return now }, time.Minute)
	conn := dialAgentClient(t, addr)
	waitForServing(t, conn, errCh)

	rpcCtx, rpcCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer rpcCancel()

	agentClient := pb.NewCollectorClient(conn)
	detClient := detpb.NewCollectorClient(conn)

	if _, err := agentClient.Report(rpcCtx, &pb.ReportBatch{
		Reports: []*pb.Report{
			{
				AgentId:    "agent-a",
				Node:       "node-a",
				Seq:        1,
				ObservedAt: timestamppb.New(now),
			},
		},
	}); err != nil {
		t.Fatalf("Report: %v", err)
	}
	if _, err := agentClient.Heartbeat(rpcCtx, &pb.Heartbeat{
		AgentId:   "agent-a",
		Node:      "node-a",
		Seq:       1,
		StartedAt: timestamppb.New(now.Add(-time.Minute)),
		SentAt:    timestamppb.New(now),
	}); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}

	qResp, err := detClient.Query(rpcCtx, &detpb.QueryRequest{
		From: timestamppb.New(now.Add(-time.Hour)),
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(qResp.Reports) != 1 || len(qResp.Heartbeats) != 1 {
		t.Fatalf("Query got reports=%d heartbeats=%d, want 1, 1", len(qResp.Reports), len(qResp.Heartbeats))
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("serve returned error on shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not shut down in time")
	}

	// 종료 시 DB가 안전하게 닫혔는지 다시 열어 확인한다.
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	persisted, err := st.Query(context.Background(), now.Add(-time.Hour), nil)
	if err != nil {
		t.Fatalf("st.Query after shutdown: %v", err)
	}
	if len(persisted.Reports) != 1 || len(persisted.Heartbeats) != 1 {
		t.Fatalf("persisted reports=%d heartbeats=%d, want 1, 1", len(persisted.Reports), len(persisted.Heartbeats))
	}
}

// TestServeTopology는 같은 gRPC 포트에서 연결 보고와 연결 조회가 왕복하는지 검증한다.
func TestServeTopology(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 30, 0, 0, time.UTC)
	cfg := config.CollectorConfig{
		DBPath:    filepath.Join(t.TempDir(), "collector.db"),
		Retention: 24 * time.Hour,
	}

	addr, _, errCh := startServe(t, cfg, func() time.Time { return now }, time.Minute)
	conn := dialAgentClient(t, addr)
	waitForServing(t, conn, errCh)

	rpcCtx, rpcCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer rpcCancel()

	if _, err := pb.NewTopologyClient(conn).ReportConnections(rpcCtx, &pb.ConnectionReport{
		AgentId:    "agent-a",
		Node:       "node-a",
		ObservedAt: timestamppb.New(now),
		Connections: []*pb.Connection{
			{Namespace: "boutique", Pod: "frontend-0", Remote: "10.96.0.10:7070", Established: 1},
		},
	}); err != nil {
		t.Fatalf("ReportConnections: %v", err)
	}

	resp, err := detpb.NewTopologyClient(conn).QueryConnections(rpcCtx, &detpb.QueryRequest{
		From: timestamppb.New(now.Add(-time.Hour)),
	})
	if err != nil {
		t.Fatalf("QueryConnections: %v", err)
	}
	if len(resp.Reports) != 1 || len(resp.Connections) != 1 {
		t.Fatalf("QueryConnections got reports=%d connections=%d, want 1, 1", len(resp.Reports), len(resp.Connections))
	}
}

// TestServeRetentionLoop는 시작 시 만료 삭제와 주기적 보존 삭제 루프가 기대대로 동작하는지 검증한다.
func TestServeRetentionLoop(t *testing.T) {
	base := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	retention := time.Hour
	dbPath := filepath.Join(t.TempDir(), "collector.db")

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	expiredAt := base.Add(-2 * time.Hour)
	validAt := base.Add(-30 * time.Minute)

	if err := st.SaveReports(context.Background(), []*pb.Report{
		{AgentId: "agent-a", Node: "node-a", Seq: 1, ObservedAt: timestamppb.New(expiredAt)},
	}, expiredAt); err != nil {
		t.Fatalf("SaveReports expired: %v", err)
	}
	if err := st.SaveReports(context.Background(), []*pb.Report{
		{AgentId: "agent-a", Node: "node-a", Seq: 2, ObservedAt: timestamppb.New(validAt)},
	}, validAt); err != nil {
		t.Fatalf("SaveReports valid: %v", err)
	}
	if err := st.SaveHeartbeat(context.Background(), &pb.Heartbeat{
		AgentId: "agent-a", Node: "node-a", Seq: 1,
		StartedAt: timestamppb.New(expiredAt), SentAt: timestamppb.New(expiredAt),
	}, expiredAt); err != nil {
		t.Fatalf("SaveHeartbeat expired: %v", err)
	}
	if err := st.SaveHeartbeat(context.Background(), &pb.Heartbeat{
		AgentId: "agent-a", Node: "node-a", Seq: 2,
		StartedAt: timestamppb.New(validAt), SentAt: timestamppb.New(validAt),
	}, validAt); err != nil {
		t.Fatalf("SaveHeartbeat valid: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("st.Close: %v", err)
	}

	var clock atomic.Int64
	clock.Store(base.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, clock.Load()).UTC() }

	cfg := config.CollectorConfig{
		DBPath:    dbPath,
		Retention: retention,
	}
	addr, cancel, errCh := startServe(t, cfg, nowFn, 50*time.Millisecond)
	conn := dialAgentClient(t, addr)
	waitForServing(t, conn, errCh)

	detClient := detpb.NewCollectorClient(conn)
	pollQuery := func(what string, cond func(*detpb.QueryResponse) bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case err := <-errCh:
				t.Fatalf("serve exited unexpectedly while waiting for %s: %v", what, err)
			default:
			}
			ctx, c := context.WithTimeout(context.Background(), 500*time.Millisecond)
			resp, err := detClient.Query(ctx, &detpb.QueryRequest{From: timestamppb.New(time.Unix(0, 0).UTC())})
			c()
			if err == nil && cond(resp) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for: %s", what)
	}

	// 시작 시 보존 삭제로 만료 데이터만 제거되고 유효 데이터는 남는다.
	pollQuery("startup retention cleanup", func(r *detpb.QueryResponse) bool {
		return len(r.Reports) == 1 && r.Reports[0].Seq == 2 &&
			len(r.Heartbeats) == 1 && r.Heartbeats[0].Seq == 2
	})

	// 시계를 보존 기간 이후로 전진시키면 주기 루프가 남은 데이터도 삭제한다.
	clock.Store(base.Add(2 * time.Hour).UnixNano())
	pollQuery("periodic retention cleanup", func(r *detpb.QueryResponse) bool {
		return len(r.Reports) == 0 && len(r.Heartbeats) == 0
	})

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("serve returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not shut down in time")
	}
}

// TestNewGRPCServerHealthStatus는 5개 gRPC 서비스 등록과 Health 상태 전이(SERVING→NOT_SERVING)를 검증한다.
func TestNewGRPCServerHealthStatus(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "collector.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	gs, hs := newGRPCServer(st, func() time.Time { return time.Now().UTC() })
	if gs == nil || hs == nil {
		t.Fatal("newGRPCServer returned nil")
	}

	info := gs.GetServiceInfo()
	for _, svc := range []string{
		"agent.Collector", "detection.Collector",
		"agent.Topology", "detection.Topology",
		"grpc.health.v1.Health",
	} {
		if _, ok := info[svc]; !ok {
			t.Errorf("service %q is not registered on gRPC server", svc)
		}
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	conn := dialAgentClient(t, lis.Addr().String())
	hc := healthpb.NewHealthClient(conn)

	check := func(want healthpb.HealthCheckResponse_ServingStatus) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		resp, err := hc.Check(ctx, &healthpb.HealthCheckRequest{})
		if err != nil {
			t.Fatalf("Health/Check: %v", err)
		}
		if resp.GetStatus() != want {
			t.Errorf("Health/Check status = %v, want %v", resp.GetStatus(), want)
		}
	}

	check(healthpb.HealthCheckResponse_SERVING)
	hs.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	check(healthpb.HealthCheckResponse_NOT_SERVING)
}
