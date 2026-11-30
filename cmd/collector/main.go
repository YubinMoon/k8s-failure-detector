// collector는 모든 노드의 Monitoring Agent로부터 보고와 Heartbeat를 받아 SQLite에 저장하고 조회를 제공한다.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"

	"github.com/YubinMoon/k8s-failure-detector/internal/collector"
	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/store"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

const (
	// 만료 데이터 정리 주기 및 종료 시 정상 종료(GracefulStop) 최대 대기 시간
	retentionInterval = time.Minute
	stopTimeout       = 5 * time.Second
)

func main() { os.Exit(run()) }

// run은 설정 로드, 종료 신호 등록, TCP 리슨, 서버 실행을 순서대로 수행하고 종료 코드를 반환한다.
func run() int {
	cfg, err := config.LoadCollector(os.LookupEnv)
	if err != nil {
		slog.Error("invalid config", "err", err)
		return 1
	}
	slog.Info("collector starting", "config", fmt.Sprintf("%+v", cfg))

	// SIGTERM이나 SIGINT(Ctrl+C)를 받으면 ctx가 취소(Done)되어 서버를 안전하게 종료한다.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	lis, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.GRPCPort))
	if err != nil {
		slog.Error("grpc listen failed", "err", err)
		return 1
	}

	if err := serve(ctx, cfg, lis, time.Now, retentionInterval); err != nil {
		slog.Error("collector failed", "err", err)
		return 1
	}
	return 0
}

// newGRPCServer는 keepalive 정책과 5개의 gRPC 서비스(수집·조회, 연결 지도 수집·조회, health)를 등록한 서버를 만든다.
func newGRPCServer(st *store.Store, now func() time.Time) (*grpc.Server, *health.Server) {
	// Agent가 10초마다 보내는 keepalive ping을 서버가 과도한 요청으로 거부하지 않도록
	// 최소 허용 간격을 5초로 낮추고, 활성 스트림이 없어도 ping을 허용한다.
	gs := grpc.NewServer(
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             5 * time.Second,
			PermitWithoutStream: true,
		}),
	)

	// 1) agent.Collector: Agent의 메트릭 보고(Report) 및 생존 신호(Heartbeat) 수신
	// 2) detection.Collector: 장애 탐지기의 시계열 데이터 조회(Query) 처리
	srv := collector.NewServer(st, now)
	pb.RegisterCollectorServer(gs, srv)
	detpb.RegisterCollectorServer(gs, srv)

	// 3) agent.Topology: Agent의 연결 보고(ReportConnections) 수신
	// 4) detection.Topology: Dashboard의 연결 조회(QueryConnections) 처리
	pb.RegisterTopologyServer(gs, srv)
	detpb.RegisterTopologyServer(gs, srv)

	// 5) grpc.health.v1.Health: Kubernetes probe 및 클라이언트 준비 상태 확인용
	hs := health.NewServer()
	healthpb.RegisterHealthServer(gs, hs)
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	return gs, hs
}

// serve는 DB 초기화부터 보존 루프·gRPC 서버 실행, 종료 신호에 따른 안전 종료까지 전체 수명 주기를 관리한다.
func serve(ctx context.Context, cfg config.CollectorConfig, lis net.Listener, now func() time.Time, retInterval time.Duration) error {
	if now == nil {
		now = time.Now
	}
	if retInterval <= 0 {
		retInterval = retentionInterval
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}

	// 시작 시 만료 데이터를 1회 정리한다(실패해도 경고만 남기고 계속 실행).
	if err := st.DeleteExpired(ctx, now().UTC().Add(-cfg.Retention)); err != nil {
		slog.Warn("startup retention cleanup failed", "err", err)
	}

	gs, hs := newGRPCServer(st, now)

	// 보존 기간이 지난 데이터를 주기적으로 삭제하는 백그라운드 루프.
	retCtx, stopRet := context.WithCancel(context.Background())
	defer stopRet()
	var retWG sync.WaitGroup
	retWG.Go(func() {
		ticker := time.NewTicker(retInterval)
		defer ticker.Stop()
		for {
			select {
			case <-retCtx.Done():
				return
			case <-ticker.C:
				if err := st.DeleteExpired(retCtx, now().UTC().Add(-cfg.Retention)); err != nil {
					slog.Warn("retention cleanup failed", "err", err)
				}
			}
		}
	})

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- gs.Serve(lis)
	}()

	var serveResult error
	select {
	case <-ctx.Done():
		// 종료 순서: health NOT_SERVING → GracefulStop(최대 5초 대기 후 Stop) → 보존 루프 종료 → DB 닫기
		slog.Info("collector stopping")
		hs.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)

		stopped := make(chan struct{})
		go func() {
			gs.GracefulStop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(stopTimeout):
			gs.Stop()
			<-stopped
		}
		serveResult = <-serveErr
	case serveResult = <-serveErr:
	}

	stopRet()
	retWG.Wait()
	if err := st.Close(); err != nil {
		slog.Warn("store close failed", "err", err)
	}
	return serveResult
}
