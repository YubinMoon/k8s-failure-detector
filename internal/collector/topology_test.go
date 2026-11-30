package collector_test

import (
	"math"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

func validConnectionReport(observedAt time.Time) *pb.ConnectionReport {
	return &pb.ConnectionReport{
		AgentId:    "agent-a",
		Node:       "node-a",
		ObservedAt: timestamppb.New(observedAt),
		Connections: []*pb.Connection{
			{
				Namespace:       "boutique",
				Pod:             "frontend-0",
				Service:         "frontend",
				Remote:          "10.96.0.10:7070",
				RemoteNamespace: "boutique",
				RemoteService:   "cartservice",
				Established:     2,
				Connecting:      1,
				Retransmitting:  1,
				RttMs:           proto.Float64(1.5),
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

func queryAllConnections(t *testing.T, topo detpb.TopologyClient) *detpb.QueryConnectionsResponse {
	t.Helper()
	resp, err := topo.QueryConnections(rpcCtx(t), &detpb.QueryRequest{
		From: timestamppb.New(time.Unix(0, 0).UTC()),
	})
	if err != nil {
		t.Fatalf("QueryConnections: %v", err)
	}
	return resp
}

// 잘못된 연결 보고는 InvalidArgument로 거부하고, 정상 행이 섞여 있어도 전혀 저장하지 않는지 검증한다.
func TestReportConnectionsValidationRejects(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 30, 0, 0, time.UTC)

	cases := []struct {
		name   string
		mutate func(r *pb.ConnectionReport)
	}{
		{"empty agent_id", func(r *pb.ConnectionReport) { r.AgentId = "" }},
		{"empty node", func(r *pb.ConnectionReport) { r.Node = "" }},
		{"nil observed_at", func(r *pb.ConnectionReport) { r.ObservedAt = nil }},
		{"invalid observed_at", func(r *pb.ConnectionReport) {
			r.ObservedAt = &timestamppb.Timestamp{Seconds: 1, Nanos: -1}
		}},
		{"observed_at out of int64 ns range", func(r *pb.ConnectionReport) {
			r.ObservedAt = timestamppb.New(time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC))
		}},
		{"empty connections[0].namespace", func(r *pb.ConnectionReport) { r.Connections[0].Namespace = "" }},
		{"empty connections[0].pod", func(r *pb.ConnectionReport) { r.Connections[0].Pod = "" }},
		{"empty connections[0].remote", func(r *pb.ConnectionReport) { r.Connections[0].Remote = "" }},
		{"NaN rtt_ms", func(r *pb.ConnectionReport) { r.Connections[0].RttMs = proto.Float64(math.NaN()) }},
		{"+Inf rtt_ms", func(r *pb.ConnectionReport) { r.Connections[0].RttMs = proto.Float64(math.Inf(1)) }},
		{"-Inf rtt_ms", func(r *pb.ConnectionReport) { r.Connections[0].RttMs = proto.Float64(math.Inf(-1)) }},
		{"negative rtt_ms", func(r *pb.ConnectionReport) { r.Connections[0].RttMs = proto.Float64(-0.001) }},
		{"second connection invalid", func(r *pb.ConnectionReport) {
			bad := proto.Clone(r.Connections[0]).(*pb.Connection)
			bad.Pod = ""
			r.Connections = append(r.Connections, bad)
		}},
		{"unspecified missing source", func(r *pb.ConnectionReport) {
			r.Missing[0].Source = pb.MissingSource_MISSING_SOURCE_UNSPECIFIED
		}},
		{"empty missing target", func(r *pb.ConnectionReport) { r.Missing[0].Target = "" }},
		{"empty missing field", func(r *pb.ConnectionReport) { r.Missing[0].Field = "" }},
		{"unknown missing reason", func(r *pb.ConnectionReport) { r.Missing[0].Reason = pb.MissingReason(999) }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, now)
			r := validConnectionReport(now)
			tc.mutate(r)

			_, err := env.agentTopo.ReportConnections(rpcCtx(t), r)
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("ReportConnections code = %v (err=%v), want InvalidArgument", status.Code(err), err)
			}
			resp := queryAllConnections(t, env.detTopo)
			if len(resp.Reports) != 0 || len(resp.Connections) != 0 || len(resp.Missing) != 0 {
				t.Fatalf("rejected report was stored: %v", resp)
			}
		})
	}
}

// 계획상 비어 있어도 되는 값은 받아들이는지 검증한다.
func TestReportConnectionsAcceptedEdgeCases(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 30, 0, 0, time.UTC)

	cases := []struct {
		name   string
		mutate func(r *pb.ConnectionReport)
	}{
		{"rtt_ms zero", func(r *pb.ConnectionReport) { r.Connections[0].RttMs = proto.Float64(0) }},
		{"rtt_ms unset", func(r *pb.ConnectionReport) { r.Connections[0].RttMs = nil }},
		{"unnamed remote", func(r *pb.ConnectionReport) {
			r.Connections[0].RemoteNamespace = ""
			r.Connections[0].RemoteService = ""
		}},
		{"empty service", func(r *pb.ConnectionReport) { r.Connections[0].Service = "" }},
		{"no connections", func(r *pb.ConnectionReport) { r.Connections = nil }},
		{"no connections and no missing", func(r *pb.ConnectionReport) {
			r.Connections = nil
			r.Missing = nil
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, now)
			r := validConnectionReport(now)
			tc.mutate(r)

			if _, err := env.agentTopo.ReportConnections(rpcCtx(t), r); err != nil {
				t.Fatalf("ReportConnections: %v", err)
			}
			resp := queryAllConnections(t, env.detTopo)
			if len(resp.Reports) != 1 || len(resp.Connections) != len(r.Connections) || len(resp.Missing) != len(r.Missing) {
				t.Fatalf("stored rows = %v, want report=1 connections=%d missing=%d", resp, len(r.Connections), len(r.Missing))
			}
		})
	}
}

// 보고 → 조회 왕복과, 기존 Query 응답에 연결 보고가 섞이지 않는지 검증한다.
func TestConnectionsRoundTripViaRPC(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 30, 0, 0, time.UTC)
	env := newTestEnv(t, now)

	// 시간대가 다른 입력을 보내도 같은 순간의 UTC 시각으로 돌아온다.
	local := now.In(time.FixedZone("KST", 9*60*60))
	sent := validConnectionReport(local)
	if _, err := env.agentTopo.ReportConnections(rpcCtx(t), sent); err != nil {
		t.Fatalf("ReportConnections: %v", err)
	}

	got := queryAllConnections(t, env.detTopo)
	ts := timestamppb.New(now)
	c, m := sent.Connections[0], sent.Missing[0]
	want := &detpb.QueryConnectionsResponse{
		Reports: []*detpb.ConnectionReportRow{{ObservedAt: ts, Node: "node-a", AgentId: "agent-a"}},
		Connections: []*detpb.ConnectionRow{{
			ObservedAt: ts, Node: "node-a",
			Namespace: c.Namespace, Pod: c.Pod, Service: c.Service,
			Remote: c.Remote, RemoteNamespace: c.RemoteNamespace, RemoteService: c.RemoteService,
			Established: c.Established, Connecting: c.Connecting, Retransmitting: c.Retransmitting,
			RttMs: c.RttMs,
		}},
		Missing: []*detpb.MissingRow{{
			ObservedAt: ts, Node: "node-a",
			Source: m.Source, Target: m.Target, Field: m.Field, Reason: m.Reason,
		}},
	}
	if !proto.Equal(got, want) {
		t.Fatalf("QueryConnections mismatch:\ngot:  %v\nwant: %v", got, want)
	}

	assertDBEmpty(t, env.det)
}

// QueryConnections의 기간 검사와 [from, to) 경계를 검증한다.
func TestQueryConnectionsRPC(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 30, 0, 0, time.UTC)
	env := newTestEnv(t, now)

	for _, obs := range []time.Time{now, now.Add(10 * time.Second)} {
		if _, err := env.agentTopo.ReportConnections(rpcCtx(t), validConnectionReport(obs)); err != nil {
			t.Fatalf("ReportConnections: %v", err)
		}
	}

	resp, err := env.detTopo.QueryConnections(rpcCtx(t), &detpb.QueryRequest{
		From: timestamppb.New(now),
		To:   timestamppb.New(now.Add(10 * time.Second)),
	})
	if err != nil {
		t.Fatalf("QueryConnections: %v", err)
	}
	if len(resp.Reports) != 1 || !resp.Reports[0].ObservedAt.AsTime().Equal(now) {
		t.Fatalf("reports in [from, to) = %v, want only the report at from", resp.Reports)
	}

	invalid := []struct {
		name string
		req  *detpb.QueryRequest
	}{
		{"missing from", &detpb.QueryRequest{}},
		{"invalid from", &detpb.QueryRequest{From: &timestamppb.Timestamp{Seconds: 1, Nanos: -1}}},
		{"invalid to", &detpb.QueryRequest{From: timestamppb.New(now), To: &timestamppb.Timestamp{Seconds: 1, Nanos: -1}}},
		{"from equals to", &detpb.QueryRequest{From: timestamppb.New(now), To: timestamppb.New(now)}},
		{"from after to", &detpb.QueryRequest{From: timestamppb.New(now.Add(time.Second)), To: timestamppb.New(now)}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.detTopo.QueryConnections(rpcCtx(t), tc.req)
			if status.Code(err) != codes.InvalidArgument {
				t.Errorf("code = %v (err=%v), want InvalidArgument", status.Code(err), err)
			}
		})
	}
}

// 저장소가 실패하면 연결 보고와 연결 조회 모두 Unavailable로 답하는지 검증한다.
func TestConnectionsStoreFailureReturnsUnavailable(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 30, 0, 0, time.UTC)
	env := newTestEnv(t, now)
	if err := env.store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	_, err := env.agentTopo.ReportConnections(rpcCtx(t), validConnectionReport(now))
	if status.Code(err) != codes.Unavailable {
		t.Errorf("ReportConnections code = %v (err=%v), want Unavailable", status.Code(err), err)
	}
	_, err = env.detTopo.QueryConnections(rpcCtx(t), &detpb.QueryRequest{From: timestamppb.New(now)})
	if status.Code(err) != codes.Unavailable {
		t.Errorf("QueryConnections code = %v (err=%v), want Unavailable", status.Code(err), err)
	}
}
