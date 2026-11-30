// 이 파일은 서비스 연결 지도용 gRPC 서비스(agent.Topology, detection.Topology)를 구현한다.
package collector

import (
	"context"
	"log/slog"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// ReportConnections는 에이전트가 보낸 연결 보고 1건을 검증한 뒤 저장한다.
// 한 곳이라도 잘못되면 InvalidArgument를 반환해 보고 전체를 저장하지 않고,
// DB 저장에 실패하면 Unavailable을 반환한다.
func (s *Server) ReportConnections(ctx context.Context, req *pb.ConnectionReport) (*pb.Ack, error) {
	if err := validateConnectionReport(req); err != nil {
		slog.Warn("invalid connection report", "err", err)
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	if err := s.store.SaveConnectionReport(ctx, req); err != nil {
		slog.Error("save connection report failed", "agent_id", req.AgentId, "err", err)
		return nil, status.Error(codes.Unavailable, "failed to store connection report")
	}
	return &pb.Ack{}, nil
}

// QueryConnections는 요청된 [from, to) 시간 구간의 연결 보고·연결·누락 행을 반환한다.
// 기간 검사와 오류 코드는 Query와 같다.
func (s *Server) QueryConnections(ctx context.Context, req *detpb.QueryRequest) (*detpb.QueryConnectionsResponse, error) {
	from, to, err := parseQueryRange(req)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	resp, err := s.store.QueryConnections(ctx, from, to)
	if err != nil {
		slog.Error("query connections failed", "err", err)
		return nil, status.Error(codes.Unavailable, "failed to query store")
	}
	return resp, nil
}
