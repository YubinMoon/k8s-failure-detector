// agent는 노드마다 하나씩 실행되어 노드·Pod·컨테이너를 관측하고 Collector로 보낸다.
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
	"sync"
	"syscall"
	"time"

	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/kube"
	"github.com/YubinMoon/k8s-failure-detector/internal/rate"
	"github.com/YubinMoon/k8s-failure-detector/internal/server"
	"github.com/YubinMoon/k8s-failure-detector/internal/transport"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

const stopTimeout = 2 * time.Second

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

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	sources := server.NewSources("procfs", "cgroup", "pod_netns", "kubernetes_api")
	httpSrv := server.NewHTTP(fmt.Sprintf(":%d", cfg.HTTPPort), sources)
	grpcSrv, health := server.NewGRPC()
	httpLis, err := net.Listen("tcp", httpSrv.Addr)
	if err != nil {
		return fail("http listen failed", err)
	}
	grpcLis, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.GRPCPort))
	if err != nil {
		return fail("grpc listen failed", err)
	}
	go func() {
		if err := httpSrv.Serve(httpLis); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server stopped", "err", err)
		}
	}()
	go func() {
		if err := grpcSrv.Serve(grpcLis); err != nil {
			slog.Error("grpc server stopped", "err", err)
		}
	}()

	client, err := kube.NewClient()
	if err != nil {
		return fail("kubernetes client failed", err)
	}
	watcher := kube.NewWatcher(client, cfg.NodeName, cfg.PodNamespace, cfg.AgentSelector,
		func(err error) { sources.Report("kubernetes_api", err) })
	conn, err := transport.Dial(cfg)
	if err != nil {
		return fail("collector dial failed", err)
	}
	sender := transport.NewSender(pb.NewCollectorClient(conn), cfg,
		transport.Identity{AgentID: cfg.PodName, Node: cfg.NodeName, StartedAt: started})
	// Sender는 수집 루프가 끝난 뒤에 멈춰야 마지막 보고까지 보낸다.
	sendCtx, stopSend := context.WithCancel(context.Background())
	defer stopSend()
	var senders, collecting sync.WaitGroup
	senders.Go(func() { sender.Run(sendCtx) })
	senders.Go(func() { sender.RunHeartbeat(sendCtx) })

	if err := watcher.Run(ctx, cfg.K8sSyncTimeout); err != nil {
		// 노드 메트릭과 Heartbeat는 API 없이도 보낸다.
		slog.Warn("kubernetes sync not finished, continuing", "err", err)
	}
	collecting.Go(func() {
		c := &collector{cfg: cfg, watcher: watcher, sources: sources, tracker: rate.NewTracker()}
		ticker := time.NewTicker(cfg.CollectInterval)
		defer ticker.Stop()
		for {
			sender.Enqueue(c.collect())
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})

	<-ctx.Done()
	slog.Info("agent stopping")
	// 다른 Agent의 노드 사이 측정이 종료 중임을 먼저 알 수 있게 한다.
	health.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	collecting.Wait()
	stopSend()
	senders.Wait()

	stopped := make(chan struct{})
	go func() {
		grpcSrv.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(stopTimeout):
		grpcSrv.Stop()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		slog.Warn("http shutdown failed", "err", err)
	}
	if err := conn.Close(); err != nil {
		slog.Warn("collector connection close failed", "err", err)
	}
	return 0
}
