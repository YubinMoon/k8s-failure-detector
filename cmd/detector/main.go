// detector는 판정 주기마다 Collector에서 최근 관측값을 조회해 장애를 판정하고, 결과를 Dashboard에 gRPC로 제공한다.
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
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/detect"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// reconnectMaxDelay는 Collector 연결이 끊긴 뒤 다시 연결을 시도하는 간격의 상한이다.
// 판정 주기(기본 5초)와 맞춘다. gRPC 기본값(120초)이면 Collector가 오래 멈췄다 돌아온 뒤
// 다시 붙기까지 수십 초가 걸려 그동안 판정을 못 한다.
const reconnectMaxDelay = 5 * time.Second

// 종료 시 gRPC 서버가 처리 중인 호출을 마치기를 기다리는 최대 시간
const stopTimeout = 5 * time.Second

func main() { os.Exit(run()) }

func run() int {
	// 장애가 열리고, 바뀌고, 닫힐 때마다 장애 기록을 JSON 로그 한 줄로 남긴다.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))

	cfg, err := config.LoadDetector(os.Getenv)
	if err != nil {
		slog.Error("invalid config", "err", err)
		return 1
	}
	slog.Info("detector starting", "config", fmt.Sprintf("%+v", cfg))

	// SIGTERM이나 SIGINT(Ctrl+C)를 받으면 ctx가 끝난다.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	// 연결은 첫 호출 때 맺어지므로 Collector가 아직 없어도 시작할 수 있다.
	// 끊긴 연결은 1초 간격부터 시작해 최대 reconnectMaxDelay 간격으로 다시 시도한다.
	conn, err := grpc.NewClient(cfg.CollectorAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           backoff.Config{BaseDelay: time.Second, Multiplier: 1.6, Jitter: 0.2, MaxDelay: reconnectMaxDelay},
			MinConnectTimeout: reconnectMaxDelay,
		}),
	)
	if err != nil {
		slog.Error("collector dial failed", "err", err)
		return 1
	}
	defer func() {
		if err := conn.Close(); err != nil {
			slog.Warn("collector connection close failed", "err", err)
		}
	}()

	lis, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.GRPCPort))
	if err != nil {
		slog.Error("grpc listen failed", "err", err)
		return 1
	}
	if err := serve(ctx, cfg, lis, detpb.NewCollectorClient(conn), time.Now); err != nil {
		slog.Error("detector failed", "err", err)
		return 1
	}
	return 0
}

// newGRPCServer는 Detector 서비스와 gRPC 표준 health 서비스를 등록한 서버를 만든다.
func newGRPCServer(engine *detect.Engine) (*grpc.Server, *health.Server) {
	gs := grpc.NewServer()
	detpb.RegisterDetectorServer(gs, &detectorServer{engine: engine})
	hs := health.NewServer()
	healthpb.RegisterHealthServer(gs, hs)
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	return gs, hs
}

// serve는 gRPC 서버와 판정 루프를 돌리고, ctx가 끝나면 차례로 멈춘다.
func serve(ctx context.Context, cfg config.DetectorConfig, lis net.Listener, client detpb.CollectorClient, now func() time.Time) error {
	engine := detect.NewEngine(cfg, client, now)
	gs, hs := newGRPCServer(engine)

	serveErr := make(chan error, 1)
	go func() { serveErr <- gs.Serve(lis) }()

	// 판정 루프: 시작하자마자 한 번 판정하고, 그 뒤로 판정 주기마다 반복한다.
	// loopCtx가 끝나면 지금 하던 판정을 마친 뒤 멈춘다.
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
	var wg sync.WaitGroup
	wg.Go(func() {
		ticker := time.NewTicker(cfg.EvalInterval)
		defer ticker.Stop()
		for {
			engine.Step()
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
			}
		}
	})

	select {
	case <-ctx.Done():
		// 종료 순서: health NOT_SERVING → 판정 루프 정지 → gRPC 서버 정지(최대 5초 대기) → (run에서) Collector 연결 닫기
		slog.Info("detector stopping")
		hs.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
		stopLoop()
		wg.Wait()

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
		return <-serveErr // GracefulStop 뒤에는 nil
	case err := <-serveErr:
		// 리스너 오류 등으로 서버가 먼저 멈췄다.
		stopLoop()
		wg.Wait()
		return err
	}
}
