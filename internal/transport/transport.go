// Package transport는 보고를 크기가 정해진 큐에 보관해 Collector로 보내고 Heartbeat를 전송한다.
package transport

import (
	"context"
	"log/slog"
	"sync/atomic"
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

const (
	// maxBatch는 Report 호출 한 번에 담는 보고 수의 상한이다.
	maxBatch = 20
	// reconnectMaxDelay는 Collector 연결이 끊긴 뒤 다시 연결을 시도하는 간격의 상한이다.
	// 보내는 주기(5초)와 맞춘다. 길게 두면 Collector가 오래 멈췄다 돌아온 뒤 다시 붙기까지
	// 수십 초가 걸려, 노드마다 Heartbeat가 돌아오는 시각이 크게 벌어진다.
	reconnectMaxDelay = 5 * time.Second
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
			Backoff:           backoff.Config{BaseDelay: time.Second, Multiplier: 1.6, Jitter: 0.2, MaxDelay: reconnectMaxDelay},
			MinConnectTimeout: cfg.CollectorTimeout,
		}),
		// 10초마다 연결 확인을 보내고, 3초 안에 응답이 없으면 연결을 끊는다.
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: 3 * time.Second, PermitWithoutStream: true}),
	)
}

// Sender는 아직 보내지 못한 보고를 큐에 두고 Collector로 보낸다.
//
// 큐(queue, nextSeq)는 수집 루프 고루틴 하나만 만진다(Enqueue, Flush).
// 실패 수와 버린 수는 Heartbeat 고루틴도 읽으므로 atomic으로 센다.
type Sender struct {
	client pb.CollectorClient
	cfg    config.Config
	id     Identity

	queue   []*pb.Report // 순번 오름차순
	nextSeq uint64

	failures atomic.Uint64 // 실패로 끝난 Report·Heartbeat 호출 수(누적)
	dropped  atomic.Uint64 // 큐 초과나 다시 보내도 실패할 오류로 버린 보고 수(누적)
}

func NewSender(client pb.CollectorClient, cfg config.Config, id Identity) *Sender {
	return &Sender{client: client, cfg: cfg, id: id}
}

// Enqueue는 r.Seq를 매기고 큐 끝에 넣는다. 큐가 가득 차면 가장 오래된 보고를 버린다.
func (s *Sender) Enqueue(r *pb.Report) {
	r.Seq = s.nextSeq
	s.nextSeq++
	if len(s.queue) >= s.cfg.QueueCapacity {
		s.queue = s.queue[1:]
		s.dropped.Add(1)
	}
	s.queue = append(s.queue, r)
}

// Flush는 큐 앞에서부터 최대 maxBatch건씩 묶어 보낸다. 수집 주기마다 한 번 부른다.
//   - 성공: 묶음을 큐에서 지우고 다음 묶음을 보낸다.
//   - Unavailable, DeadlineExceeded: Collector가 잠시 안 되는 것이다. 묶음을 큐에 둔 채 멈추고 다음 주기에 다시 보낸다.
//   - 그 밖의 오류(InvalidArgument 등): 다시 보내도 실패하므로 묶음을 버리고 버린 수에 더한 뒤 다음 묶음을 보낸다.
func (s *Sender) Flush() {
	for len(s.queue) > 0 {
		n := min(len(s.queue), maxBatch)
		batch := s.queue[:n]

		ctx, cancel := context.WithTimeout(context.Background(), s.cfg.CollectorTimeout)
		_, err := s.client.Report(ctx, &pb.ReportBatch{Reports: batch})
		cancel()
		if err == nil {
			s.queue = s.queue[n:]
			continue
		}

		s.failures.Add(1)
		code := status.Code(err)
		slog.Warn("report send failed", "code", code, "reports", n, "queued", len(s.queue), "err", err)
		if code == codes.Unavailable || code == codes.DeadlineExceeded {
			return
		}
		s.dropped.Add(uint64(n))
		s.queue = s.queue[n:]
	}
}

// RunHeartbeat은 Heartbeat 루프다. 수집 루프와 따로 도는 고루틴에서 실행한다.
// 시작 즉시 1회, 이후 HeartbeatInterval마다 보낸다. 실패해도 다시 보내지 않고 순번만 늘린다.
func (s *Sender) RunHeartbeat(ctx context.Context) {
	t := time.NewTicker(s.cfg.HeartbeatInterval)
	defer t.Stop()
	for seq := uint64(0); ; seq++ {
		hb := &pb.Heartbeat{
			AgentId:        s.id.AgentID,
			Node:           s.id.Node,
			Seq:            seq,
			StartedAt:      timestamppb.New(s.id.StartedAt),
			SentAt:         timestamppb.Now(),
			SendFailures:   s.failures.Load(),
			DroppedReports: s.dropped.Load(),
		}

		rpcCtx, cancel := context.WithTimeout(ctx, s.cfg.CollectorTimeout)
		_, err := s.client.Heartbeat(rpcCtx, hb)
		cancel()
		// 종료 신호로 취소된 호출은 Collector 실패가 아니므로 세지 않는다.
		if err != nil && ctx.Err() == nil {
			s.failures.Add(1)
			slog.Warn("heartbeat send failed", "seq", seq, "err", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
