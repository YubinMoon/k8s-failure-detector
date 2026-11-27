// Package probe는 Pod 헬스체크 방식을 고르고, 헬스체크와 노드 사이 측정을 1회씩 실행한다.
// 측정할 때마다 연결을 새로 열고 닫는다. 재시도하지 않는다.
package probe

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

const (
	resultOK    = pb.ProbeResult_PROBE_RESULT_OK
	resultError = pb.ProbeResult_PROBE_RESULT_ERROR
)

type Target struct {
	Protocol pb.ProbeProtocol // 0(UNSPECIFIED)이면 헬스체크 대상이 아님
	Address  string           // Pod IP:port
	Scheme   string           // HTTP일 때 "http" 또는 "https"
	Path     string           // HTTP 경로
	Service  string           // gRPC health 요청의 service 이름("" = 서버 전체)
}

// TargetFor는 Pod의 readinessProbe 정의로 헬스체크 방식을 고른다.
// 쓸 수 있는 정의가 없으면 첫 TCP 컨테이너 포트, 그것도 없으면 Target{}를 돌려준다.
func TargetFor(pod *corev1.Pod) Target {
	ip := pod.Status.PodIP
	if pod.Status.Phase != corev1.PodRunning || ip == "" || pod.Spec.HostNetwork {
		return Target{}
	}
	addr := func(port int32) string { return net.JoinHostPort(ip, strconv.Itoa(int(port))) }
	for i := range pod.Spec.Containers {
		c := &pod.Spec.Containers[i]
		p := c.ReadinessProbe
		if p == nil {
			continue
		}
		switch {
		case p.GRPC != nil && validPort(p.GRPC.Port):
			t := Target{Protocol: pb.ProbeProtocol_PROBE_PROTOCOL_GRPC, Address: addr(p.GRPC.Port)}
			if p.GRPC.Service != nil {
				t.Service = *p.GRPC.Service
			}
			return t
		case p.HTTPGet != nil:
			if port := resolvePort(c, p.HTTPGet.Port); port != 0 {
				t := Target{
					Protocol: pb.ProbeProtocol_PROBE_PROTOCOL_HTTP, Address: addr(port),
					Scheme: strings.ToLower(string(p.HTTPGet.Scheme)), Path: p.HTTPGet.Path,
				}
				if t.Scheme == "" {
					t.Scheme = "http"
				}
				if t.Path == "" {
					t.Path = "/"
				}
				return t
			}
		case p.TCPSocket != nil:
			if port := resolvePort(c, p.TCPSocket.Port); port != 0 {
				return Target{Protocol: pb.ProbeProtocol_PROBE_PROTOCOL_TCP, Address: addr(port)}
			}
		}
	}
	for _, c := range pod.Spec.Containers {
		for _, cp := range c.Ports {
			if cp.Protocol == "" || cp.Protocol == corev1.ProtocolTCP {
				return Target{Protocol: pb.ProbeProtocol_PROBE_PROTOCOL_TCP, Address: addr(cp.ContainerPort)}
			}
		}
	}
	return Target{}
}

func validPort(p int32) bool { return p >= 1 && p <= 65535 }

// resolvePort는 숫자 포트 또는 컨테이너의 이름 포트를 번호로 바꾼다. 해석하지 못하면 0.
func resolvePort(c *corev1.Container, port intstr.IntOrString) int32 {
	n := port.IntVal
	if port.Type == intstr.String {
		n = 0
		for _, cp := range c.Ports {
			if cp.Name == port.StrVal {
				n = cp.ContainerPort
			}
		}
	}
	if !validPort(n) {
		return 0
	}
	return n
}

// Check는 헬스체크 1회를 실행한다. 제한 시간은 ctx의 deadline. protocol, address, result,
// latency_ms, http_status를 채운 Probe를 돌려준다(target_pod, service, source는 호출자가 채움).
func Check(ctx context.Context, t Target) *pb.Probe {
	if t.Protocol == pb.ProbeProtocol_PROBE_PROTOCOL_UNSPECIFIED {
		return &pb.Probe{Result: pb.ProbeResult_PROBE_RESULT_NOT_APPLICABLE}
	}
	p := &pb.Probe{Protocol: &t.Protocol, Address: &t.Address, Result: resultError}
	start := time.Now()
	ms := 0.0
	switch t.Protocol {
	case pb.ProbeProtocol_PROBE_PROTOCOL_TCP:
		conn, err := dial(ctx, t.Address)
		p.Result = classify(err)
		ms = msSince(start)
		if err == nil {
			_ = conn.Close()
		}
	case pb.ProbeProtocol_PROBE_PROTOCOL_HTTP:
		resp, err := httpGet(ctx, t)
		p.Result = classify(err)
		ms = msSince(start)
		if err == nil {
			_ = resp.Body.Close()
			code := uint32(resp.StatusCode)
			p.HttpStatus = &code
			if code >= 400 {
				p.Result = pb.ProbeResult_PROBE_RESULT_HTTP_ERROR
			}
		}
	case pb.ProbeProtocol_PROBE_PROTOCOL_GRPC:
		tcp, rpc, total := grpcHealth(ctx, t.Address, t.Service)
		p.Result = tcp.Result
		ms = total
		if rpc != nil {
			p.Result = rpc.Result
		}
	}
	if p.Result == resultOK {
		p.LatencyMs = &ms
	}
	return p
}

// Node는 노드 사이 측정 1회를 실행한다: TCP dial 1회 → 그 연결로 gRPC health → 닫기.
// address, tcp, grpc를 채운 NodeProbe를 돌려준다(target_node, target_agent_pod는 호출자가 채움).
func Node(ctx context.Context, address string) *pb.NodeProbe {
	tcp, rpc, _ := grpcHealth(ctx, address, "")
	return &pb.NodeProbe{Address: address, Tcp: tcp, Grpc: rpc}
}

// grpcHealth는 TCP 연결 하나를 열어 그 연결로 gRPC health를 1회 확인하고 닫는다.
// TCP 연결이 실패하면 rpc는 nil이다. totalMs는 연결 시작부터 health 응답까지 걸린 시간이다.
func grpcHealth(ctx context.Context, address, service string) (tcp, rpc *pb.ProbeOutcome, totalMs float64) {
	start := time.Now()
	conn, err := dial(ctx, address)
	tcp = outcome(classify(err), start)
	if err != nil {
		return tcp, nil, 0
	}
	defer conn.Close() // gRPC가 dialer를 부르지 않은 경우 대비

	// 측정한 연결을 첫 호출에만 넘긴다. gRPC가 몰래 다시 연결하면 TCP 측정과 다른 연결이 된다.
	conns := make(chan net.Conn, 1)
	conns <- conn
	cc, err := grpc.NewClient("passthrough:///"+address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			select {
			case c := <-conns:
				return c, nil
			default:
				return nil, errors.New("probe: 측정용 연결은 한 번만 쓴다")
			}
		}))
	if err != nil {
		return tcp, &pb.ProbeOutcome{Result: resultError}, 0
	}
	defer cc.Close()

	rpcStart := time.Now()
	resp, err := grpc_health_v1.NewHealthClient(cc).Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: service})
	result := classify(err)
	if err == nil && resp.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		result = pb.ProbeResult_PROBE_RESULT_GRPC_NOT_SERVING
	}
	return tcp, outcome(result, rpcStart), msSince(start)
}

func dial(ctx context.Context, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", address)
}

// httpGet은 연결 재사용·프록시·리다이렉트 없이 GET 1회를 보낸다. 인증서는 kubelet처럼 검증하지 않는다.
func httpGet(ctx context.Context, t Target) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.Scheme+"://"+t.Address+t.Path, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return client.Do(req)
}

func classify(err error) pb.ProbeResult {
	var ne net.Error
	switch {
	case err == nil:
		return resultOK
	case errors.Is(err, context.DeadlineExceeded), status.Code(err) == codes.DeadlineExceeded,
		errors.As(err, &ne) && ne.Timeout():
		return pb.ProbeResult_PROBE_RESULT_TIMEOUT
	case errors.Is(err, syscall.ECONNREFUSED):
		return pb.ProbeResult_PROBE_RESULT_REFUSED
	}
	return resultError
}

func msSince(start time.Time) float64 { return float64(time.Since(start)) / float64(time.Millisecond) }

// outcome은 성공했을 때만 지연 시간을 채운다.
func outcome(r pb.ProbeResult, start time.Time) *pb.ProbeOutcome {
	o := &pb.ProbeOutcome{Result: r}
	if r == resultOK {
		ms := msSince(start)
		o.LatencyMs = &ms
	}
	return o
}
