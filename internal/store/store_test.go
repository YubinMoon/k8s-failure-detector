package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

var allTables = []string{
	"reports",
	"interfaces",
	"pods",
	"containers",
	"probes",
	"node_probes",
	"missing",
	"heartbeats",
	"connection_reports",
	"connections",
	"connection_missing",
}

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "collector.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st, dbPath
}

func openRawDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

func countTableRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM "%s"`, table)).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func assertReportTableCounts(t *testing.T, resp *detpb.QueryResponse, want int) {
	t.Helper()
	counts := map[string]int{
		"reports":     len(resp.GetReports()),
		"interfaces":  len(resp.GetInterfaces()),
		"pods":        len(resp.GetPods()),
		"containers":  len(resp.GetContainers()),
		"probes":      len(resp.GetProbes()),
		"node_probes": len(resp.GetNodeProbes()),
		"missing":     len(resp.GetMissing()),
	}
	for tbl, got := range counts {
		if got != want {
			t.Errorf("%s rows = %d, want %d", tbl, got, want)
		}
	}
}

func assertTableCounts(t *testing.T, resp *detpb.QueryResponse, want int) {
	t.Helper()
	assertReportTableCounts(t, resp, want)
	if got := len(resp.GetHeartbeats()); got != want {
		t.Errorf("heartbeats rows = %d, want %d", got, want)
	}
}

func makeSampleReport(agentID, node string, seq uint64, observedAt time.Time, targetPod string) *pb.Report {
	return &pb.Report{
		AgentId:    agentID,
		Node:       node,
		Seq:        seq,
		ObservedAt: timestamppb.New(observedAt),
		NodeMetrics: &pb.NodeMetrics{
			CpuPercent:       proto.Float64(15.5),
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
				Pod:       "app-0",
				PodUid:    "uid-0",
				Service:   "app",
				Workload:  "Deployment/app",
				Phase:     "Running",
				Ready:     true,
				Restarts:  0,
				Network: &pb.PodNetwork{
					RxBytes: proto.Uint64(300),
					TxBytes: proto.Uint64(400),
					RxBps:   proto.Float64(30.5),
					TxBps:   proto.Float64(40.5),
				},
				Containers: []*pb.ContainerMetrics{
					{
						Name:          "main",
						ContainerId:   "cid-0",
						CpuMillicores: proto.Float64(50.0),
						MemoryBytes:   proto.Uint64(512),
					},
				},
			},
		},
		Probes: []*pb.Probe{
			{
				TargetPod:  targetPod,
				Service:    "app",
				Source:     "agent:" + node,
				Protocol:   pb.ProbeProtocol_PROBE_PROTOCOL_HTTP.Enum(),
				Address:    proto.String("10.0.0.10:8080"),
				Result:     pb.ProbeResult_PROBE_RESULT_OK,
				LatencyMs:  proto.Float64(2.5),
				HttpStatus: proto.Uint32(200),
			},
		},
		NodeProbes: []*pb.NodeProbe{
			{
				TargetNode:     "node-peer",
				TargetAgentPod: "agent-peer",
				Address:        "10.0.1.2:9000",
				Tcp: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(1.25),
				},
				Grpc: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(3.75),
				},
			},
		},
		Missing: []*pb.Missing{
			{
				Source: pb.MissingSource_MISSING_SOURCE_PROCFS,
				Target: node,
				Field:  "rx_bps",
				Reason: pb.MissingReason_MISSING_REASON_FIRST_SAMPLE,
			},
		},
	}
}

func makeSampleHeartbeat(agentID, node string, seq uint64, startedAt, sentAt time.Time) *pb.Heartbeat {
	return &pb.Heartbeat{
		AgentId:        agentID,
		Node:           node,
		Seq:            seq,
		StartedAt:      timestamppb.New(startedAt),
		SentAt:         timestamppb.New(sentAt),
		SendFailures:   1,
		DroppedReports: 2,
	}
}

// DB를 닫았다가 다시 열어도 저장된 보고와 하트비트가 유지되고 잘못된 경로는 오류를 내는지 검증한다.
func TestOpenReopenPersistence(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "collector.db")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", dbPath, err)
	}

	obsAt := time.Date(2026, 11, 24, 1, 0, 0, 123456789, time.UTC)
	recAt := time.Date(2026, 11, 24, 1, 0, 1, 987654321, time.UTC)
	startedAt := time.Date(2026, 11, 24, 0, 50, 0, 111222333, time.UTC)
	sentAt := time.Date(2026, 11, 24, 1, 0, 1, 444555666, time.UTC)

	report := makeSampleReport("agent-a", "node-a", 1, obsAt, "default/app-0")
	hb := makeSampleHeartbeat("agent-a", "node-a", 1, startedAt, sentAt)

	if err := st.SaveReports(ctx, []*pb.Report{report}, recAt); err != nil {
		t.Fatalf("SaveReports: %v", err)
	}
	if err := st.SaveHeartbeat(ctx, hb, recAt); err != nil {
		t.Fatalf("SaveHeartbeat: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() {
		_ = reopened.Close()
	})

	resp, err := reopened.Query(ctx, obsAt.Add(-time.Minute), nil)
	if err != nil {
		t.Fatalf("Query after reopen: %v", err)
	}
	assertTableCounts(t, resp, 1)

	if resp.Reports[0].GetAgentId() != "agent-a" || resp.Reports[0].GetSeq() != 1 {
		t.Errorf("unexpected report after reopen: %+v", resp.Reports[0])
	}
	if resp.Heartbeats[0].GetAgentId() != "agent-a" || resp.Heartbeats[0].GetSeq() != 1 {
		t.Errorf("unexpected heartbeat after reopen: %+v", resp.Heartbeats[0])
	}

	if badStore, err := Open("/nonexistent/dir/collector.db"); err == nil {
		_ = badStore.Close()
		t.Fatal("expected error when opening path in nonexistent directory, got nil")
	}
}

// Open 시 8개 테이블과 각 테이블의 기준 시각 색인이 SQLite에 생성되는지 검증한다.
func TestSchemaTablesAndIndexes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "collector.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db := openRawDB(t, dbPath)

	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatalf("query sqlite_master tables: %v", err)
	}
	defer func() { _ = rows.Close() }()

	gotTables := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		gotTables[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate tables: %v", err)
	}

	for _, tbl := range allTables {
		if !gotTables[tbl] {
			t.Errorf("missing table %q in sqlite_master", tbl)
		}
	}

	wantTimeCol := map[string]string{
		"reports":     "observed_at",
		"interfaces":  "observed_at",
		"pods":        "observed_at",
		"containers":  "observed_at",
		"probes":      "observed_at",
		"node_probes": "observed_at",
		"missing":     "observed_at",
		"heartbeats":  "received_at",

		"connection_reports": "observed_at",
		"connections":        "observed_at",
		"connection_missing": "observed_at",
	}

	for tbl, col := range wantTimeCol {
		idxRows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = ?`, tbl)
		if err != nil {
			t.Fatalf("query indexes for %s: %v", tbl, err)
		}

		var idxNames []string
		for idxRows.Next() {
			var idxName string
			if err := idxRows.Scan(&idxName); err != nil {
				_ = idxRows.Close()
				t.Fatalf("scan index name for %s: %v", tbl, err)
			}
			idxNames = append(idxNames, idxName)
		}
		if err := idxRows.Err(); err != nil {
			_ = idxRows.Close()
			t.Fatalf("iterate indexes for %s: %v", tbl, err)
		}
		_ = idxRows.Close()

		found := false
		for _, idxName := range idxNames {
			quoted := `"` + strings.ReplaceAll(idxName, `"`, `""`) + `"`
			infoRows, err := db.Query(fmt.Sprintf(`PRAGMA index_info(%s)`, quoted))
			if err != nil {
				t.Fatalf("PRAGMA index_info(%s): %v", idxName, err)
			}
			for infoRows.Next() {
				var seqno, cid int
				var colName string
				if err := infoRows.Scan(&seqno, &cid, &colName); err != nil {
					_ = infoRows.Close()
					t.Fatalf("scan index_info(%s): %v", idxName, err)
				}
				if seqno == 0 && colName == col {
					found = true
				}
			}
			if err := infoRows.Err(); err != nil {
				_ = infoRows.Close()
				t.Fatalf("iterate index_info(%s): %v", idxName, err)
			}
			_ = infoRows.Close()
		}
		if !found {
			t.Errorf("table %q missing index on %q in sqlite_master", tbl, col)
		}
	}
}

// 모든 필드가 채워진 보고와 하트비트를 저장·조회했을 때 전체 8개 테이블 값이 정확히 왕복하는지 검증한다.
func TestSaveAndQueryFullReport(t *testing.T) {
	ctx := context.Background()
	st, _ := openTestStore(t)

	obs1 := time.Date(2026, 11, 24, 2, 3, 4, 123456789, time.UTC)
	obs2 := time.Date(2026, 11, 24, 2, 3, 9, 234567891, time.UTC)
	recReport := time.Date(2026, 11, 24, 2, 3, 10, 345678912, time.UTC)
	hbStarted := time.Date(2026, 11, 24, 2, 0, 0, 456789123, time.UTC)
	hbSent := time.Date(2026, 11, 24, 2, 3, 10, 567891234, time.UTC)
	hbRec := time.Date(2026, 11, 24, 2, 3, 10, 678912345, time.UTC)

	fullReport := &pb.Report{
		AgentId:    "agent-node1",
		Node:       "node-1",
		Seq:        42,
		ObservedAt: timestamppb.New(obs1),
		NodeMetrics: &pb.NodeMetrics{
			CpuPercent:       proto.Float64(42.5),
			CpuCores:         proto.Uint32(8),
			MemoryBytes:      proto.Uint64(4_000_000_000),
			MemoryTotalBytes: proto.Uint64(16_000_000_000),
			MemoryPercent:    proto.Float64(25.0),
			Network: []*pb.InterfaceMetrics{
				{
					Iface:    "eth0",
					RxBytes:  proto.Uint64(1000),
					TxBytes:  proto.Uint64(2000),
					RxBps:    proto.Float64(100.25),
					TxBps:    proto.Float64(200.5),
					RxErrors: proto.Uint64(1),
					TxErrors: proto.Uint64(2),
					RxDrops:  proto.Uint64(3),
					TxDrops:  proto.Uint64(4),
				},
				{
					Iface:    "ens5",
					RxBytes:  proto.Uint64(5000),
					TxBytes:  proto.Uint64(6000),
					RxBps:    proto.Float64(500.75),
					TxBps:    proto.Float64(600.125),
					RxErrors: proto.Uint64(0),
					TxErrors: proto.Uint64(0),
					RxDrops:  proto.Uint64(5),
					TxDrops:  proto.Uint64(6),
				},
			},
		},
		Pods: []*pb.PodMetrics{
			{
				Namespace: "shop",
				Pod:       "cart-1",
				PodUid:    "uid-cart-1",
				Service:   "cartservice",
				Workload:  "Deployment/cartservice",
				Phase:     "Running",
				Ready:     true,
				Restarts:  2,
				Network: &pb.PodNetwork{
					RxBytes: proto.Uint64(1111),
					TxBytes: proto.Uint64(2222),
					RxBps:   proto.Float64(11.5),
					TxBps:   proto.Float64(22.5),
				},
				Containers: []*pb.ContainerMetrics{
					{
						Name:               "server",
						ContainerId:        "containerd://abc",
						CpuMillicores:      proto.Float64(125.5),
						MemoryBytes:        proto.Uint64(268_435_456),
						CpuLimitMillicores: proto.Float64(200),
					},
				},
			},
			{
				Namespace: "kube-system",
				Pod:       "proxy-1",
				PodUid:    "uid-proxy-1",
				Service:   "kube-proxy",
				Workload:  "DaemonSet/kube-proxy",
				Phase:     "Running",
				Ready:     true,
				Restarts:  0,
				Network:   nil, // hostNetwork 파드라 파드별 네트워크 지표가 없다.
				Containers: []*pb.ContainerMetrics{
					{
						Name:          "proxy",
						ContainerId:   "containerd://def",
						CpuMillicores: proto.Float64(30.25),
						MemoryBytes:   proto.Uint64(67_108_864),
					},
				},
			},
		},
		Probes: []*pb.Probe{
			{
				TargetPod:  "shop/cart-1",
				Service:    "cartservice",
				Source:     "agent:node-1",
				Protocol:   pb.ProbeProtocol_PROBE_PROTOCOL_GRPC.Enum(),
				Address:    proto.String("10.1.0.5:7070"),
				Result:     pb.ProbeResult_PROBE_RESULT_OK,
				LatencyMs:  proto.Float64(4.25),
				HttpStatus: nil,
			},
			{
				TargetPod:  "shop/pay-1",
				Service:    "paymentservice",
				Source:     "agent:node-1",
				Protocol:   pb.ProbeProtocol_PROBE_PROTOCOL_HTTP.Enum(),
				Address:    proto.String("10.1.0.6:8080"),
				Result:     pb.ProbeResult_PROBE_RESULT_HTTP_ERROR,
				LatencyMs:  nil,
				HttpStatus: proto.Uint32(503),
			},
		},
		NodeProbes: []*pb.NodeProbe{
			{
				TargetNode:     "node-2",
				TargetAgentPod: "agent-node2",
				Address:        "10.0.0.2:9000",
				Tcp: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(0.875),
				},
				Grpc: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(2.125),
				},
			},
			{
				TargetNode:     "node-3",
				TargetAgentPod: "agent-node3",
				Address:        "10.0.0.3:9000",
				Tcp: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_TIMEOUT,
					LatencyMs: nil,
				},
				Grpc: nil,
			},
		},
		Missing: []*pb.Missing{
			{
				Source: pb.MissingSource_MISSING_SOURCE_CGROUP,
				Target: "shop/cart-1",
				Field:  "cpu_millicores",
				Reason: pb.MissingReason_MISSING_REASON_READ_ERROR,
			},
			{
				Source: pb.MissingSource_MISSING_SOURCE_POD_NETNS,
				Target: "kube-system/proxy-1",
				Field:  "rx_bytes",
				Reason: pb.MissingReason_MISSING_REASON_COUNTER_RESET,
			},
		},
	}

	nilNodeMetricsReport := &pb.Report{
		AgentId:     "agent-node1",
		Node:        "node-1",
		Seq:         43,
		ObservedAt:  timestamppb.New(obs2),
		NodeMetrics: nil,
	}

	hb := &pb.Heartbeat{
		AgentId:        "agent-node1",
		Node:           "node-1",
		Seq:            7,
		StartedAt:      timestamppb.New(hbStarted),
		SentAt:         timestamppb.New(hbSent),
		SendFailures:   3,
		DroppedReports: 1,
	}

	if err := st.SaveReports(ctx, []*pb.Report{fullReport, nilNodeMetricsReport}, recReport); err != nil {
		t.Fatalf("SaveReports: %v", err)
	}
	if err := st.SaveHeartbeat(ctx, hb, hbRec); err != nil {
		t.Fatalf("SaveHeartbeat: %v", err)
	}

	resp, err := st.Query(ctx, obs1, nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}

	wantResp := &detpb.QueryResponse{
		Reports: []*detpb.ReportRow{
			{
				AgentId:          "agent-node1",
				Node:             "node-1",
				Seq:              42,
				ObservedAt:       timestamppb.New(obs1),
				ReceivedAt:       timestamppb.New(recReport),
				CpuPercent:       proto.Float64(42.5),
				CpuCores:         proto.Uint32(8),
				MemoryBytes:      proto.Uint64(4_000_000_000),
				MemoryTotalBytes: proto.Uint64(16_000_000_000),
				MemoryPercent:    proto.Float64(25.0),
			},
			{
				AgentId:    "agent-node1",
				Node:       "node-1",
				Seq:        43,
				ObservedAt: timestamppb.New(obs2),
				ReceivedAt: timestamppb.New(recReport),
			},
		},
		Interfaces: []*detpb.InterfaceRow{
			{
				ObservedAt: timestamppb.New(obs1),
				Node:       "node-1",
				Iface:      "eth0",
				RxBytes:    proto.Uint64(1000),
				TxBytes:    proto.Uint64(2000),
				RxBps:      proto.Float64(100.25),
				TxBps:      proto.Float64(200.5),
				RxErrors:   proto.Uint64(1),
				TxErrors:   proto.Uint64(2),
				RxDrops:    proto.Uint64(3),
				TxDrops:    proto.Uint64(4),
			},
			{
				ObservedAt: timestamppb.New(obs1),
				Node:       "node-1",
				Iface:      "ens5",
				RxBytes:    proto.Uint64(5000),
				TxBytes:    proto.Uint64(6000),
				RxBps:      proto.Float64(500.75),
				TxBps:      proto.Float64(600.125),
				RxErrors:   proto.Uint64(0),
				TxErrors:   proto.Uint64(0),
				RxDrops:    proto.Uint64(5),
				TxDrops:    proto.Uint64(6),
			},
		},
		Pods: []*detpb.PodRow{
			{
				ObservedAt: timestamppb.New(obs1),
				Node:       "node-1",
				Namespace:  "shop",
				Pod:        "cart-1",
				PodUid:     "uid-cart-1",
				Service:    "cartservice",
				Workload:   "Deployment/cartservice",
				Phase:      "Running",
				Ready:      true,
				Restarts:   2,
				RxBytes:    proto.Uint64(1111),
				TxBytes:    proto.Uint64(2222),
				RxBps:      proto.Float64(11.5),
				TxBps:      proto.Float64(22.5),
			},
			{
				ObservedAt: timestamppb.New(obs1),
				Node:       "node-1",
				Namespace:  "kube-system",
				Pod:        "proxy-1",
				PodUid:     "uid-proxy-1",
				Service:    "kube-proxy",
				Workload:   "DaemonSet/kube-proxy",
				Phase:      "Running",
				Ready:      true,
				Restarts:   0,
			},
		},
		Containers: []*detpb.ContainerRow{
			{
				ObservedAt:         timestamppb.New(obs1),
				Node:               "node-1",
				Namespace:          "shop",
				Pod:                "cart-1",
				Service:            "cartservice",
				Name:               "server",
				ContainerId:        "containerd://abc",
				CpuMillicores:      proto.Float64(125.5),
				MemoryBytes:        proto.Uint64(268_435_456),
				CpuLimitMillicores: proto.Float64(200),
			},
			{
				ObservedAt:    timestamppb.New(obs1),
				Node:          "node-1",
				Namespace:     "kube-system",
				Pod:           "proxy-1",
				Service:       "kube-proxy",
				Name:          "proxy",
				ContainerId:   "containerd://def",
				CpuMillicores: proto.Float64(30.25),
				MemoryBytes:   proto.Uint64(67_108_864),
			},
		},
		Probes: []*detpb.ProbeRow{
			{
				ObservedAt: timestamppb.New(obs1),
				Node:       "node-1",
				TargetPod:  "shop/cart-1",
				Service:    "cartservice",
				Source:     "agent:node-1",
				Protocol:   pb.ProbeProtocol_PROBE_PROTOCOL_GRPC.Enum(),
				Address:    proto.String("10.1.0.5:7070"),
				Result:     pb.ProbeResult_PROBE_RESULT_OK,
				LatencyMs:  proto.Float64(4.25),
				HttpStatus: nil,
			},
			{
				ObservedAt: timestamppb.New(obs1),
				Node:       "node-1",
				TargetPod:  "shop/pay-1",
				Service:    "paymentservice",
				Source:     "agent:node-1",
				Protocol:   pb.ProbeProtocol_PROBE_PROTOCOL_HTTP.Enum(),
				Address:    proto.String("10.1.0.6:8080"),
				Result:     pb.ProbeResult_PROBE_RESULT_HTTP_ERROR,
				LatencyMs:  nil,
				HttpStatus: proto.Uint32(503),
			},
		},
		NodeProbes: []*detpb.NodeProbeRow{
			{
				ObservedAt:     timestamppb.New(obs1),
				Node:           "node-1",
				TargetNode:     "node-2",
				TargetAgentPod: "agent-node2",
				Address:        "10.0.0.2:9000",
				TcpResult:      pb.ProbeResult_PROBE_RESULT_OK,
				TcpLatencyMs:   proto.Float64(0.875),
				GrpcResult:     pb.ProbeResult_PROBE_RESULT_OK.Enum(),
				GrpcLatencyMs:  proto.Float64(2.125),
			},
			{
				ObservedAt:     timestamppb.New(obs1),
				Node:           "node-1",
				TargetNode:     "node-3",
				TargetAgentPod: "agent-node3",
				Address:        "10.0.0.3:9000",
				TcpResult:      pb.ProbeResult_PROBE_RESULT_TIMEOUT,
				TcpLatencyMs:   nil,
				GrpcResult:     nil,
				GrpcLatencyMs:  nil,
			},
		},
		Missing: []*detpb.MissingRow{
			{
				ObservedAt: timestamppb.New(obs1),
				Node:       "node-1",
				Source:     pb.MissingSource_MISSING_SOURCE_CGROUP,
				Target:     "shop/cart-1",
				Field:      "cpu_millicores",
				Reason:     pb.MissingReason_MISSING_REASON_READ_ERROR,
			},
			{
				ObservedAt: timestamppb.New(obs1),
				Node:       "node-1",
				Source:     pb.MissingSource_MISSING_SOURCE_POD_NETNS,
				Target:     "kube-system/proxy-1",
				Field:      "rx_bytes",
				Reason:     pb.MissingReason_MISSING_REASON_COUNTER_RESET,
			},
		},
		Heartbeats: []*detpb.HeartbeatRow{
			{
				ReceivedAt:     timestamppb.New(hbRec),
				AgentId:        "agent-node1",
				Node:           "node-1",
				Seq:            7,
				StartedAt:      timestamppb.New(hbStarted),
				SentAt:         timestamppb.New(hbSent),
				SendFailures:   3,
				DroppedReports: 1,
			},
		},
	}

	if !proto.Equal(resp, wantResp) {
		t.Fatalf("QueryResponse mismatch:\ngot:  %v\nwant: %v", resp, wantResp)
	}
}

// 누락된 값(nil/SQL NULL)과 명시적 0·빈 문자열이 구분되고 enum이 INTEGER로 저장되는지 검증한다.
func TestNullVsZeroAndEnumStorage(t *testing.T) {
	ctx := context.Background()
	st, dbPath := openTestStore(t)

	obsA := time.Date(2026, 11, 24, 3, 0, 0, 100, time.UTC)
	obsB := time.Date(2026, 11, 24, 3, 0, 1, 200, time.UTC)
	recAt := time.Date(2026, 11, 24, 3, 0, 2, 300, time.UTC)

	reportA := &pb.Report{
		AgentId:     "agent-a",
		Node:        "node-a",
		Seq:         1,
		ObservedAt:  timestamppb.New(obsA),
		NodeMetrics: &pb.NodeMetrics{Network: []*pb.InterfaceMetrics{{Iface: "eth0"}}},
		Pods: []*pb.PodMetrics{
			{
				Namespace:  "default",
				Pod:        "pod-a",
				PodUid:     "uid-a",
				Service:    "svc-a",
				Workload:   "Deployment/svc-a",
				Phase:      "Pending",
				Ready:      false,
				Restarts:   0,
				Network:    &pb.PodNetwork{},
				Containers: []*pb.ContainerMetrics{{Name: "c-a", ContainerId: ""}},
			},
		},
		Probes: []*pb.Probe{
			{
				TargetPod: "default/pod-a",
				Service:   "svc-a",
				Source:    "agent:node-a",
				Result:    pb.ProbeResult_PROBE_RESULT_TIMEOUT,
			},
		},
		NodeProbes: []*pb.NodeProbe{
			{
				TargetNode:     "node-b",
				TargetAgentPod: "agent-b",
				Address:        "10.0.0.2:9000",
				Tcp:            &pb.ProbeOutcome{Result: pb.ProbeResult_PROBE_RESULT_REFUSED},
				Grpc:           nil,
			},
		},
		Missing: []*pb.Missing{
			{
				Source: pb.MissingSource_MISSING_SOURCE_PROCFS,
				Target: "node-a",
				Field:  "cpu_percent",
				Reason: pb.MissingReason_MISSING_REASON_FIRST_SAMPLE,
			},
		},
	}

	reportB := &pb.Report{
		AgentId:    "agent-b",
		Node:       "node-b",
		Seq:        2,
		ObservedAt: timestamppb.New(obsB),
		NodeMetrics: &pb.NodeMetrics{
			CpuPercent:       proto.Float64(0.0),
			CpuCores:         proto.Uint32(0),
			MemoryBytes:      proto.Uint64(0),
			MemoryTotalBytes: proto.Uint64(0),
			MemoryPercent:    proto.Float64(0.0),
			Network: []*pb.InterfaceMetrics{
				{
					Iface:    "eth0",
					RxBytes:  proto.Uint64(0),
					TxBytes:  proto.Uint64(0),
					RxBps:    proto.Float64(0.0),
					TxBps:    proto.Float64(0.0),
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
				Pod:       "pod-b",
				PodUid:    "uid-b",
				Service:   "svc-b",
				Workload:  "Deployment/svc-b",
				Phase:     "Running",
				Ready:     true,
				Restarts:  0,
				Network: &pb.PodNetwork{
					RxBytes: proto.Uint64(0),
					TxBytes: proto.Uint64(0),
					RxBps:   proto.Float64(0.0),
					TxBps:   proto.Float64(0.0),
				},
				Containers: []*pb.ContainerMetrics{
					{
						Name:               "c-b",
						ContainerId:        "cid-b",
						CpuMillicores:      proto.Float64(0.0),
						MemoryBytes:        proto.Uint64(0),
						CpuLimitMillicores: proto.Float64(0.0),
					},
				},
			},
		},
		Probes: []*pb.Probe{
			{
				TargetPod:  "default/pod-b",
				Service:    "svc-b",
				Source:     "agent:node-b",
				Protocol:   pb.ProbeProtocol_PROBE_PROTOCOL_HTTP.Enum(),
				Address:    proto.String(""),
				Result:     pb.ProbeResult_PROBE_RESULT_OK,
				LatencyMs:  proto.Float64(0.0),
				HttpStatus: proto.Uint32(0),
			},
		},
		NodeProbes: []*pb.NodeProbe{
			{
				TargetNode:     "node-a",
				TargetAgentPod: "agent-a",
				Address:        "10.0.0.1:9000",
				Tcp: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(0.0),
				},
				Grpc: &pb.ProbeOutcome{
					Result:    pb.ProbeResult_PROBE_RESULT_OK,
					LatencyMs: proto.Float64(0.0),
				},
			},
		},
		Missing: []*pb.Missing{
			{
				Source: pb.MissingSource_MISSING_SOURCE_CGROUP,
				Target: "default/pod-b",
				Field:  "cpu_millicores",
				Reason: pb.MissingReason_MISSING_REASON_CGROUP_NOT_FOUND,
			},
		},
	}

	if err := st.SaveReports(ctx, []*pb.Report{reportA, reportB}, recAt); err != nil {
		t.Fatalf("SaveReports: %v", err)
	}

	resp, err := st.Query(ctx, obsA, nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Reports) != 2 || len(resp.Interfaces) != 2 || len(resp.Pods) != 2 ||
		len(resp.Containers) != 2 || len(resp.Probes) != 2 || len(resp.NodeProbes) != 2 || len(resp.Missing) != 2 {
		t.Fatalf("unexpected row counts: %+v", resp)
	}

	// Query로 읽은 Report A: 모든 선택적 포인터는 nil이어야 한다.
	rA := resp.Reports[0]
	if rA.CpuPercent != nil || rA.CpuCores != nil || rA.MemoryBytes != nil || rA.MemoryTotalBytes != nil || rA.MemoryPercent != nil {
		t.Errorf("report A optional fields want nil, got %+v", rA)
	}
	iA := resp.Interfaces[0]
	if iA.RxBytes != nil || iA.TxBytes != nil || iA.RxBps != nil || iA.TxBps != nil ||
		iA.RxErrors != nil || iA.TxErrors != nil || iA.RxDrops != nil || iA.TxDrops != nil {
		t.Errorf("interface A optional fields want nil, got %+v", iA)
	}
	pA := resp.Pods[0]
	if pA.Ready || pA.Restarts != 0 || pA.RxBytes != nil || pA.TxBytes != nil || pA.RxBps != nil || pA.TxBps != nil {
		t.Errorf("pod A want ready=false, restarts=0, nil network fields, got %+v", pA)
	}
	cA := resp.Containers[0]
	if cA.CpuMillicores != nil || cA.MemoryBytes != nil || cA.CpuLimitMillicores != nil {
		t.Errorf("container A optional fields want nil, got %+v", cA)
	}
	prA := resp.Probes[0]
	if prA.Protocol != nil || prA.Address != nil || prA.LatencyMs != nil || prA.HttpStatus != nil {
		t.Errorf("probe A optional fields want nil, got %+v", prA)
	}
	npA := resp.NodeProbes[0]
	if npA.TcpLatencyMs != nil || npA.GrpcResult != nil || npA.GrpcLatencyMs != nil {
		t.Errorf("node_probe A optional fields want nil, got %+v", npA)
	}

	// Query로 읽은 Report B: 모든 선택적 포인터는 nil이 아니며 명시적 0 또는 ""이어야 한다.
	rB := resp.Reports[1]
	if rB.CpuPercent == nil || *rB.CpuPercent != 0 ||
		rB.CpuCores == nil || *rB.CpuCores != 0 ||
		rB.MemoryBytes == nil || *rB.MemoryBytes != 0 ||
		rB.MemoryTotalBytes == nil || *rB.MemoryTotalBytes != 0 ||
		rB.MemoryPercent == nil || *rB.MemoryPercent != 0 {
		t.Errorf("report B optional fields want non-nil 0, got %+v", rB)
	}
	iB := resp.Interfaces[1]
	if iB.RxBytes == nil || *iB.RxBytes != 0 ||
		iB.TxBytes == nil || *iB.TxBytes != 0 ||
		iB.RxBps == nil || *iB.RxBps != 0 ||
		iB.TxBps == nil || *iB.TxBps != 0 ||
		iB.RxErrors == nil || *iB.RxErrors != 0 ||
		iB.TxErrors == nil || *iB.TxErrors != 0 ||
		iB.RxDrops == nil || *iB.RxDrops != 0 ||
		iB.TxDrops == nil || *iB.TxDrops != 0 {
		t.Errorf("interface B optional fields want non-nil 0, got %+v", iB)
	}
	pB := resp.Pods[1]
	if !pB.Ready || pB.Restarts != 0 ||
		pB.RxBytes == nil || *pB.RxBytes != 0 ||
		pB.TxBytes == nil || *pB.TxBytes != 0 ||
		pB.RxBps == nil || *pB.RxBps != 0 ||
		pB.TxBps == nil || *pB.TxBps != 0 {
		t.Errorf("pod B want ready=true and non-nil 0 network fields, got %+v", pB)
	}
	cB := resp.Containers[1]
	if cB.CpuMillicores == nil || *cB.CpuMillicores != 0 ||
		cB.MemoryBytes == nil || *cB.MemoryBytes != 0 ||
		cB.CpuLimitMillicores == nil || *cB.CpuLimitMillicores != 0 {
		t.Errorf("container B optional fields want non-nil 0, got %+v", cB)
	}
	prB := resp.Probes[1]
	if prB.Protocol == nil || *prB.Protocol != pb.ProbeProtocol_PROBE_PROTOCOL_HTTP ||
		prB.Address == nil || *prB.Address != "" ||
		prB.LatencyMs == nil || *prB.LatencyMs != 0 ||
		prB.HttpStatus == nil || *prB.HttpStatus != 0 {
		t.Errorf("probe B optional fields want non-nil zero/empty, got %+v", prB)
	}
	npB := resp.NodeProbes[1]
	if npB.TcpLatencyMs == nil || *npB.TcpLatencyMs != 0 ||
		npB.GrpcResult == nil || *npB.GrpcResult != pb.ProbeResult_PROBE_RESULT_OK ||
		npB.GrpcLatencyMs == nil || *npB.GrpcLatencyMs != 0 {
		t.Errorf("node_probe B optional fields want non-nil 0/OK, got %+v", npB)
	}

	// SQLite에 실제로 SQL NULL과 0/0.0/"" 그리고 INTEGER enum이 저장됐는지 직접 확인한다.
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db := openRawDB(t, dbPath)

	var cpuPct, memPct sql.NullFloat64
	var cpuCores, memBytes, memTotal sql.NullInt64
	if err := db.QueryRow(`SELECT cpu_percent, cpu_cores, memory_bytes, memory_total_bytes, memory_percent FROM reports WHERE seq = 1`).
		Scan(&cpuPct, &cpuCores, &memBytes, &memTotal, &memPct); err != nil {
		t.Fatalf("select report A sql: %v", err)
	}
	if cpuPct.Valid || cpuCores.Valid || memBytes.Valid || memTotal.Valid || memPct.Valid {
		t.Errorf("report A SQLite columns must be NULL: %+v %+v %+v %+v %+v", cpuPct, cpuCores, memBytes, memTotal, memPct)
	}

	if err := db.QueryRow(`SELECT cpu_percent, cpu_cores, memory_bytes, memory_total_bytes, memory_percent FROM reports WHERE seq = 2`).
		Scan(&cpuPct, &cpuCores, &memBytes, &memTotal, &memPct); err != nil {
		t.Fatalf("select report B sql: %v", err)
	}
	if !cpuPct.Valid || cpuPct.Float64 != 0 ||
		!cpuCores.Valid || cpuCores.Int64 != 0 ||
		!memBytes.Valid || memBytes.Int64 != 0 ||
		!memTotal.Valid || memTotal.Int64 != 0 ||
		!memPct.Valid || memPct.Float64 != 0 {
		t.Errorf("report B SQLite columns must be 0: %+v %+v %+v %+v %+v", cpuPct, cpuCores, memBytes, memTotal, memPct)
	}

	var pProtocol sql.NullInt64
	var pAddr sql.NullString
	var pLatency sql.NullFloat64
	var pStatus sql.NullInt64
	var pResultType string
	var pResultVal int64
	if err := db.QueryRow(`SELECT protocol, address, typeof(result), result, latency_ms, http_status FROM probes WHERE target_pod = 'default/pod-a'`).
		Scan(&pProtocol, &pAddr, &pResultType, &pResultVal, &pLatency, &pStatus); err != nil {
		t.Fatalf("select probe A sql: %v", err)
	}
	if pProtocol.Valid || pAddr.Valid || pLatency.Valid || pStatus.Valid {
		t.Errorf("probe A optional columns must be NULL: %+v %+v %+v %+v", pProtocol, pAddr, pLatency, pStatus)
	}
	if pResultType != "integer" || pResultVal != int64(pb.ProbeResult_PROBE_RESULT_TIMEOUT) {
		t.Errorf("probe A result = (%s, %d), want (integer, %d)", pResultType, pResultVal, pb.ProbeResult_PROBE_RESULT_TIMEOUT)
	}

	var pProtoType string
	if err := db.QueryRow(`SELECT typeof(protocol), protocol, address, typeof(result), result, latency_ms, http_status FROM probes WHERE target_pod = 'default/pod-b'`).
		Scan(&pProtoType, &pProtocol, &pAddr, &pResultType, &pResultVal, &pLatency, &pStatus); err != nil {
		t.Fatalf("select probe B sql: %v", err)
	}
	if pProtoType != "integer" || !pProtocol.Valid || pProtocol.Int64 != int64(pb.ProbeProtocol_PROBE_PROTOCOL_HTTP) ||
		!pAddr.Valid || pAddr.String != "" ||
		pResultType != "integer" || pResultVal != int64(pb.ProbeResult_PROBE_RESULT_OK) ||
		!pLatency.Valid || pLatency.Float64 != 0 ||
		!pStatus.Valid || pStatus.Int64 != 0 {
		t.Errorf("probe B SQLite values mismatch: proto=(%s,%+v) addr=%+v result=(%s,%d) lat=%+v status=%+v",
			pProtoType, pProtocol, pAddr, pResultType, pResultVal, pLatency, pStatus)
	}

	var tcpType string
	var tcpVal int64
	var tcpLat, grpcLat sql.NullFloat64
	var grpcRes sql.NullInt64
	if err := db.QueryRow(`SELECT typeof(tcp_result), tcp_result, tcp_latency_ms, grpc_result, grpc_latency_ms FROM node_probes WHERE node = 'node-a'`).
		Scan(&tcpType, &tcpVal, &tcpLat, &grpcRes, &grpcLat); err != nil {
		t.Fatalf("select node_probe A sql: %v", err)
	}
	if tcpType != "integer" || tcpVal != int64(pb.ProbeResult_PROBE_RESULT_REFUSED) ||
		tcpLat.Valid || grpcRes.Valid || grpcLat.Valid {
		t.Errorf("node_probe A SQLite mismatch: tcp=(%s,%d) tcpLat=%+v grpcRes=%+v grpcLat=%+v",
			tcpType, tcpVal, tcpLat, grpcRes, grpcLat)
	}

	var mSrcType, mReasonType string
	var mSrcVal, mReasonVal int64
	if err := db.QueryRow(`SELECT typeof(source), source, typeof(reason), reason FROM missing WHERE node = 'node-a'`).
		Scan(&mSrcType, &mSrcVal, &mReasonType, &mReasonVal); err != nil {
		t.Fatalf("select missing A sql: %v", err)
	}
	if mSrcType != "integer" || mSrcVal != int64(pb.MissingSource_MISSING_SOURCE_PROCFS) ||
		mReasonType != "integer" || mReasonVal != int64(pb.MissingReason_MISSING_REASON_FIRST_SAMPLE) {
		t.Errorf("missing A enum storage mismatch: src=(%s,%d) reason=(%s,%d)",
			mSrcType, mSrcVal, mReasonType, mReasonVal)
	}
}

// 중복 보고·하위 행 건너뛰기와 하트비트 중복 제거(재시작 시 별개 건 저장 포함)를 검증한다.
func TestDeduplication(t *testing.T) {
	ctx := context.Background()
	st, _ := openTestStore(t)

	t1 := time.Date(2026, 11, 24, 4, 0, 0, 100, time.UTC)
	t2 := time.Date(2026, 11, 24, 4, 0, 5, 200, time.UTC)
	t3 := time.Date(2026, 11, 24, 4, 0, 10, 300, time.UTC)
	t4 := time.Date(2026, 11, 24, 4, 0, 15, 400, time.UTC)
	rec1 := time.Date(2026, 11, 24, 4, 0, 1, 0, time.UTC)
	rec2 := time.Date(2026, 11, 24, 4, 0, 6, 0, time.UTC)

	// 빈 배치는 오류 없이 성공하고 아무 행도 넣지 않는다.
	if err := st.SaveReports(ctx, nil, rec1); err != nil {
		t.Fatalf("SaveReports(nil): %v", err)
	}
	resp, err := st.Query(ctx, t1.Add(-time.Minute), nil)
	if err != nil {
		t.Fatalf("Query after empty SaveReports: %v", err)
	}
	assertTableCounts(t, resp, 0)

	r1 := makeSampleReport("agent-1", "node-1", 1, t1, "default/pod-1")
	r2 := makeSampleReport("agent-1", "node-1", 2, t2, "default/pod-2")
	r3 := makeSampleReport("agent-1", "node-1", 3, t3, "default/pod-3")
	// r1과 agent_id, seq는 같지만 observed_at이 다른 경우(에이전트 재시작).
	r4Restart := makeSampleReport("agent-1", "node-1", 1, t4, "default/pod-4")

	// r1을 저장한 뒤 같은 r1을 한 번 더 저장한다.
	if err := st.SaveReports(ctx, []*pb.Report{r1}, rec1); err != nil {
		t.Fatalf("SaveReports r1: %v", err)
	}
	if err := st.SaveReports(ctx, []*pb.Report{r1}, rec2); err != nil {
		t.Fatalf("SaveReports duplicate r1: %v", err)
	}
	resp, err = st.Query(ctx, t1, nil)
	if err != nil {
		t.Fatalf("Query after duplicate r1: %v", err)
	}
	assertReportTableCounts(t, resp, 1)

	// 기존 보고(r1)와 새 보고(r2)가 섞인 배치.
	if err := st.SaveReports(ctx, []*pb.Report{r1, r2}, rec2); err != nil {
		t.Fatalf("SaveReports mixed [r1, r2]: %v", err)
	}
	// 같은 배치 안에 중복이 있는 경우: [r3, r3].
	if err := st.SaveReports(ctx, []*pb.Report{r3, r3}, rec2); err != nil {
		t.Fatalf("SaveReports intra-batch duplicate [r3, r3]: %v", err)
	}
	// r1과 agent_id, seq는 같고 observed_at만 다른 보고.
	if err := st.SaveReports(ctx, []*pb.Report{r4Restart}, rec2); err != nil {
		t.Fatalf("SaveReports restarted r4: %v", err)
	}

	resp, err = st.Query(ctx, t1, nil)
	if err != nil {
		t.Fatalf("Query after all report saves: %v", err)
	}
	assertReportTableCounts(t, resp, 4)

	// 하트비트는 (agent_id, started_at, seq) 기준으로 중복을 제거한다.
	started1 := time.Date(2026, 11, 24, 3, 50, 0, 111, time.UTC)
	started2 := time.Date(2026, 11, 24, 4, 0, 12, 222, time.UTC)
	hb1 := makeSampleHeartbeat("agent-1", "node-1", 1, started1, t1)
	hb1Dup := makeSampleHeartbeat("agent-1", "node-1", 1, started1, t2)
	hb2Restart := makeSampleHeartbeat("agent-1", "node-1", 1, started2, t3)

	if err := st.SaveHeartbeat(ctx, hb1, rec1); err != nil {
		t.Fatalf("SaveHeartbeat hb1: %v", err)
	}
	if err := st.SaveHeartbeat(ctx, hb1Dup, rec2); err != nil {
		t.Fatalf("SaveHeartbeat duplicate hb1: %v", err)
	}
	if err := st.SaveHeartbeat(ctx, hb2Restart, rec2); err != nil {
		t.Fatalf("SaveHeartbeat restarted hb2: %v", err)
	}

	resp, err = st.Query(ctx, rec1, nil)
	if err != nil {
		t.Fatalf("Query heartbeats: %v", err)
	}
	if len(resp.Heartbeats) != 2 {
		t.Fatalf("heartbeats rows = %d, want 2", len(resp.Heartbeats))
	}
}

// 배치 저장 중 중간 보고에서 실패하면 이전 보고와 딸린 행까지 전부 롤백되는지 검증한다.
func TestSaveReportsTransactionRollback(t *testing.T) {
	ctx := context.Background()
	st, dbPath := openTestStore(t)

	// 두 번째 보고의 probe 삽입 시 SQLite 트리거로 실패를 주입한다.
	rawDB := openRawDB(t, dbPath)
	_, err := rawDB.Exec(`
		CREATE TRIGGER fail_second_probe
		BEFORE INSERT ON probes
		WHEN NEW.target_pod = 'default/trigger-fail'
		BEGIN
			SELECT RAISE(ABORT, 'injected failure');
		END;
	`)
	if err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close rawDB before SaveReports: %v", err)
	}

	t1 := time.Date(2026, 11, 24, 5, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 24, 5, 0, 5, 0, time.UTC)
	recAt := time.Date(2026, 11, 24, 5, 0, 6, 0, time.UTC)

	r1 := makeSampleReport("agent-1", "node-1", 1, t1, "default/ok-pod")
	r2 := makeSampleReport("agent-1", "node-1", 2, t2, "default/trigger-fail")

	if err := st.SaveReports(ctx, []*pb.Report{r1, r2}, recAt); err == nil {
		t.Fatal("expected SaveReports to fail on injected trigger, got nil")
	}

	resp, err := st.Query(ctx, t1.Add(-time.Minute), nil)
	if err != nil {
		t.Fatalf("Query after rollback: %v", err)
	}
	assertTableCounts(t, resp, 0)

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	verifyDB := openRawDB(t, dbPath)
	for _, tbl := range allTables {
		if got := countTableRows(t, verifyDB, tbl); got != 0 {
			t.Errorf("after rollback, table %s has %d rows, want 0", tbl, got)
		}
	}
}

// 여러 에이전트가 동시에 쓰고 리더가 병행 조회해도 잠금 오류나 데이터 유실이 없는지 검증한다.
func TestConcurrentMultipleAgents(t *testing.T) {
	ctx := context.Background()
	st, _ := openTestStore(t)

	const numAgents = 5
	const reportsPerAgent = 10
	const heartbeatsPerAgent = 5

	baseTime := time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC)

	var (
		mu   sync.Mutex
		errs []error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		errs = append(errs, err)
		mu.Unlock()
	}

	readCtx, stopReader := context.WithCancel(ctx)
	var readerWG sync.WaitGroup
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		for {
			if _, err := st.Query(readCtx, baseTime, nil); err != nil && !errors.Is(err, context.Canceled) {
				recordErr(fmt.Errorf("concurrent Query: %w", err))
				return
			}
			select {
			case <-readCtx.Done():
				return
			default:
			}
		}
	}()

	var writersWG sync.WaitGroup
	for a := 0; a < numAgents; a++ {
		writersWG.Add(1)
		go func(agentIdx int) {
			defer writersWG.Done()
			agentID := fmt.Sprintf("agent-%d", agentIdx)
			node := fmt.Sprintf("node-%d", agentIdx)
			startedAt := baseTime.Add(-time.Minute)

			for i := 0; i < reportsPerAgent; i++ {
				obsAt := baseTime.Add(time.Duration(i) * time.Second)
				recAt := obsAt.Add(100 * time.Millisecond)
				r := makeSampleReport(agentID, node, uint64(i+1), obsAt, fmt.Sprintf("default/%s-pod", node))
				if err := st.SaveReports(ctx, []*pb.Report{r}, recAt); err != nil {
					recordErr(fmt.Errorf("%s SaveReports seq %d: %w", agentID, i+1, err))
					return
				}
			}

			for i := 0; i < heartbeatsPerAgent; i++ {
				sentAt := baseTime.Add(time.Duration(i) * time.Second)
				recAt := sentAt.Add(50 * time.Millisecond)
				hb := makeSampleHeartbeat(agentID, node, uint64(i+1), startedAt, sentAt)
				if err := st.SaveHeartbeat(ctx, hb, recAt); err != nil {
					recordErr(fmt.Errorf("%s SaveHeartbeat seq %d: %w", agentID, i+1, err))
					return
				}
			}
		}(a)
	}

	writersWG.Wait()
	stopReader()
	readerWG.Wait()

	if len(errs) > 0 {
		t.Fatalf("concurrent errors (first: %v, total: %d)", errs[0], len(errs))
	}

	resp, err := st.Query(ctx, baseTime, nil)
	if err != nil {
		t.Fatalf("final Query: %v", err)
	}

	wantReports := numAgents * reportsPerAgent
	wantHeartbeats := numAgents * heartbeatsPerAgent
	if len(resp.Reports) != wantReports {
		t.Fatalf("reports = %d, want %d", len(resp.Reports), wantReports)
	}
	if len(resp.Heartbeats) != wantHeartbeats {
		t.Fatalf("heartbeats = %d, want %d", len(resp.Heartbeats), wantHeartbeats)
	}

	reportsByNode := make(map[string]int)
	for _, r := range resp.Reports {
		reportsByNode[r.GetNode()]++
	}
	hbsByNode := make(map[string]int)
	for _, hb := range resp.Heartbeats {
		hbsByNode[hb.GetNode()]++
	}
	for a := 0; a < numAgents; a++ {
		node := fmt.Sprintf("node-%d", a)
		if reportsByNode[node] != reportsPerAgent {
			t.Errorf("node %s reports = %d, want %d", node, reportsByNode[node], reportsPerAgent)
		}
		if hbsByNode[node] != heartbeatsPerAgent {
			t.Errorf("node %s heartbeats = %d, want %d", node, hbsByNode[node], heartbeatsPerAgent)
		}
	}
}

// Query의 [from, to) 반개구간 경계, to == nil 처리, 시각·rowid 정렬 순서를 검증한다.
func TestQueryBoundariesAndOrdering(t *testing.T) {
	ctx := context.Background()
	st, _ := openTestStore(t)

	t1 := time.Date(2026, 11, 24, 7, 0, 10, 0, time.UTC)
	t0 := t1.Add(-time.Nanosecond)
	t2 := time.Date(2026, 11, 24, 7, 0, 20, 0, time.UTC)
	t3 := time.Date(2026, 11, 24, 7, 0, 30, 0, time.UTC)
	t2b := t3.Add(-time.Nanosecond)
	t4 := t3.Add(time.Nanosecond)
	recAt := time.Date(2026, 11, 24, 7, 1, 0, 0, time.UTC)

	// 시간순과 어긋나게 삽입(지연 도착)하고 observed_at == t2인 두 행을 넣는다.
	inputs := []struct {
		agent string
		node  string
		seq   uint64
		obs   time.Time
	}{
		{"agent-t4", "node-t4", 1, t4},
		{"agent-t0", "node-t0", 1, t0},
		{"agent-t3", "node-t3", 1, t3},
		{"agent-t2b", "node-t2b", 1, t2b},
		{"agent-t1", "node-t1", 1, t1},
		{"agent-t2-first", "node-t2-first", 1, t2},
		{"agent-t2-second", "node-t2-second", 2, t2},
	}
	for _, in := range inputs {
		r := makeSampleReport(in.agent, in.node, in.seq, in.obs, "default/"+in.node)
		if err := st.SaveReports(ctx, []*pb.Report{r}, recAt); err != nil {
			t.Fatalf("SaveReports(%s): %v", in.agent, err)
		}
	}

	// [t1, t3) 구간은 t0, t3, t4를 제외하고 t1, t2(삽입 순), t2b를 포함해야 한다.
	bounded, err := st.Query(ctx, t1, &t3)
	if err != nil {
		t.Fatalf("Query [t1, t3): %v", err)
	}
	wantBoundedNodes := []string{"node-t1", "node-t2-first", "node-t2-second", "node-t2b"}
	if len(bounded.Reports) != len(wantBoundedNodes) {
		t.Fatalf("bounded reports len = %d, want %d", len(bounded.Reports), len(wantBoundedNodes))
	}
	for i, wantNode := range wantBoundedNodes {
		if bounded.Reports[i].GetNode() != wantNode {
			t.Errorf("bounded.Reports[%d].Node = %q, want %q", i, bounded.Reports[i].GetNode(), wantNode)
		}
		if bounded.Interfaces[i].GetNode() != wantNode {
			t.Errorf("bounded.Interfaces[%d].Node = %q, want %q", i, bounded.Interfaces[i].GetNode(), wantNode)
		}
		if bounded.Pods[i].GetNode() != wantNode {
			t.Errorf("bounded.Pods[%d].Node = %q, want %q", i, bounded.Pods[i].GetNode(), wantNode)
		}
		if bounded.Containers[i].GetNode() != wantNode {
			t.Errorf("bounded.Containers[%d].Node = %q, want %q", i, bounded.Containers[i].GetNode(), wantNode)
		}
		if bounded.Probes[i].GetNode() != wantNode {
			t.Errorf("bounded.Probes[%d].Node = %q, want %q", i, bounded.Probes[i].GetNode(), wantNode)
		}
		if bounded.NodeProbes[i].GetNode() != wantNode {
			t.Errorf("bounded.NodeProbes[%d].Node = %q, want %q", i, bounded.NodeProbes[i].GetNode(), wantNode)
		}
		if bounded.Missing[i].GetNode() != wantNode {
			t.Errorf("bounded.Missing[%d].Node = %q, want %q", i, bounded.Missing[i].GetNode(), wantNode)
		}
	}

	// to == nil이면 t1 이상 모든 행을 observed_at 오름차순 + 삽입 순서로 돌려준다.
	unbounded, err := st.Query(ctx, t1, nil)
	if err != nil {
		t.Fatalf("Query [t1, nil): %v", err)
	}
	wantUnboundedNodes := []string{"node-t1", "node-t2-first", "node-t2-second", "node-t2b", "node-t3", "node-t4"}
	if len(unbounded.Reports) != len(wantUnboundedNodes) {
		t.Fatalf("unbounded reports len = %d, want %d", len(unbounded.Reports), len(wantUnboundedNodes))
	}
	for i, wantNode := range wantUnboundedNodes {
		if unbounded.Reports[i].GetNode() != wantNode {
			t.Errorf("unbounded.Reports[%d].Node = %q, want %q", i, unbounded.Reports[i].GetNode(), wantNode)
		}
	}

	// 하트비트는 sent_at이나 started_at이 아니라 오직 received_at으로 필터링·정렬한다.
	hbInputs := []struct {
		agent   string
		started time.Time
		sent    time.Time
		rec     time.Time
		seq     uint64
	}{
		{"hb-out-before", t1, t4, t0, 1},    // sent_at은 구간 내/이후지만 received_at < t1이라 제외
		{"hb-out-at-to", t1, t2, t3, 2},     // sent_at은 구간 내지만 received_at == t3이라 제외
		{"hb-rec-t2", t0, t4, t2, 3},        // sent_at이 가장 늦고 received_at == t2(마지막 포함)
		{"hb-rec-t1-first", t0, t0, t1, 4},  // received_at == t1 (1번째)
		{"hb-rec-t1-second", t0, t4, t1, 5}, // received_at == t1 (2번째, 삽입 순)
		{"hb-rec-t3-plus", t0, t1, t4, 6},   // received_at == t4라 [t1, t3)에서 제외
	}
	for _, h := range hbInputs {
		hb := makeSampleHeartbeat(h.agent, "node-hb", h.seq, h.started, h.sent)
		if err := st.SaveHeartbeat(ctx, hb, h.rec); err != nil {
			t.Fatalf("SaveHeartbeat(%s): %v", h.agent, err)
		}
	}

	hbBounded, err := st.Query(ctx, t1, &t3)
	if err != nil {
		t.Fatalf("Query heartbeats [t1, t3): %v", err)
	}
	wantHBAgents := []string{"hb-rec-t1-first", "hb-rec-t1-second", "hb-rec-t2"}
	if len(hbBounded.Heartbeats) != len(wantHBAgents) {
		t.Fatalf("bounded heartbeats len = %d, want %d", len(hbBounded.Heartbeats), len(wantHBAgents))
	}
	for i, wantAgent := range wantHBAgents {
		if hbBounded.Heartbeats[i].GetAgentId() != wantAgent {
			t.Errorf("bounded.Heartbeats[%d].AgentId = %q, want %q", i, hbBounded.Heartbeats[i].GetAgentId(), wantAgent)
		}
	}

	// 인접 구간 [t1, t2) + [t2, t4)를 합친 결과는 8개 테이블 모두에서 [t1, t4)와 같아야 한다.
	part1, err := st.Query(ctx, t1, &t2)
	if err != nil {
		t.Fatalf("Query [t1, t2): %v", err)
	}
	part2, err := st.Query(ctx, t2, &t4)
	if err != nil {
		t.Fatalf("Query [t2, t4): %v", err)
	}
	whole, err := st.Query(ctx, t1, &t4)
	if err != nil {
		t.Fatalf("Query [t1, t4): %v", err)
	}
	stitched := &detpb.QueryResponse{
		Reports:    append(append([]*detpb.ReportRow(nil), part1.Reports...), part2.Reports...),
		Interfaces: append(append([]*detpb.InterfaceRow(nil), part1.Interfaces...), part2.Interfaces...),
		Pods:       append(append([]*detpb.PodRow(nil), part1.Pods...), part2.Pods...),
		Containers: append(append([]*detpb.ContainerRow(nil), part1.Containers...), part2.Containers...),
		Probes:     append(append([]*detpb.ProbeRow(nil), part1.Probes...), part2.Probes...),
		NodeProbes: append(append([]*detpb.NodeProbeRow(nil), part1.NodeProbes...), part2.NodeProbes...),
		Missing:    append(append([]*detpb.MissingRow(nil), part1.Missing...), part2.Missing...),
		Heartbeats: append(append([]*detpb.HeartbeatRow(nil), part1.Heartbeats...), part2.Heartbeats...),
	}
	if !proto.Equal(stitched, whole) {
		t.Fatalf("stitched [t1, t2) + [t2, t4) != [t1, t4):\ngot:  %v\nwant: %v", stitched, whole)
	}
}

// DeleteExpired가 cutoff 미만 행만 8개 테이블에서 삭제하고 heartbeats는 received_at 기준인지 검증한다.
func TestDeleteExpired(t *testing.T) {
	ctx := context.Background()
	st, _ := openTestStore(t)

	cutoff := time.Date(2026, 11, 24, 12, 0, 0, 500000000, time.UTC)
	before := cutoff.Add(-time.Nanosecond)
	at := cutoff
	after := cutoff.Add(time.Nanosecond)
	recReports := cutoff.Add(time.Second)

	rBefore := makeSampleReport("agent-before", "node-before", 1, before, "default/before")
	rAt := makeSampleReport("agent-at", "node-at", 2, at, "default/at")
	rAfter := makeSampleReport("agent-after", "node-after", 3, after, "default/after")

	if err := st.SaveReports(ctx, []*pb.Report{rBefore, rAt, rAfter}, recReports); err != nil {
		t.Fatalf("SaveReports: %v", err)
	}

	// 하트비트 보존 삭제는 sent_at이나 started_at이 아니라 received_at을 기준으로 삼는다.
	oldTime := cutoff.Add(-2 * time.Hour)
	if err := st.SaveHeartbeat(ctx, makeSampleHeartbeat("hb-expired", "node-1", 1, after, after), before); err != nil {
		t.Fatalf("SaveHeartbeat hb-expired: %v", err)
	}
	if err := st.SaveHeartbeat(ctx, makeSampleHeartbeat("hb-at", "node-1", 2, oldTime, oldTime), at); err != nil {
		t.Fatalf("SaveHeartbeat hb-at: %v", err)
	}
	if err := st.SaveHeartbeat(ctx, makeSampleHeartbeat("hb-after", "node-1", 3, oldTime, before), after); err != nil {
		t.Fatalf("SaveHeartbeat hb-after: %v", err)
	}

	if err := st.DeleteExpired(ctx, cutoff); err != nil {
		t.Fatalf("DeleteExpired: %v", err)
	}

	resp, err := st.Query(ctx, cutoff.Add(-24*time.Hour), nil)
	if err != nil {
		t.Fatalf("Query after DeleteExpired: %v", err)
	}
	assertTableCounts(t, resp, 2)

	for i, wantNode := range []string{"node-at", "node-after"} {
		if resp.Reports[i].GetNode() != wantNode {
			t.Errorf("Reports[%d].Node = %q, want %q", i, resp.Reports[i].GetNode(), wantNode)
		}
		if resp.Interfaces[i].GetNode() != wantNode {
			t.Errorf("Interfaces[%d].Node = %q, want %q", i, resp.Interfaces[i].GetNode(), wantNode)
		}
		if resp.Pods[i].GetNode() != wantNode {
			t.Errorf("Pods[%d].Node = %q, want %q", i, resp.Pods[i].GetNode(), wantNode)
		}
		if resp.Containers[i].GetNode() != wantNode {
			t.Errorf("Containers[%d].Node = %q, want %q", i, resp.Containers[i].GetNode(), wantNode)
		}
		if resp.Probes[i].GetNode() != wantNode {
			t.Errorf("Probes[%d].Node = %q, want %q", i, resp.Probes[i].GetNode(), wantNode)
		}
		if resp.NodeProbes[i].GetNode() != wantNode {
			t.Errorf("NodeProbes[%d].Node = %q, want %q", i, resp.NodeProbes[i].GetNode(), wantNode)
		}
		if resp.Missing[i].GetNode() != wantNode {
			t.Errorf("Missing[%d].Node = %q, want %q", i, resp.Missing[i].GetNode(), wantNode)
		}
	}

	if resp.Heartbeats[0].GetAgentId() != "hb-at" || resp.Heartbeats[1].GetAgentId() != "hb-after" {
		t.Errorf("remaining heartbeats = [%q, %q], want [hb-at, hb-after]",
			resp.Heartbeats[0].GetAgentId(), resp.Heartbeats[1].GetAgentId())
	}
}
