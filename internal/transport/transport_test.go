package transport

import (
	"context"
	"errors"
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

// fakeTopology는 연결 보고를 받는 가짜 Collector다. err가 nil이 아니면 그 오류로 답한다.
type fakeTopology struct {
	pb.UnimplementedTopologyServer
	err error

	mu  sync.Mutex
	got []string // 받은 연결 보고의 agent_id(테스트에서 보고마다 다른 값을 넣는다)
}

func (f *fakeTopology) ReportConnections(_ context.Context, r *pb.ConnectionReport) (*pb.Ack, error) {
	f.mu.Lock()
	f.got = append(f.got, r.AgentId)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return &pb.Ack{}, nil
}

func (f *fakeTopology) received() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.got...)
}

func (f *fake) snapshot() (attempts, accepted [][]uint64, hbs []*pb.Heartbeat) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]uint64(nil), f.attempts...), append([][]uint64(nil), f.accepted...), append([]*pb.Heartbeat(nil), f.heartbeats...)
}

func testConfig() config.Config {
	return config.Config{
		HeartbeatInterval: 5 * time.Millisecond,
		CollectorTimeout:  time.Second,
		QueueCapacity:     100,
	}
}

func newSender(t *testing.T, f *fake, cfg config.Config) *Sender {
	t.Helper()
	return newSenderWith(t, f, nil, cfg)
}

// newSenderWith는 topo가 nil이면 연결 보고 서비스가 없는(이전 버전) Collector에 연결한다.
func newSenderWith(t *testing.T, f *fake, topo *fakeTopology, cfg config.Config) *Sender {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	pb.RegisterCollectorServer(srv, f)
	if topo != nil {
		pb.RegisterTopologyServer(srv, topo)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return NewSender(conn, cfg, Identity{AgentID: "agent-a", Node: "node-a", StartedAt: startedAt})
}

func enqueue(s *Sender, n int) {
	for range n {
		s.Enqueue(&pb.Report{})
	}
}

func counters(s *Sender) (failures, dropped uint64, queued int) {
	return s.failures.Load(), s.dropped.Load(), len(s.queue)
}

// seqs는 from 이상 to 미만의 순번 목록이다.
func seqs(from, to uint64) []uint64 {
	var out []uint64
	for i := from; i < to; i++ {
		out = append(out, i)
	}
	return out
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
func run(t *testing.T, fn func(context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { fn(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func failFirst(n int, c codes.Code) func(context.Context, int) error {
	return func(_ context.Context, call int) error {
		if call < n {
			return status.Error(c, "injected")
		}
		return nil
	}
}

// Flush 한 번은 수집 주기 한 번의 전송이다.
func TestFlush(t *testing.T) {
	tests := []struct {
		name         string
		timeout      time.Duration
		enqueue      int
		flushes      int
		report       func(context.Context, int) error
		wantAttempts [][]uint64
		wantAccepted [][]uint64
		wantFailures uint64
		wantDropped  uint64
		wantQueued   int
	}{
		{name: "정상", enqueue: 3, flushes: 1,
			wantAttempts: [][]uint64{{0, 1, 2}}, wantAccepted: [][]uint64{{0, 1, 2}}},
		{name: "Unavailable이면 그 주기에는 멈추고 큐에 남김", enqueue: 3, flushes: 1, report: failFirst(1, codes.Unavailable),
			wantAttempts: [][]uint64{{0, 1, 2}}, wantFailures: 1, wantQueued: 3},
		{name: "Unavailable이면 다음 주기에 같은 순번을 다시 보냄", enqueue: 3, flushes: 3, report: failFirst(2, codes.Unavailable),
			wantAttempts: [][]uint64{{0, 1, 2}, {0, 1, 2}, {0, 1, 2}}, wantAccepted: [][]uint64{{0, 1, 2}}, wantFailures: 2},
		{name: "응답이 제한 시간보다 늦으면 다음 주기에 다시 보냄", timeout: 50 * time.Millisecond, enqueue: 2, flushes: 2,
			report: func(ctx context.Context, call int) error {
				if call == 0 {
					<-ctx.Done() // 클라이언트 제한 시간이 지날 때까지 응답하지 않는다
					return ctx.Err()
				}
				return nil
			},
			wantAttempts: [][]uint64{{0, 1}, {0, 1}}, wantAccepted: [][]uint64{{0, 1}}, wantFailures: 1},
		{name: "InvalidArgument 묶음은 버리고 같은 주기에 다음 묶음을 보냄", enqueue: 25, flushes: 1, report: failFirst(1, codes.InvalidArgument),
			wantAttempts: [][]uint64{seqs(0, 20), seqs(20, 25)}, wantAccepted: [][]uint64{seqs(20, 25)}, wantFailures: 1, wantDropped: 20},
		{name: "한 묶음은 최대 20건이고 큐가 빌 때까지 이어서 보냄", enqueue: 45, flushes: 1,
			wantAttempts: [][]uint64{seqs(0, 20), seqs(20, 40), seqs(40, 45)}, wantAccepted: [][]uint64{seqs(0, 20), seqs(20, 40), seqs(40, 45)}},
		{name: "큐가 비어 있으면 보내지 않음", enqueue: 0, flushes: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			if tc.timeout > 0 {
				cfg.CollectorTimeout = tc.timeout
			}
			f := &fake{report: tc.report}
			s := newSender(t, f, cfg)
			enqueue(s, tc.enqueue)
			for range tc.flushes {
				s.Flush()
			}

			attempts, accepted, _ := f.snapshot()
			if !reflect.DeepEqual(attempts, tc.wantAttempts) {
				t.Errorf("attempts = %v, want %v", attempts, tc.wantAttempts)
			}
			if !reflect.DeepEqual(accepted, tc.wantAccepted) {
				t.Errorf("accepted = %v, want %v", accepted, tc.wantAccepted)
			}
			failures, dropped, queued := counters(s)
			if failures != tc.wantFailures || dropped != tc.wantDropped || queued != tc.wantQueued {
				t.Errorf("failures, dropped, queued = %d, %d, %d, want %d, %d, %d",
					failures, dropped, queued, tc.wantFailures, tc.wantDropped, tc.wantQueued)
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

	// 수집 주기처럼 보고 하나를 넣고 바로 보낸다. Collector가 멈춰 있어 큐에 쌓인다.
	for range 5 {
		s.Enqueue(&pb.Report{})
		s.Flush()
	}
	if failures, dropped, queued := counters(s); failures != 5 || dropped != 2 || queued != 3 {
		t.Fatalf("failures, dropped, queued = %d, %d, %d, want 5, 2, 3", failures, dropped, queued)
	}

	down.Store(false)
	s.Flush()
	if _, accepted, _ := f.snapshot(); !reflect.DeepEqual(accepted, [][]uint64{{2, 3, 4}}) {
		t.Errorf("accepted = %v, want [[2 3 4]]", accepted)
	}
	if _, dropped, queued := counters(s); dropped != 2 || queued != 0 {
		t.Errorf("dropped, queued = %d, %d, want 2, 0", dropped, queued)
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

// 수집 루프의 보고 전송 실패도 별도 고루틴의 Heartbeat에 실린다.
func TestHeartbeatCarriesReportFailures(t *testing.T) {
	f := &fake{report: failFirst(1, codes.Unavailable)}
	s := newSender(t, f, testConfig())
	enqueue(s, 1)
	s.Flush()
	run(t, s.RunHeartbeat)

	eventually(t, "Heartbeat 1건", func() bool { _, _, hbs := f.snapshot(); return len(hbs) >= 1 })
	if _, _, hbs := f.snapshot(); hbs[0].SendFailures != 1 {
		t.Errorf("send_failures = %d, want 1", hbs[0].SendFailures)
	}
}

// 연결 보고는 기본 보고(Flush) 뒤에 한 번만 보내고, 실패하면 버린다.
func TestSendConnections(t *testing.T) {
	report := func(id string) *pb.ConnectionReport { return &pb.ConnectionReport{AgentId: id} }

	t.Run("기본 보고를 보낸 뒤 한 번 보냄", func(t *testing.T) {
		topo := &fakeTopology{}
		s := newSenderWith(t, &fake{}, topo, testConfig())
		enqueue(s, 1)
		s.Flush()
		if err := s.SendConnections(report("c0")); err != nil {
			t.Errorf("err = %v", err)
		}
		if got := topo.received(); !reflect.DeepEqual(got, []string{"c0"}) {
			t.Errorf("received = %v, want [c0]", got)
		}
	})

	t.Run("실패하면 다시 보내지 않고 send_failures도 늘지 않음", func(t *testing.T) {
		topo := &fakeTopology{err: status.Error(codes.Unavailable, "down")}
		s := newSenderWith(t, &fake{}, topo, testConfig())
		for _, id := range []string{"c0", "c1"} { // 수집 주기 두 번
			enqueue(s, 1)
			s.Flush()
			if err := s.SendConnections(report(id)); status.Code(err) != codes.Unavailable {
				t.Errorf("%s: code = %v, want Unavailable", id, status.Code(err))
			}
		}
		if got := topo.received(); !reflect.DeepEqual(got, []string{"c0", "c1"}) {
			t.Errorf("received = %v, want [c0 c1] (실패한 c0를 다시 보내지 않음)", got)
		}
		if failures, dropped, queued := counters(s); failures != 0 || dropped != 0 || queued != 0 {
			t.Errorf("failures, dropped, queued = %d, %d, %d, want 0, 0, 0", failures, dropped, queued)
		}
	})

	t.Run("기본 보고가 큐에 남아 있으면 보내지 않음", func(t *testing.T) {
		topo := &fakeTopology{}
		s := newSenderWith(t, &fake{report: failFirst(1, codes.Unavailable)}, topo, testConfig())
		enqueue(s, 1)
		s.Flush() // Unavailable: 보고가 큐에 남는다
		if err := s.SendConnections(report("c0")); !errors.Is(err, ErrReportsQueued) {
			t.Errorf("err = %v, want ErrReportsQueued", err)
		}
		enqueue(s, 1)
		s.Flush() // 이번에는 성공해 큐가 빈다
		if err := s.SendConnections(report("c1")); err != nil {
			t.Errorf("err = %v", err)
		}
		if got := topo.received(); !reflect.DeepEqual(got, []string{"c1"}) {
			t.Errorf("received = %v, want [c1] (c0는 버림)", got)
		}
		if failures, _, _ := counters(s); failures != 1 { // 기본 보고 실패 1번만
			t.Errorf("failures = %d, want 1", failures)
		}
	})

	t.Run("Unimplemented에도 기본 보고와 Heartbeat는 그대로", func(t *testing.T) {
		f := &fake{}
		s := newSenderWith(t, f, nil, testConfig()) // 연결 보고 서비스가 없는 Collector
		for _, id := range []string{"c0", "c1"} {
			enqueue(s, 1)
			s.Flush()
			if err := s.SendConnections(report(id)); status.Code(err) != codes.Unimplemented {
				t.Errorf("%s: code = %v, want Unimplemented", id, status.Code(err))
			}
		}
		run(t, s.RunHeartbeat)
		eventually(t, "Heartbeat 1건", func() bool { _, _, hbs := f.snapshot(); return len(hbs) >= 1 })

		_, accepted, hbs := f.snapshot()
		if !reflect.DeepEqual(accepted, [][]uint64{{0}, {1}}) {
			t.Errorf("accepted = %v, want [[0] [1]]", accepted)
		}
		if hbs[0].SendFailures != 0 || hbs[0].DroppedReports != 0 {
			t.Errorf("heartbeat send_failures, dropped = %d, %d, want 0, 0", hbs[0].SendFailures, hbs[0].DroppedReports)
		}
	})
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
