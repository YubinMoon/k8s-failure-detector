// Package transport는 보고를 크기가 정해진 큐에 보관해 Collector로 보내고 Heartbeat와 연결 보고를 전송한다.
package transport

import (
	"context"
	"errors"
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
// 큐(queue, nextSeq)는 수집 루프 고루틴 하나만 만진다(Enqueue, Flush, SendConnections).
// 실패 수와 버린 수는 Heartbeat 고루틴도 읽으므로 atomic으로 센다.
type Sender struct {
	client   pb.CollectorClient
	topology pb.TopologyClient // 연결 보고용. 큐에 넣지 않고 한 번만 보낸다
	cfg      config.Config
	id       Identity

	queue   []*pb.Report // 순번 오름차순
	nextSeq uint64

	failures atomic.Uint64 // 실패로 끝난 Report·Heartbeat 호출 수(누적)
	dropped  atomic.Uint64 // 큐 초과나 다시 보내도 실패할 오류로 버린 보고 수(누적)
}

// NewSender는 같은 Collector 연결(conn)로 기본 보고·Heartbeat용 클라이언트와 연결 보고용 클라이언트를 만든다.
func NewSender(conn grpc.ClientConnInterface, cfg config.Config, id Identity) *Sender {
	return &Sender{client: pb.NewCollectorClient(conn), topology: pb.NewTopologyClient(conn), cfg: cfg, id: id}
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

// ErrReportsQueued는 기본 보고가 큐에 남아 있어 연결 보고를 보내지 않았다는 뜻이다.
var ErrReportsQueued = errors.New("reports still queued, connection report skipped")

// SendConnections는 연결 보고 1건을 한 번만 보낸다. 수집 주기마다 Flush 뒤에 부른다.
// 보내지 못한 연결 보고는 큐에 넣거나 다시 보내지 않고 버린다(호출하는 쪽은 돌려받은 오류를 로그로만 남긴다).
// 연결 지도는 화면 표시용이라 지난 구간을 채울 필요가 없기 때문이다.
//   - 기본 보고가 큐에 남아 있으면(Collector가 응답하지 않아 Flush가 멈췄으면) 보내지 않고 ErrReportsQueued를 돌려준다.
//     Collector가 응답하지 않을 때 한 주기에 제한 시간을 두 번 기다리지 않게 하기 위해서다.
//   - 실패(새 서비스가 없는 이전 Collector의 Unimplemented 포함)는 실패 수(failures)에 더하지 않는다.
//     이 값은 Heartbeat의 send_failures로 대시보드에 보이므로, 섞이면 기본 보고가 잘 가는데도 실패가 늘어 보인다.
func (s *Sender) SendConnections(cr *pb.ConnectionReport) error {
	if len(s.queue) > 0 {
		return ErrReportsQueued
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.CollectorTimeout)
	defer cancel()
	_, err := s.topology.ReportConnections(ctx, cr)
	return err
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
