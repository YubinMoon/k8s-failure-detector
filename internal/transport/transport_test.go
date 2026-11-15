package transport

import (
	"context"
	"net"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

var startedAt = time.Date(2026, 11, 13, 5, 0, 0, 0, time.UTC)

// fake는 호출 번째(0부터)에 따라 응답을 정하는 가짜 Collector다.
type fake struct {
	pb.UnimplementedCollectorServer
	report    func(ctx context.Context, call int) error
	heartbeat func(call int) error

	mu         sync.Mutex
	attempts   [][]uint64 // 받은 모든 묶음의 순번
	accepted   [][]uint64 // 성공으로 응답한 묶음의 순번
	heartbeats []*pb.Heartbeat
}

func (f *fake) Report(ctx context.Context, b *pb.ReportBatch) (*pb.Ack, error) {
	var seqs []uint64
	for _, r := range b.Reports {
		seqs = append(seqs, r.Seq)
	}
	f.mu.Lock()
	call := len(f.attempts)
	f.attempts = append(f.attempts, seqs)
	f.mu.Unlock()
	if f.report != nil {
		if err := f.report(ctx, call); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	f.accepted = append(f.accepted, seqs)
	f.mu.Unlock()
	return &pb.Ack{}, nil
}

func (f *fake) Heartbeat(_ context.Context, h *pb.Heartbeat) (*pb.Ack, error) {
	f.mu.Lock()
	call := len(f.heartbeats)
	f.heartbeats = append(f.heartbeats, h)
	f.mu.Unlock()
	if f.heartbeat != nil {
		if err := f.heartbeat(call); err != nil {
			return nil, err
		}
	}
	return &pb.Ack{}, nil
}

func (f *fake) snapshot() (attempts, accepted [][]uint64, hbs []*pb.Heartbeat) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]uint64(nil), f.attempts...), append([][]uint64(nil), f.accepted...), append([]*pb.Heartbeat(nil), f.heartbeats...)
}

func testConfig() config.Config {
	return config.Config{
		SendInterval:      5 * time.Millisecond,
		HeartbeatInterval: 5 * time.Millisecond,
		CollectorTimeout:  time.Second,
		SendBackoffMax:    20 * time.Millisecond,
		QueueCapacity:     100,
		BatchMaxReports:   20,
	}
}

func newSender(t *testing.T, f *fake, cfg config.Config) *Sender {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	pb.RegisterCollectorServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return NewSender(pb.NewCollectorClient(conn), cfg, Identity{AgentID: "agent-a", Node: "node-a", StartedAt: startedAt})
}

func enqueue(s *Sender, n int) {
	for range n {
		s.Enqueue(&pb.Report{})
	}
}

func counters(s *Sender) (failures, dropped uint64, queued int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failures, s.dropped, len(s.queue)
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("시간 안에 충족되지 않음: %s", what)
}

// run은 fn을 고루틴으로 돌리고, 테스트가 끝날 때 멈추고 기다린다.
func run(t *testing.T, fn func(context.Context)) (cancel func(), done <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan struct{})
	go func() { fn(ctx); close(ch) }()
	t.Cleanup(func() { cancel(); <-ch })
	return cancel, ch
}

func TestRun(t *testing.T) {
	failFirst := func(n int, c codes.Code) func(context.Context, int) error {
		return func(_ context.Context, call int) error {
			if call < n {
				return status.Error(c, "injected")
			}
			return nil
		}
	}
	tests := []struct {
		name         string
		batchMax     int
		timeout      time.Duration
		enqueue      int
		report       func(context.Context, int) error
		wantAccepted [][]uint64
		wantAttempts [][]uint64
		wantFailures uint64
		wantDropped  uint64
	}{
		{name: "정상", batchMax: 20, enqueue: 3,
			wantAccepted: [][]uint64{{0, 1, 2}}, wantAttempts: [][]uint64{{0, 1, 2}}},
		{name: "Unavailable이면 같은 순번을 다시 보냄", batchMax: 20, enqueue: 3, report: failFirst(2, codes.Unavailable),
			wantAccepted: [][]uint64{{0, 1, 2}}, wantAttempts: [][]uint64{{0, 1, 2}, {0, 1, 2}, {0, 1, 2}}, wantFailures: 2},
		{name: "응답이 제한 시간보다 늦으면 다시 보냄", batchMax: 20, timeout: 50 * time.Millisecond, enqueue: 2,
			report: func(ctx context.Context, call int) error {
				if call == 0 {
					<-ctx.Done() // 클라이언트 제한 시간이 지날 때까지 응답하지 않는다
					return ctx.Err()
				}
				return nil
			},
			wantAccepted: [][]uint64{{0, 1}}, wantAttempts: [][]uint64{{0, 1}, {0, 1}}, wantFailures: 1},
		{name: "InvalidArgument 묶음은 버리고 다음으로 넘어감", batchMax: 2, enqueue: 3, report: failFirst(1, codes.InvalidArgument),
			wantAccepted: [][]uint64{{2}}, wantAttempts: [][]uint64{{0, 1}, {2}}, wantFailures: 1, wantDropped: 2},
		{name: "묶음 상한을 넘지 않고 이어서 보냄", batchMax: 2, enqueue: 5,
			wantAccepted: [][]uint64{{0, 1}, {2, 3}, {4}}, wantAttempts: [][]uint64{{0, 1}, {2, 3}, {4}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.BatchMaxReports = tc.batchMax
			if tc.timeout > 0 {
				cfg.CollectorTimeout = tc.timeout
			}
			f := &fake{report: tc.report}
			s := newSender(t, f, cfg)
			enqueue(s, tc.enqueue)
			run(t, s.Run)

			eventually(t, "큐가 비워짐", func() bool { _, _, q := counters(s); return q == 0 })
			attempts, accepted, _ := f.snapshot()
			if !reflect.DeepEqual(accepted, tc.wantAccepted) {
				t.Errorf("accepted = %v, want %v", accepted, tc.wantAccepted)
			}
			if !reflect.DeepEqual(attempts, tc.wantAttempts) {
				t.Errorf("attempts = %v, want %v", attempts, tc.wantAttempts)
			}
			if failures, dropped, _ := counters(s); failures != tc.wantFailures || dropped != tc.wantDropped {
				t.Errorf("failures, dropped = %d, %d, want %d, %d", failures, dropped, tc.wantFailures, tc.wantDropped)
			}
		})
	}
}

func TestQueueOverflowDropsOldest(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	f := &fake{report: func(context.Context, int) error {
		if down.Load() {
			return status.Error(codes.Unavailable, "down")
		}
		return nil
	}}
	cfg := testConfig()
	cfg.QueueCapacity = 3
	s := newSender(t, f, cfg)
	run(t, s.Run)

	enqueue(s, 5)
	eventually(t, "전송 실패가 기록됨", func() bool { n, _, _ := counters(s); return n > 0 })
	if _, dropped, queued := counters(s); dropped != 2 || queued != 3 {
		t.Fatalf("dropped, queued = %d, %d, want 2, 3", dropped, queued)
	}
	down.Store(false)
	eventually(t, "큐가 비워짐", func() bool { _, _, q := counters(s); return q == 0 })
	if _, accepted, _ := f.snapshot(); !reflect.DeepEqual(accepted, [][]uint64{{2, 3, 4}}) {
		t.Errorf("accepted = %v, want [[2 3 4]]", accepted)
	}
	if _, dropped, _ := counters(s); dropped != 2 {
		t.Errorf("dropped = %d, want 2", dropped)
	}
}

// 전송 중인 묶음의 앞부분이 큐 넘침으로 버려져도, 성공 뒤 순번으로 지워 다시 보내거나 뒤 보고를 잃지 않는다.
// Collector가 받은 seq 0이 버린 수에 1건 들어가는 현재 동작을 고정한다(1차 계획 6절).
func TestOverflowDuringSend(t *testing.T) {
	release := make(chan struct{})
	f := &fake{report: func(ctx context.Context, call int) error {
		if call > 0 {
			return nil
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	cfg := testConfig()
	cfg.QueueCapacity, cfg.BatchMaxReports = 3, 2
	s := newSender(t, f, cfg)
	enqueue(s, 3)
	run(t, s.Run)

	eventually(t, "첫 묶음이 전송 중", func() bool { attempts, _, _ := f.snapshot(); return len(attempts) == 1 })
	enqueue(s, 1) // 큐가 가득 차 seq 0이 버려진다
	if _, dropped, queued := counters(s); dropped != 1 || queued != 3 {
		t.Fatalf("dropped, queued = %d, %d, want 1, 3", dropped, queued)
	}
	close(release)
	eventually(t, "큐가 비워짐", func() bool { _, _, q := counters(s); return q == 0 })
	if _, accepted, _ := f.snapshot(); !reflect.DeepEqual(accepted, [][]uint64{{0, 1}, {2, 3}}) {
		t.Errorf("accepted = %v, want [[0 1] [2 3]]", accepted)
	}
	if failures, dropped, _ := counters(s); failures != 0 || dropped != 1 {
		t.Errorf("failures, dropped = %d, %d, want 0, 1", failures, dropped)
	}
}

func TestRunFlushesOnceOnCancel(t *testing.T) {
	f := &fake{}
	cfg := testConfig()
	cfg.SendInterval = time.Hour // 주기 전송이 일어나지 않게 한다
	cfg.SendBackoffMax = time.Hour
	cfg.BatchMaxReports = 2
	s := newSender(t, f, cfg)
	cancel, done := run(t, s.Run)
	enqueue(s, 3)
	cancel()
	<-done
	if _, accepted, _ := f.snapshot(); !reflect.DeepEqual(accepted, [][]uint64{{0, 1}}) {
		t.Errorf("accepted = %v, want [[0 1]] (한 묶음만)", accepted)
	}
}

func TestHeartbeat(t *testing.T) {
	f := &fake{heartbeat: func(call int) error {
		if call < 2 {
			return status.Error(codes.Unavailable, "down")
		}
		return nil
	}}
	cfg := testConfig()
	cfg.QueueCapacity = 1
	s := newSender(t, f, cfg)
	enqueue(s, 2) // 1건이 버려진다
	run(t, s.RunHeartbeat)

	eventually(t, "Heartbeat 4건", func() bool { _, _, hbs := f.snapshot(); return len(hbs) >= 4 })
	_, _, hbs := f.snapshot()
	wantFailures := []uint64{0, 1, 2, 2} // 실패한 호출도 순번을 쓰고, 실패 수는 다음 Heartbeat부터 실린다
	for i, h := range hbs[:4] {
		if h.Seq != uint64(i) || h.SendFailures != wantFailures[i] || h.DroppedReports != 1 {
			t.Errorf("hb[%d]: seq=%d failures=%d dropped=%d, want %d, %d, 1", i, h.Seq, h.SendFailures, h.DroppedReports, i, wantFailures[i])
		}
		if h.AgentId != "agent-a" || h.Node != "node-a" || !h.StartedAt.AsTime().Equal(startedAt) {
			t.Errorf("hb[%d]: identity = %q, %q, %v", i, h.AgentId, h.Node, h.StartedAt.AsTime())
		}
		if age := time.Since(h.SentAt.AsTime()); age < 0 || age > time.Minute {
			t.Errorf("hb[%d]: sent_at = %v (보낸 때의 시각이 아님)", i, h.SentAt.AsTime())
		}
	}
}

// 연결할 수 없는 주소로의 RPC는 연결을 기다리지 않고 Unavailable로 끝나야 한다.
func TestDialFailsFast(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	_ = lis.Close() // 닫힌 포트

	cfg := testConfig()
	cfg.CollectorAddr = addr
	conn, err := Dial(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err = pb.NewCollectorClient(conn).Report(ctx, &pb.ReportBatch{})
	if status.Code(err) != codes.Unavailable {
		t.Errorf("code = %v (%v), want Unavailable", status.Code(err), err)
	}
}
