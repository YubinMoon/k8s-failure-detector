// dashboard는 Detection Engine의 판정 결과와 Collector의 메트릭을 조회해 한 화면(HTML)으로 보여 준다.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/dashboard"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

const (
	// 종료 시 처리 중인 HTTP 요청이 끝나기를 기다리는 최대 시간
	stopTimeout = 5 * time.Second
	// 요청 헤더를 다 받기까지의 제한 시간. 헤더를 아주 느리게 보내 연결을 붙잡는 클라이언트를 끊는다.
	readHeaderTimeout = 5 * time.Second
	// 끊긴 gRPC 연결을 다시 시도하는 간격의 상한. gRPC 기본값(120초)이면 Collector나 Detection Engine이
	// 오래 멈췄다 돌아온 뒤 화면이 다시 값을 받기까지 수십 초가 걸린다.
	reconnectMaxDelay = 5 * time.Second
)

func main() { os.Exit(run()) }

func run() int {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))

	cfg, err := config.LoadDashboard(os.Getenv)
	if err != nil {
		slog.Error("invalid config", "err", err)
		return 1
	}
	slog.Info("dashboard starting", "config", fmt.Sprintf("%+v", cfg))

	// SIGTERM이나 SIGINT(Ctrl+C)를 받으면 ctx가 끝난다.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	// 연결은 첫 호출 때 맺어지므로 Collector·Detection Engine이 아직 없어도 시작할 수 있다.
	// 끊긴 연결은 1초 간격부터 시작해 최대 reconnectMaxDelay 간격으로 다시 시도한다.
	insecureCreds := grpc.WithTransportCredentials(insecure.NewCredentials())
	reconnect := grpc.WithConnectParams(grpc.ConnectParams{
		Backoff:           backoff.Config{BaseDelay: time.Second, Multiplier: 1.6, Jitter: 0.2, MaxDelay: reconnectMaxDelay},
		MinConnectTimeout: reconnectMaxDelay,
	})
	colConn, err := grpc.NewClient(cfg.CollectorAddr, insecureCreds, reconnect)
	if err != nil {
		slog.Error("collector dial failed", "err", err)
		return 1
	}
	defer closeConn("collector", colConn)
	detConn, err := grpc.NewClient(cfg.DetectorAddr, insecureCreds, reconnect)
	if err != nil {
		slog.Error("detector dial failed", "err", err)
		return 1
	}
	defer closeConn("detector", detConn)

	lis, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.HTTPPort))
	if err != nil {
		slog.Error("http listen failed", "err", err)
		return 1
	}
	slog.Info("dashboard listening", "addr", lis.Addr().String())
	if err := serve(ctx, cfg, lis, detpb.NewCollectorClient(colConn), detpb.NewTopologyClient(colConn), detpb.NewDetectorClient(detConn), time.Now); err != nil {
		slog.Error("dashboard failed", "err", err)
		return 1
	}
	return 0
}

func closeConn(name string, conn *grpc.ClientConn) {
	if err := conn.Close(); err != nil {
		slog.Warn(name+" connection close failed", "err", err)
	}
}

// serve는 HTTP 서버를 돌리고, ctx가 끝나면 처리 중인 요청을 마친 뒤 멈춘다.
func serve(ctx context.Context, cfg config.DashboardConfig, lis net.Listener,
	collector detpb.CollectorClient, topology detpb.TopologyClient, detector detpb.DetectorClient, now func() time.Time) error {
	srv := &http.Server{
		Handler:           dashboard.NewServer(cfg, collector, topology, detector, now).Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(lis) }()

	select {
	case <-ctx.Done():
		// 종료 순서: 리스너 닫기(새 요청 거부) → 처리 중인 요청 마치기(최대 5초) → (run에서) 두 gRPC 연결 닫기
		slog.Info("dashboard stopping")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			// 5초 안에 끝나지 않은 요청은 연결을 끊는다.
			slog.Warn("http shutdown timed out", "err", err)
			_ = srv.Close()
		}
		if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case err := <-serveErr:
		// 리스너 오류 등으로 서버가 먼저 멈췄다.
		return err
	}
}
