package probe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

const (
	protoGRPC = pb.ProbeProtocol_PROBE_PROTOCOL_GRPC
	protoHTTP = pb.ProbeProtocol_PROBE_PROTOCOL_HTTP
	protoTCP  = pb.ProbeProtocol_PROBE_PROTOCOL_TCP

	resTimeout    = pb.ProbeResult_PROBE_RESULT_TIMEOUT
	resRefused    = pb.ProbeResult_PROBE_RESULT_REFUSED
	resHTTPError  = pb.ProbeResult_PROBE_RESULT_HTTP_ERROR
	resNotServing = pb.ProbeResult_PROBE_RESULT_GRPC_NOT_SERVING
)

func readiness(h corev1.ProbeHandler) *corev1.Probe { return &corev1.Probe{ProbeHandler: h} }

func httpGetProbe(port intstr.IntOrString, path string, scheme corev1.URIScheme) *corev1.Probe {
	return readiness(corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
		Port: port, Path: path, Scheme: scheme, Host: "ignored.example",
	}})
}

func tcpPort(name string, port int32) corev1.ContainerPort {
	return corev1.ContainerPort{Name: name, ContainerPort: port}
}

func TestTargetFor(t *testing.T) {
	svc := "hipstershop.CartService"
	execProbe := readiness(corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"true"}}})
	udp := corev1.ContainerPort{ContainerPort: 53, Protocol: corev1.ProtocolUDP}
	one := func(p *corev1.Probe, ports ...corev1.ContainerPort) []corev1.Container {
		return []corev1.Container{{ReadinessProbe: p, Ports: ports}}
	}
	running := func(c []corev1.Container) *corev1.Pod {
		return &corev1.Pod{
			Spec:   corev1.PodSpec{Containers: c},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.5"},
		}
	}
	withPort := one(nil, tcpPort("", 8080))
	hostNet := running(withPort)
	hostNet.Spec.HostNetwork = true
	pending := running(withPort)
	pending.Status.Phase = corev1.PodPending
	noIP := running(withPort)
	noIP.Status.PodIP = ""
	ipv6 := running(withPort)
	ipv6.Status.PodIP = "fd00::5"

	tests := []struct {
		name string
		pod  *corev1.Pod
		want Target
	}{
		{"grpc", running(one(readiness(corev1.ProbeHandler{GRPC: &corev1.GRPCAction{Port: 7070}}), tcpPort("", 9999))),
			Target{Protocol: protoGRPC, Address: "10.0.0.5:7070"}},
		{"grpc service 지정", running(one(readiness(corev1.ProbeHandler{GRPC: &corev1.GRPCAction{Port: 7070, Service: &svc}}))),
			Target{Protocol: protoGRPC, Address: "10.0.0.5:7070", Service: svc}},
		{"httpGet 숫자 포트", running(one(httpGetProbe(intstr.FromInt32(8080), "/_healthz", corev1.URISchemeHTTP))),
			Target{Protocol: protoHTTP, Address: "10.0.0.5:8080", Scheme: "http", Path: "/_healthz"}},
		{"httpGet 이름 포트", running(one(httpGetProbe(intstr.FromString("web"), "/ready", ""), tcpPort("admin", 9000), tcpPort("web", 8081))),
			Target{Protocol: protoHTTP, Address: "10.0.0.5:8081", Scheme: "http", Path: "/ready"}},
		{"httpGet HTTPS", running(one(httpGetProbe(intstr.FromInt32(8443), "/h", corev1.URISchemeHTTPS))),
			Target{Protocol: protoHTTP, Address: "10.0.0.5:8443", Scheme: "https", Path: "/h"}},
		{"httpGet 경로 없음", running(one(httpGetProbe(intstr.FromInt32(8080), "", ""))),
			Target{Protocol: protoHTTP, Address: "10.0.0.5:8080", Scheme: "http", Path: "/"}},
		{"tcpSocket", running(one(readiness(corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(6379)}}), tcpPort("", 1111))),
			Target{Protocol: protoTCP, Address: "10.0.0.5:6379"}},
		{"readinessProbe 없음 → 첫 TCP 포트", running(one(nil, udp, corev1.ContainerPort{ContainerPort: 6379, Protocol: corev1.ProtocolTCP}, tcpPort("", 7000))),
			Target{Protocol: protoTCP, Address: "10.0.0.5:6379"}},
		{"UDP 포트만 있음", running(one(nil, udp)), Target{}},
		{"포트 없음", running(one(nil)), Target{}},
		{"exec → 포트 대체", running(one(execProbe, tcpPort("", 8080))),
			Target{Protocol: protoTCP, Address: "10.0.0.5:8080"}},
		{"exec, 포트 없음", running(one(execProbe)), Target{}},
		{"둘째 컨테이너에만 Probe 정의", running([]corev1.Container{
			{Ports: []corev1.ContainerPort{tcpPort("", 8080)}},
			{ReadinessProbe: readiness(corev1.ProbeHandler{GRPC: &corev1.GRPCAction{Port: 9555}})},
		}), Target{Protocol: protoGRPC, Address: "10.0.0.5:9555"}},
		{"이름 포트를 못 찾음 → 포트 대체", running(one(httpGetProbe(intstr.FromString("nope"), "/", ""), tcpPort("web", 8081))),
			Target{Protocol: protoTCP, Address: "10.0.0.5:8081"}},
		{"범위 밖 포트 → 포트 대체", running(one(readiness(corev1.ProbeHandler{GRPC: &corev1.GRPCAction{Port: 0}}), tcpPort("", 8080))),
			Target{Protocol: protoTCP, Address: "10.0.0.5:8080"}},
		{"hostNetwork", hostNet, Target{}},
		{"phase Pending", pending, Target{}},
		{"IP 없음", noIP, Target{}},
		{"IPv6", ipv6, Target{Protocol: protoTCP, Address: "[fd00::5]:8080"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := TargetFor(tc.pod); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// closedAddr는 연결이 거부되는 주소를 돌려준다(Listen 후 바로 닫음).
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func deadline(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// checkLatency는 성공일 때만 지연 시간이 있고 0보다 큰지 확인한다.
func checkLatency(t *testing.T, name string, result pb.ProbeResult, ms *float64) {
	t.Helper()
	if result != resultOK {
		if ms != nil {
			t.Errorf("%s: result=%v인데 latency_ms=%v", name, result, *ms)
		}
	} else if ms == nil || *ms <= 0 {
		t.Errorf("%s: 성공인데 latency_ms=%v", name, ms)
	}
}

func checkProbe(t *testing.T, got *pb.Probe, tgt Target, want pb.ProbeResult, wantStatus uint32) {
	t.Helper()
	if got.Result != want {
		t.Errorf("result=%v, want %v", got.Result, want)
	}
	if got.Protocol == nil || *got.Protocol != tgt.Protocol || got.Address == nil || *got.Address != tgt.Address {
		t.Errorf("protocol=%v address=%v, want %v %q", got.Protocol, got.Address, tgt.Protocol, tgt.Address)
	}
	if (wantStatus == 0) != (got.HttpStatus == nil) || got.GetHttpStatus() != wantStatus {
		t.Errorf("http_status=%v, want %d(0=없음)", got.HttpStatus, wantStatus)
	}
	checkLatency(t, "probe", got.Result, got.LatencyMs)
}

func TestCheckNotApplicable(t *testing.T) {
	got := Check(deadline(t, time.Second), Target{})
	if got.Result != pb.ProbeResult_PROBE_RESULT_NOT_APPLICABLE || got.Protocol != nil || got.Address != nil ||
		got.LatencyMs != nil || got.HttpStatus != nil {
		t.Errorf("got %v", got)
	}
}

func TestCheckHTTP(t *testing.T) {
	release := make(chan struct{})
	var followed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/503", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	mux.HandleFunc("/302", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/followed", http.StatusFound) })
	mux.HandleFunc("/followed", func(http.ResponseWriter, *http.Request) { followed.Store(true) })
	mux.HandleFunc("/slow", func(http.ResponseWriter, *http.Request) { <-release })
	plain := httptest.NewServer(mux)
	secure := httptest.NewTLSServer(mux)
	t.Cleanup(func() { close(release); plain.Close(); secure.Close() })
	addr := func(s *httptest.Server) string { return strings.SplitN(s.URL, "://", 2)[1] }

	tests := []struct {
		name, scheme, addr, path string
		timeout                  time.Duration
		want                     pb.ProbeResult
		wantStatus               uint32
	}{
		{"200", "http", addr(plain), "/ok", time.Second, resultOK, 200},
		{"503", "http", addr(plain), "/503", time.Second, resHTTPError, 503},
		{"302는 따라가지 않고 성공", "http", addr(plain), "/302", time.Second, resultOK, 302},
		{"응답 지연", "http", addr(plain), "/slow", 100 * time.Millisecond, resTimeout, 0},
		{"닫힌 포트", "http", closedAddr(t), "/ok", time.Second, resRefused, 0},
		{"https 자체 서명 인증서", "https", addr(secure), "/ok", time.Second, resultOK, 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tgt := Target{Protocol: protoHTTP, Address: tc.addr, Scheme: tc.scheme, Path: tc.path}
			checkProbe(t, Check(deadline(t, tc.timeout), tgt), tgt, tc.want, tc.wantStatus)
		})
	}
	if followed.Load() {
		t.Error("리다이렉트를 따라갔다")
	}
}

func TestCheckTCP(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	t.Cleanup(cancel)

	tests := []struct {
		name string
		ctx  context.Context
		addr string
		want pb.ProbeResult
	}{
		{"열린 포트", deadline(t, time.Second), l.Addr().String(), resultOK},
		{"닫힌 포트", deadline(t, time.Second), closedAddr(t), resRefused},
		{"이미 지난 deadline", expired, l.Addr().String(), resTimeout},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tgt := Target{Protocol: protoTCP, Address: tc.addr}
			checkProbe(t, Check(tc.ctx, tgt), tgt, tc.want, 0)
		})
	}
}

type countingListener struct {
	net.Listener
	accepts atomic.Int32
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.accepts.Add(1)
	}
	return c, err
}

// slowHealth는 요청이 취소될 때까지 응답하지 않는다.
type slowHealth struct {
	grpc_health_v1.UnimplementedHealthServer
}

func (slowHealth) Check(ctx context.Context, _ *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// serveGRPC는 127.0.0.1:0에 gRPC 서버를 띄운다. hs가 nil이면 health 서비스를 등록하지 않는다.
func serveGRPC(t *testing.T, hs grpc_health_v1.HealthServer) *countingListener {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &countingListener{Listener: inner}
	srv := grpc.NewServer()
	if hs != nil {
		grpc_health_v1.RegisterHealthServer(srv, hs)
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	return l
}

func TestGRPCHealth(t *testing.T) {
	serving := health.NewServer() // 서비스 ""는 SERVING으로 시작한다
	serving.SetServingStatus("down", grpc_health_v1.HealthCheckResponse_NOT_SERVING)
	notServing := health.NewServer()
	notServing.SetServingStatus("", grpc_health_v1.HealthCheckResponse_NOT_SERVING)

	tests := []struct {
		name     string
		addr     string // ""이면 hs로 서버를 띄운다
		hs       grpc_health_v1.HealthServer
		service  string // Check에만 쓴다
		timeout  time.Duration
		wantTCP  pb.ProbeResult
		wantGRPC pb.ProbeResult // 0이면 grpc == nil
	}{
		{"SERVING", "", serving, "", time.Second, resultOK, resultOK},
		{"NOT_SERVING", "", notServing, "", time.Second, resultOK, resNotServing},
		{"health 서비스 없음", "", nil, "", time.Second, resultOK, resultError},
		{"응답 지연", "", slowHealth{}, "", 200 * time.Millisecond, resultOK, resTimeout},
		{"닫힌 포트", closedAddr(t), nil, "", time.Second, resRefused, 0},
		{"service 지정 NOT_SERVING", "", serving, "down", time.Second, resultOK, resNotServing},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			addr := tc.addr
			var l *countingListener
			if addr == "" {
				l = serveGRPC(t, tc.hs)
				addr = l.Addr().String()
			}
			wantCheck := tc.wantGRPC
			if wantCheck == 0 {
				wantCheck = tc.wantTCP
			}
			tgt := Target{Protocol: protoGRPC, Address: addr, Service: tc.service}
			checkProbe(t, Check(deadline(t, tc.timeout), tgt), tgt, wantCheck, 0)
			if tc.service != "" {
				return // Node는 항상 서비스 ""를 묻는다
			}

			var before int32
			if l != nil {
				before = l.accepts.Load()
			}
			np := Node(deadline(t, tc.timeout), addr)
			if np.Address != addr {
				t.Errorf("address=%q, want %q", np.Address, addr)
			}
			if np.Tcp == nil || np.Tcp.Result != tc.wantTCP {
				t.Fatalf("tcp=%v, want %v", np.Tcp, tc.wantTCP)
			}
			checkLatency(t, "tcp", np.Tcp.Result, np.Tcp.LatencyMs)
			if tc.wantGRPC == 0 {
				if np.Grpc != nil {
					t.Errorf("grpc=%v, want nil", np.Grpc)
				}
				return
			}
			if np.Grpc == nil || np.Grpc.Result != tc.wantGRPC {
				t.Fatalf("grpc=%v, want %v", np.Grpc, tc.wantGRPC)
			}
			checkLatency(t, "grpc", np.Grpc.Result, np.Grpc.LatencyMs)
			if n := l.accepts.Load() - before; n != 1 {
				t.Errorf("Node 1회에 TCP 연결 %d번, want 1", n)
			}
		})
	}
}
