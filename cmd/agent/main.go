// agent는 노드마다 하나씩 실행되어 노드·Pod·컨테이너를 관측하고 Collector로 보낸다.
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

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/kube"
	"github.com/YubinMoon/k8s-failure-detector/internal/rate"
	"github.com/YubinMoon/k8s-failure-detector/internal/transport"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

func main() { os.Exit(run()) }

func run() int {
	started := time.Now()
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		slog.Error("invalid config", "err", err)
		return 1
	}
	slog.Info("agent starting", "config", fmt.Sprintf("%+v", cfg))
	fail := func(msg string, err error) int {
		slog.Error(msg, "err", err)
		return 1
	}

	// SIGTERM이나 SIGINT(Ctrl+C)를 받으면 ctx가 끝난다.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	// 다른 노드의 Agent가 노드 사이 측정에 쓰는 gRPC health 서버. 서비스 ""는 SERVING으로 시작한다.
	grpcSrv, healthSrv := grpc.NewServer(), health.NewServer()
	healthpb.RegisterHealthServer(grpcSrv, healthSrv)
	lis, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.GRPCPort))
	if err != nil {
		return fail("grpc listen failed", err)
	}
	go func() {
		if err := grpcSrv.Serve(lis); err != nil {
			slog.Error("grpc server stopped", "err", err)
		}
	}()

	client, err := kube.NewClient()
	if err != nil {
		return fail("kubernetes client failed", err)
	}
	conn, err := transport.Dial(cfg)
	if err != nil {
		return fail("collector dial failed", err)
	}
	sender := transport.NewSender(pb.NewCollectorClient(conn), cfg,
		transport.Identity{AgentID: cfg.PodName, Node: cfg.NodeName, StartedAt: started})

	// 고루틴 두 개를 띄운다.
	//   - 수집 루프: 주기마다 수집 → 큐에 넣기 → 전송. 종료 신호를 받으면 지금 주기를 마치고 끝난다.
	//   - Heartbeat 루프: 수집이 늦어져도 Heartbeat가 밀리지 않도록 따로 돈다.
	var wg sync.WaitGroup
	wg.Go(func() {
		c := &collector{cfg: cfg, client: client, tracker: rate.NewTracker()}
		ticker := time.NewTicker(cfg.CollectInterval)
		defer ticker.Stop()
		for {
			sender.Enqueue(c.collect())
			sender.Flush()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	wg.Go(func() { sender.RunHeartbeat(ctx) })

	<-ctx.Done()
	slog.Info("agent stopping")
	// 다른 Agent의 노드 사이 측정이 종료 중임을 먼저 알 수 있게 한다.
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	wg.Wait() // 수집 루프가 마지막 주기의 전송까지 마칠 때까지 기다린다
	grpcSrv.Stop()
	if err := conn.Close(); err != nil {
		slog.Warn("collector connection close failed", "err", err)
	}
	return 0
}
