// Package transport는 보고를 크기가 정해진 큐에 보관해 Collector로 보내고 Heartbeat를 전송한다.
package transport

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

type Identity struct {
	AgentID, Node string
	StartedAt     time.Time
}

// Dial은 Collector 연결을 만든다. 실제 연결은 첫 RPC 때 열린다.
// WaitForReady를 쓰지 않으므로 연결이 끊긴 동안의 RPC는 바로 Unavailable로 실패한다.
func Dial(cfg config.Config) (*grpc.ClientConn, error) {
	return grpc.NewClient(cfg.CollectorAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           backoff.Config{BaseDelay: time.Second, Multiplier: 1.6, Jitter: 0.2, MaxDelay: cfg.SendBackoffMax},
			MinConnectTimeout: cfg.CollectorTimeout,
		}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: 3 * time.Second, PermitWithoutStream: true}),
	)
}

type Sender struct {
	client pb.CollectorClient
	cfg    config.Config
	id     Identity

	mu                sync.Mutex
	queue             []*pb.Report // 순번 오름차순
	nextSeq           uint64
	failures, dropped uint64
}

func NewSender(client pb.CollectorClient, cfg config.Config, id Identity) *Sender {
	return &Sender{client: client, cfg: cfg, id: id}
}

// Enqueue는 r.Seq를 매기고 큐에 넣는다. 블로킹하지 않는다. 큐가 가득 차면 가장 오래된 보고를 버린다.
func (s *Sender) Enqueue(r *pb.Report) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.Seq = s.nextSeq
	s.nextSeq++
	if len(s.queue) >= s.cfg.QueueCapacity {
		s.queue = s.queue[1:]
		s.dropped++
	}
	s.queue = append(s.queue, r)
}

// Run은 보고 전송 루프다. ctx가 끝나면 남은 보고를 한 번 더 보내 보고 돌아온다.
func (s *Sender) Run(ctx context.Context) {
	wait := s.cfg.SendInterval
	for {
		select {
		case <-ctx.Done():
			s.send(context.Background())
			return
		case <-time.After(wait):
		}
		for {
			retry, more := s.send(ctx)
			if retry {
				wait = min(wait*2, s.cfg.SendBackoffMax)
				break
			}
			wait = s.cfg.SendInterval
			if !more {
				break
			}
		}
	}
}

// send는 큐 앞의 한 묶음을 보낸다. retry는 묶음을 큐에 둔 채 나중에 다시 보내야 함을,
// more는 묶음을 큐에서 지웠고 큐에 보고가 더 남았음을 뜻한다.
func (s *Sender) send(ctx context.Context) (retry, more bool) {
	s.mu.Lock()
	batch := s.queue[:min(len(s.queue), s.cfg.BatchMaxReports)]
	s.mu.Unlock()
	if len(batch) == 0 {
		return false, false
	}
	last := batch[len(batch)-1].Seq

	rpcCtx, cancel := context.WithTimeout(ctx, s.cfg.CollectorTimeout)
	_, err := s.client.Report(rpcCtx, &pb.ReportBatch{Reports: batch})
	cancel()
	if err != nil && ctx.Err() != nil {
		return true, false // 종료 중 취소된 호출은 Collector 실패가 아니다. 종료 전송에서 다시 보낸다.
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	code := status.Code(err)
	if err != nil {
		s.failures++
		slog.Warn("report send failed", "code", code, "reports", len(batch), "err", err)
	}
	if code == codes.Unavailable || code == codes.DeadlineExceeded {
		return true, false
	}
	// 전송 중에 큐가 넘쳐 묶음의 앞부분이 이미 버려졌을 수 있으므로 순번으로 지운다.
	n := 0
	for n < len(s.queue) && s.queue[n].Seq <= last {
		n++
	}
	s.queue = s.queue[n:]
	if err != nil {
		s.dropped += uint64(n)
	}
	return false, len(s.queue) > 0
}

// RunHeartbeat은 Heartbeat 루프다. 시작 즉시 1회, 이후 HeartbeatInterval마다 보낸다. 재시도하지 않는다.
func (s *Sender) RunHeartbeat(ctx context.Context) {
	t := time.NewTicker(s.cfg.HeartbeatInterval)
	defer t.Stop()
	for seq := uint64(0); ; seq++ {
		s.mu.Lock()
		hb := &pb.Heartbeat{
			AgentId:        s.id.AgentID,
			Node:           s.id.Node,
			Seq:            seq,
			StartedAt:      timestamppb.New(s.id.StartedAt),
			SentAt:         timestamppb.Now(),
			SendFailures:   s.failures,
			DroppedReports: s.dropped,
		}
		s.mu.Unlock()

		rpcCtx, cancel := context.WithTimeout(ctx, s.cfg.CollectorTimeout)
		_, err := s.client.Heartbeat(rpcCtx, hb)
		cancel()
		if err != nil && ctx.Err() == nil {
			s.mu.Lock()
			s.failures++
			s.mu.Unlock()
			slog.Warn("heartbeat send failed", "seq", seq, "err", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
