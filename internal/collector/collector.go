// Package collector는 에이전트의 메트릭 보고와 하트비트를 검증·저장하고,
// 탐지 엔진의 기간 조회 요청을 처리하는 gRPC 서버를 구현한다.
package collector

import (
	"context"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/YubinMoon/k8s-failure-detector/internal/store"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// agent.Collector와 detection.Collector 모두 이름이 같은 UnimplementedCollectorServer를
// 가지고 있어 Server에 둘 다 직접 임베딩하면 이름 충돌이 난다.
// 한쪽을 별도 구조체로 한 번 감싸서 두 서비스의 기본 메서드를 함께 물려받는다.
type unimplementedDetection struct {
	detpb.UnimplementedCollectorServer
}

// Server는 agent.Collector와 detection.Collector 두 gRPC 서비스를 함께 구현한다.
type Server struct {
	pb.UnimplementedCollectorServer
	unimplementedDetection
	store *store.Store
	now   func() time.Time // 테스트에서 가짜 시계를 주입할 수 있도록 함수로 받는다.
}

// 컴파일 시점에 Server가 두 gRPC 인터페이스 메서드를 모두 구현했는지 검사한다.
// (*Server)(nil)은 실제 메모리를 할당하지 않는 nil 포인터 타입 변환이다.
var (
	_ pb.CollectorServer    = (*Server)(nil)
	_ detpb.CollectorServer = (*Server)(nil)
)

// NewServer는 저장소 st를 사용하는 Collector gRPC 서버를 만든다.
// now가 nil이면 시스템 현재 시각(time.Now)을 사용한다.
func NewServer(st *store.Store, now func() time.Time) *Server {
	if now == nil {
		now = time.Now
	}
	return &Server{
		store: st,
		now:   now,
	}
}

// Report는 에이전트가 보낸 보고 묶음(batch)을 받아 저장한다.
// 처리 순서: 1) 묶음 내 모든 보고 사전 검증 → 2) 서버 수신 시각(received_at) 기록 → 3) 트랜잭션으로 일괄 저장.
// 입력이 잘못되면 InvalidArgument를 반환해 전혀 저장하지 않고, DB 저장에 실패하면 Unavailable을 반환한다.
func (s *Server) Report(ctx context.Context, req *pb.ReportBatch) (*pb.Ack, error) {
	if req == nil || len(req.Reports) == 0 {
		return &pb.Ack{}, nil
	}

	for i, r := range req.Reports {
		if err := validateReport(r); err != nil {
			slog.Warn("invalid report batch", "index", i, "err", err)
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
	}

	receivedAt := s.now().UTC()
	if err := s.store.SaveReports(ctx, req.Reports, receivedAt); err != nil {
		slog.Error("save reports failed", "count", len(req.Reports), "err", err)
		return nil, status.Error(codes.Unavailable, "failed to store reports")
	}
	return &pb.Ack{}, nil
}

// Heartbeat는 에이전트 생존 신호 1건을 검증한 뒤 서버 수신 시각(received_at)을 찍어 저장한다.
// 입력이 잘못되면 InvalidArgument를, DB 저장에 실패하면 Unavailable을 반환한다.
func (s *Server) Heartbeat(ctx context.Context, req *pb.Heartbeat) (*pb.Ack, error) {
	if err := validateHeartbeat(req); err != nil {
		slog.Warn("invalid heartbeat", "err", err)
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	receivedAt := s.now().UTC()
	if err := s.store.SaveHeartbeat(ctx, req, receivedAt); err != nil {
		slog.Error("save heartbeat failed", "agent_id", req.AgentId, "err", err)
		return nil, status.Error(codes.Unavailable, "failed to store heartbeat")
	}
	return &pb.Ack{}, nil
}

// Query는 요청된 [from, to) 시간 구간의 데이터를 모든 테이블에서 조회해 반환한다.
// to가 nil이면 from 이후 끝 제한 없이 조회한다.
// 요청 범위나 시각이 잘못되면 InvalidArgument를, DB 조회에 실패하면 Unavailable을 반환한다.
func (s *Server) Query(ctx context.Context, req *detpb.QueryRequest) (*detpb.QueryResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	if err := validateTimestamp("from", req.From); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	from := req.From.AsTime().UTC()

	var toPtr *time.Time
	if req.To != nil {
		if err := validateTimestamp("to", req.To); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		to := req.To.AsTime().UTC()
		if !from.Before(to) {
			return nil, status.Error(codes.InvalidArgument, "from must be before to")
		}
		toPtr = &to
	}

	resp, err := s.store.Query(ctx, from, toPtr)
	if err != nil {
		slog.Error("query store failed", "err", err)
		return nil, status.Error(codes.Unavailable, "failed to query store")
	}
	return resp, nil
}
