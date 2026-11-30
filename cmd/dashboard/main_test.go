package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

var testNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// fakeCollector는 빈 응답을 돌려주는 가짜 Collector gRPC 서버다.
type fakeCollector struct {
	detpb.UnimplementedCollectorServer
}

func (fakeCollector) Query(context.Context, *detpb.QueryRequest) (*detpb.QueryResponse, error) {
	return &detpb.QueryResponse{}, nil
}

// fakeTopology는 빈 연결 조회 결과를 돌려주는 가짜 Collector gRPC 서버(detection.Topology)다.
type fakeTopology struct {
	detpb.UnimplementedTopologyServer
}

func (fakeTopology) QueryConnections(context.Context, *detpb.QueryRequest) (*detpb.QueryConnectionsResponse, error) {
	return &detpb.QueryConnectionsResponse{}, nil
}

// fakeDetector는 cart 서비스 하나가 UP인 판정 결과를 돌려주는 가짜 Detection Engine gRPC 서버다.
// entered가 있으면 호출이 들어왔음을 알리고, release가 닫힐 때까지 응답하지 않는다.
type fakeDetector struct {
	detpb.UnimplementedDetectorServer
	entered chan struct{}
	release chan struct{}
}

func (d *fakeDetector) GetState(context.Context, *detpb.GetStateRequest) (*detpb.State, error) {
	if d.entered != nil {
		d.entered <- struct{}{}
		<-d.release
	}
	return &detpb.State{
		GeneratedAt: timestamppb.New(testNow),
		Observation: &detpb.Observation{Ok: true, LastSuccessAt: timestamppb.New(testNow)},
		Summary:     &detpb.Summary{Services: 1, Up: 1},
		Services:    []*detpb.Service{{Id: "shop/cart", Name: "cart", Status: detpb.ServiceStatus_SERVICE_STATUS_UP}},
	}, nil
}

// dialBuf는 bufconn 리스너에 붙는 gRPC 클라이언트 연결을 만든다.
func dialBuf(t *testing.T, lis *bufconn.Listener) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// startServe는 가짜 Collector·Detection Engine에 붙은 Dashboard를 띄우고 주소, 종료 함수, serve 결과를 돌려준다.
func startServe(t *testing.T, det *fakeDetector) (string, context.CancelFunc, chan error) {
	t.Helper()
	grpcLis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	detpb.RegisterCollectorServer(gs, fakeCollector{})
	detpb.RegisterTopologyServer(gs, fakeTopology{})
	detpb.RegisterDetectorServer(gs, det)
	go func() { _ = gs.Serve(grpcLis) }()
	t.Cleanup(gs.Stop)
	conn := dialBuf(t, grpcLis)

	cfg, err := config.LoadDashboard(func(k string) string {
		return map[string]string{"COLLECTOR_ADDR": "collector:9000", "DETECTOR_ADDR": "detector:9001"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, cfg, lis, detpb.NewCollectorClient(conn), detpb.NewTopologyClient(conn), detpb.NewDetectorClient(conn),
			func() time.Time { return testNow })
	}()
	return "http://" + lis.Addr().String(), cancel, done
}

func httpGet(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// waitDone은 serve가 오류 없이 끝나는지 본다.
func waitDone(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve 종료 오류: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("종료 신호 뒤 serve가 끝나지 않았다")
	}
}

// 실제 HTTP 서버로 화면과 /healthz를 확인하고 종료 신호로 멈춘다.
func TestServe(t *testing.T) {
	base, cancel, done := startServe(t, &fakeDetector{})

	code, body := httpGet(t, base+"/?range=1m")
	if code != http.StatusOK {
		t.Fatalf("화면 응답 = %d", code)
	}
	for _, want := range []string{`<meta http-equiv="refresh" content="5">`, "cart", "UP", "12:00:00 UTC"} {
		if !strings.Contains(body, want) {
			t.Errorf("화면에 %q가 없다", want)
		}
	}
	if code, body := httpGet(t, base+"/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz = %d %q", code, body)
	}
	// 서비스 토폴로지는 같은 Collector 연결의 detection.Topology로 조회한다. 연결 보고가 없으면 cart는 "연결 없음"이다.
	code, body = httpGet(t, base+"/topology")
	if code != http.StatusOK {
		t.Fatalf("서비스 토폴로지 응답 = %d", code)
	}
	for _, want := range []string{"서비스 토폴로지", `data-node="shop/cart"`, "연결 없음", "12:00:00 UTC"} {
		if !strings.Contains(body, want) {
			t.Errorf("서비스 토폴로지에 %q가 없다", want)
		}
	}

	cancel()
	waitDone(t, done)
}

// 종료 신호를 받으면 새 연결은 받지 않고, 처리 중인 요청은 마친 뒤 멈춘다.
func TestServeFinishesRequestOnShutdown(t *testing.T) {
	det := &fakeDetector{entered: make(chan struct{}), release: make(chan struct{})}
	base, cancel, done := startServe(t, det)

	codes := make(chan int, 1)
	go func() {
		resp, err := http.Get(base + "/")
		if err != nil {
			codes <- 0
			return
		}
		_ = resp.Body.Close()
		codes <- resp.StatusCode
	}()
	select {
	case <-det.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("요청이 Detection Engine 조회에 들어오지 않았다")
	}

	cancel()
	// 리스너가 닫혀 새 연결이 거부될 때까지 기다린다(종료가 시작됐다는 뜻).
	addr := strings.TrimPrefix(base, "http://")
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			break
		}
		_ = c.Close()
		if time.Now().After(deadline) {
			t.Fatal("종료 신호 뒤에도 새 연결을 받는다")
		}
		time.Sleep(10 * time.Millisecond)
	}

	close(det.release)
	if code := <-codes; code != http.StatusOK {
		t.Errorf("처리 중이던 요청 응답 = %d, 기대 200", code)
	}
	waitDone(t, done)
}
