package store

import (
	"context"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// makeSampleConnectionReport는 값이 모두 있는 연결 1줄, 이름·RTT가 없는 연결 1줄, missing 1줄을 가진 보고를 만든다.
func makeSampleConnectionReport(agentID, node string, observedAt time.Time) *pb.ConnectionReport {
	return &pb.ConnectionReport{
		AgentId:    agentID,
		Node:       node,
		ObservedAt: timestamppb.New(observedAt),
		Connections: []*pb.Connection{
			{
				Namespace:       "boutique",
				Pod:             "frontend-0",
				Service:         "frontend",
				Remote:          "10.96.0.10:7070",
				RemoteNamespace: "boutique",
				RemoteService:   "cartservice",
				Established:     3,
				Connecting:      1,
				Retransmitting:  2,
				RttMs:           proto.Float64(1.5),
			},
			{
				// 이름을 붙이지 못한 상대, RTT 없음(NULL)
				Namespace:  "boutique",
				Pod:        "frontend-0",
				Service:    "frontend",
				Remote:     "203.0.113.5:443",
				Connecting: 1,
			},
		},
		Missing: []*pb.Missing{
			{
				Source: pb.MissingSource_MISSING_SOURCE_POD_NETNS,
				Target: "boutique/cart-0",
				Field:  "connections",
				Reason: pb.MissingReason_MISSING_REASON_READ_ERROR,
			},
		},
	}
}

func assertConnectionCounts(t *testing.T, resp *detpb.QueryConnectionsResponse, reports, connections, missing int) {
	t.Helper()
	if len(resp.GetReports()) != reports || len(resp.GetConnections()) != connections || len(resp.GetMissing()) != missing {
		t.Fatalf("reports=%d connections=%d missing=%d, want %d, %d, %d",
			len(resp.GetReports()), len(resp.GetConnections()), len(resp.GetMissing()),
			reports, connections, missing)
	}
}

// 저장한 연결 보고가 세 표에서 그대로(node·observed_at 복사, NULL RTT 유지) 조회되는지 검증한다.
func TestSaveAndQueryConnections(t *testing.T) {
	ctx := context.Background()
	st, dbPath := openTestStore(t)

	obs := time.Date(2026, 11, 30, 1, 0, 0, 123456789, time.UTC)
	if err := st.SaveConnectionReport(ctx, makeSampleConnectionReport("agent-a", "node-a", obs)); err != nil {
		t.Fatalf("SaveConnectionReport: %v", err)
	}

	got, err := st.QueryConnections(ctx, obs, nil)
	if err != nil {
		t.Fatalf("QueryConnections: %v", err)
	}
	ts := timestamppb.New(obs)
	want := &detpb.QueryConnectionsResponse{
		Reports: []*detpb.ConnectionReportRow{
			{ObservedAt: ts, Node: "node-a", AgentId: "agent-a"},
		},
		Connections: []*detpb.ConnectionRow{
			{
				ObservedAt: ts, Node: "node-a",
				Namespace: "boutique", Pod: "frontend-0", Service: "frontend",
				Remote: "10.96.0.10:7070", RemoteNamespace: "boutique", RemoteService: "cartservice",
				Established: 3, Connecting: 1, Retransmitting: 2, RttMs: proto.Float64(1.5),
			},
			{
				ObservedAt: ts, Node: "node-a",
				Namespace: "boutique", Pod: "frontend-0", Service: "frontend",
				Remote: "203.0.113.5:443", Connecting: 1,
			},
		},
		Missing: []*detpb.MissingRow{
			{
				ObservedAt: ts, Node: "node-a",
				Source: pb.MissingSource_MISSING_SOURCE_POD_NETNS,
				Target: "boutique/cart-0", Field: "connections",
				Reason: pb.MissingReason_MISSING_REASON_READ_ERROR,
			},
		},
	}
	if !proto.Equal(got, want) {
		t.Fatalf("QueryConnections mismatch:\ngot:  %v\nwant: %v", got, want)
	}

	// 연결 보고의 행은 기존 Query(8개 표)에 섞이지 않는다.
	old, err := st.Query(ctx, obs.Add(-time.Minute), nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	assertTableCounts(t, old, 0)

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db := openRawDB(t, dbPath)
	var nullRTT int
	if err := db.QueryRow(`SELECT COUNT(*) FROM connections WHERE rtt_ms IS NULL`).Scan(&nullRTT); err != nil {
		t.Fatalf("count NULL rtt_ms: %v", err)
	}
	if nullRTT != 1 {
		t.Errorf("rows with NULL rtt_ms = %d, want 1", nullRTT)
	}
}

// 연결도 missing도 없는 보고도 connection_reports에 한 줄 남는지 검증한다.
func TestSaveEmptyConnectionReport(t *testing.T) {
	ctx := context.Background()
	st, _ := openTestStore(t)

	obs := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	r := &pb.ConnectionReport{AgentId: "agent-a", Node: "node-a", ObservedAt: timestamppb.New(obs)}
	if err := st.SaveConnectionReport(ctx, r); err != nil {
		t.Fatalf("SaveConnectionReport: %v", err)
	}

	resp, err := st.QueryConnections(ctx, obs, nil)
	if err != nil {
		t.Fatalf("QueryConnections: %v", err)
	}
	assertConnectionCounts(t, resp, 1, 0, 0)
}

// 보고 한 건의 행 저장 중 하나라도 실패하면 세 표 모두에 아무것도 남지 않는지 검증한다.
func TestSaveConnectionReportRollback(t *testing.T) {
	ctx := context.Background()
	st, dbPath := openTestStore(t)

	// 마지막에 넣는 connection_missing에서 실패하도록 SQLite 트리거를 건다.
	rawDB := openRawDB(t, dbPath)
	if _, err := rawDB.Exec(`
		CREATE TRIGGER fail_connection_missing
		BEFORE INSERT ON connection_missing
		BEGIN
			SELECT RAISE(ABORT, 'injected failure');
		END;
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close rawDB: %v", err)
	}

	obs := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	if err := st.SaveConnectionReport(ctx, makeSampleConnectionReport("agent-a", "node-a", obs)); err == nil {
		t.Fatal("expected SaveConnectionReport to fail on injected trigger, got nil")
	}

	resp, err := st.QueryConnections(ctx, obs.Add(-time.Minute), nil)
	if err != nil {
		t.Fatalf("QueryConnections: %v", err)
	}
	assertConnectionCounts(t, resp, 0, 0, 0)
}

// 조회 구간은 from 포함, to 제외이고 observed_at 오름차순으로 돌려주는지 검증한다.
func TestQueryConnectionsBoundariesAndOrdering(t *testing.T) {
	ctx := context.Background()
	st, _ := openTestStore(t)

	from := time.Date(2026, 11, 30, 7, 0, 10, 0, time.UTC)
	to := from.Add(20 * time.Second)

	// 시간순과 어긋나게 저장한다.
	inputs := []struct {
		node string
		obs  time.Time
	}{
		{"node-at-to", to},
		{"node-before", from.Add(-time.Nanosecond)},
		{"node-last", to.Add(-time.Nanosecond)},
		{"node-at-from", from},
	}
	for _, in := range inputs {
		if err := st.SaveConnectionReport(ctx, makeSampleConnectionReport("agent", in.node, in.obs)); err != nil {
			t.Fatalf("SaveConnectionReport(%s): %v", in.node, err)
		}
	}

	bounded, err := st.QueryConnections(ctx, from, &to)
	if err != nil {
		t.Fatalf("QueryConnections [from, to): %v", err)
	}
	// 보고 2건: 연결은 보고당 2줄, missing은 보고당 1줄
	assertConnectionCounts(t, bounded, 2, 4, 2)
	for i, wantNode := range []string{"node-at-from", "node-last"} {
		if got := bounded.Reports[i].GetNode(); got != wantNode {
			t.Errorf("Reports[%d].Node = %q, want %q", i, got, wantNode)
		}
		if got := bounded.Connections[i*2].GetNode(); got != wantNode {
			t.Errorf("Connections[%d].Node = %q, want %q", i*2, got, wantNode)
		}
		if got := bounded.Missing[i].GetNode(); got != wantNode {
			t.Errorf("Missing[%d].Node = %q, want %q", i, got, wantNode)
		}
	}

	unbounded, err := st.QueryConnections(ctx, from, nil)
	if err != nil {
		t.Fatalf("QueryConnections [from, nil): %v", err)
	}
	assertConnectionCounts(t, unbounded, 3, 6, 3)
}

// DeleteExpired가 연결 표 3개에서도 cutoff 미만 행만 지우는지 검증한다.
func TestDeleteExpiredConnections(t *testing.T) {
	ctx := context.Background()
	st, _ := openTestStore(t)

	cutoff := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for _, in := range []struct {
		node string
		obs  time.Time
	}{
		{"node-before", cutoff.Add(-time.Nanosecond)},
		{"node-at", cutoff},
	} {
		if err := st.SaveConnectionReport(ctx, makeSampleConnectionReport("agent", in.node, in.obs)); err != nil {
			t.Fatalf("SaveConnectionReport(%s): %v", in.node, err)
		}
	}

	if err := st.DeleteExpired(ctx, cutoff); err != nil {
		t.Fatalf("DeleteExpired: %v", err)
	}

	resp, err := st.QueryConnections(ctx, cutoff.Add(-time.Hour), nil)
	if err != nil {
		t.Fatalf("QueryConnections: %v", err)
	}
	assertConnectionCounts(t, resp, 1, 2, 1)
	if resp.Reports[0].GetNode() != "node-at" || resp.Connections[0].GetNode() != "node-at" || resp.Missing[0].GetNode() != "node-at" {
		t.Errorf("remaining rows are not from node-at: %v", resp)
	}
}
