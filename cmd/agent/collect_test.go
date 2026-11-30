package main

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vishvananda/netlink"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/YubinMoon/k8s-failure-detector/internal/cgroup"
	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/kube"
	"github.com/YubinMoon/k8s-failure-detector/internal/rate"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

const (
	ctrID = "c5690a11"

	firstSample = pb.MissingReason_MISSING_REASON_FIRST_SAMPLE
	notFound    = pb.MissingReason_MISSING_REASON_CGROUP_NOT_FOUND
	readError   = pb.MissingReason_MISSING_REASON_READ_ERROR
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func netDev(iface string, rx, tx uint64) string {
	return "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n" +
		fmt.Sprintf("%6s: %d 10 0 0 0 0 0 0 %d 20 0 0 0 0 0 0\n", iface, rx, tx)
}

// tree는 컨테이너 하나(PID 42)가 있는 가짜 Pod cgroup과 /proc을 만든다.
func tree(t *testing.T, usageUsec uint64, memory, iface string) (podDir, hostProc string) {
	t.Helper()
	podDir, hostProc = t.TempDir(), t.TempDir()
	ctr := filepath.Join(podDir, "cri-containerd-"+ctrID+".scope")
	write(t, filepath.Join(ctr, "cpu.stat"), fmt.Sprintf("usage_usec %d\nuser_usec 1\n", usageUsec))
	write(t, filepath.Join(ctr, "memory.current"), memory+"\n")
	write(t, filepath.Join(ctr, "cgroup.procs"), "42\n")
	write(t, filepath.Join(hostProc, "42/net/dev"), netDev(iface, 1000, 2000))
	return podDir, hostProc
}

// podInfo는 CPU limit 200m인 컨테이너 하나가 있는 Pod다.
func podInfo(containerID string, hostNetwork bool) kube.PodInfo {
	limit := 200.0
	return kube.PodInfo{
		Namespace: "boutique", Name: "cart-1", UID: "uid-1", Service: "cart", Workload: "Deployment/cart",
		Phase: "Running", Ready: true, Restarts: 3, HostNetwork: hostNetwork,
		Containers: []kube.Container{{Name: "server", ID: containerID, CPULimit: &limit}},
	}
}

// reasons는 missing을 "출처 대상 필드" → 사유로 바꾼다.
func reasons(t *testing.T, miss []*pb.Missing) map[string]pb.MissingReason {
	t.Helper()
	got := map[string]pb.MissingReason{}
	for _, m := range miss {
		key := fmt.Sprintf("%s %s %s", m.Source, m.Target, m.Field)
		if _, dup := got[key]; dup {
			t.Errorf("missing 중복: %s", key)
		}
		got[key] = m.Reason
	}
	return got
}

func equal(t *testing.T, got, want map[string]pb.MissingReason) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("missing = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("missing[%s] = %v, want %v", k, got[k], w)
		}
	}
}

func TestPodMetricsRates(t *testing.T) {
	podDir, hostProc := tree(t, 1_000_000, "11862016", "eth0")
	tr := rate.NewTracker()
	t0 := time.Now()

	m, miss := podMetrics(podInfo(ctrID, false), podDir, nil, hostProc, tr, t0)
	if m.Namespace != "boutique" || m.Pod != "cart-1" || m.PodUid != "uid-1" || m.Service != "cart" ||
		m.Workload != "Deployment/cart" || m.Phase != "Running" || !m.Ready || m.Restarts != 3 {
		t.Errorf("API 필드 = %v", m)
	}
	c := m.Containers[0]
	if c.Name != "server" || c.ContainerId != ctrID || c.CpuMillicores != nil || c.GetMemoryBytes() != 11862016 || c.GetCpuLimitMillicores() != 200 {
		t.Errorf("첫 샘플 컨테이너 = %v", c)
	}
	if n := m.Network; n == nil || n.GetRxBytes() != 1000 || n.GetTxBytes() != 2000 || n.RxBps != nil || n.TxBps != nil {
		t.Errorf("첫 샘플 network = %v", n)
	}
	equal(t, reasons(t, miss), map[string]pb.MissingReason{
		"MISSING_SOURCE_CGROUP " + ctrID + " cpu_millicores": firstSample,
		"MISSING_SOURCE_POD_NETNS boutique/cart-1 rx_bps":    firstSample,
		"MISSING_SOURCE_POD_NETNS boutique/cart-1 tx_bps":    firstSample,
	})

	// 5초 동안 CPU 5초(1코어), rx +500, tx +2500. memory.current는 0.
	ctr := filepath.Join(podDir, "cri-containerd-"+ctrID+".scope")
	write(t, filepath.Join(ctr, "cpu.stat"), "user_usec 1\nusage_usec 6000000\n")
	write(t, filepath.Join(ctr, "memory.current"), "0\n")
	write(t, filepath.Join(hostProc, "42/net/dev"), netDev("eth0", 1500, 4500))
	m, miss = podMetrics(podInfo(ctrID, false), podDir, nil, hostProc, tr, t0.Add(5*time.Second))
	c = m.Containers[0]
	if c.CpuMillicores == nil || *c.CpuMillicores != 1000 {
		t.Errorf("cpu_millicores = %v, want 1000", c.CpuMillicores)
	}
	if c.MemoryBytes == nil || *c.MemoryBytes != 0 {
		t.Errorf("memory_bytes = %v, want 0으로 채워짐", c.MemoryBytes)
	}
	if n := m.Network; n.GetRxBps() != 100 || n.GetTxBps() != 500 {
		t.Errorf("bps = %v", n)
	}
	equal(t, reasons(t, miss), nil)
}

func TestPodMetricsMissing(t *testing.T) {
	const cg, netns = "MISSING_SOURCE_CGROUP ", "MISSING_SOURCE_POD_NETNS boutique/cart-1 "
	tests := []struct {
		name        string
		info        kube.PodInfo
		iface       string
		dirErr      error
		wantNetwork bool
		want        map[string]pb.MissingReason
	}{
		{name: "컨테이너 디렉터리 없음", info: podInfo("ffff", false), iface: "eth0", wantNetwork: true, want: map[string]pb.MissingReason{
			cg + "ffff cpu_millicores": notFound, cg + "ffff memory_bytes": notFound,
			netns + "rx_bps": firstSample, netns + "tx_bps": firstSample,
		}},
		{name: "컨테이너 ID 없음", info: podInfo("", true), iface: "eth0", want: map[string]pb.MissingReason{
			cg + "boutique/cart-1/server cpu_millicores": notFound, cg + "boutique/cart-1/server memory_bytes": notFound,
		}},
		{name: "Pod 디렉터리 없음", info: podInfo(ctrID, false), iface: "eth0", dirErr: cgroup.ErrNotFound, want: map[string]pb.MissingReason{
			cg + ctrID + " cpu_millicores": notFound, cg + ctrID + " memory_bytes": notFound, netns + "network": notFound,
		}},
		{name: "cgroup 탐색 실패", info: podInfo(ctrID, false), iface: "eth0", dirErr: os.ErrPermission, want: map[string]pb.MissingReason{
			cg + ctrID + " cpu_millicores": readError, cg + ctrID + " memory_bytes": readError, netns + "network": readError,
		}},
		{name: "hostNetwork", info: podInfo(ctrID, true), iface: "eth0", want: map[string]pb.MissingReason{
			cg + ctrID + " cpu_millicores": firstSample,
		}},
		{name: "eth0 없음", info: podInfo(ctrID, false), iface: "lo", want: map[string]pb.MissingReason{
			cg + ctrID + " cpu_millicores": firstSample, netns + "network": readError,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podDir, hostProc := tree(t, 1, "5", tt.iface)
			if tt.dirErr != nil {
				podDir = ""
			}
			m, miss := podMetrics(tt.info, podDir, tt.dirErr, hostProc, rate.NewTracker(), time.Now())
			equal(t, reasons(t, miss), tt.want)
			if (m.Network != nil) != tt.wantNetwork {
				t.Errorf("network = %v, want 있음=%v", m.Network, tt.wantNetwork)
			}
			// CPU limit은 Kubernetes API 값이라 cgroup을 읽지 못해도 채운다.
			if len(m.Containers) != 1 || m.Containers[0].Name != "server" || m.Containers[0].GetCpuLimitMillicores() != 200 {
				t.Errorf("containers = %v", m.Containers)
			}
		})
	}
}

// CPU limit이 없는 컨테이너는 limit을 비우고, 수집 실패가 아니므로 missing에 남기지 않는다.
func TestPodMetricsNoCPULimit(t *testing.T) {
	podDir, hostProc := tree(t, 1, "5", "eth0")
	info := podInfo(ctrID, false)
	info.Containers[0].CPULimit = nil
	m, miss := podMetrics(info, podDir, nil, hostProc, rate.NewTracker(), time.Now())
	if m.Containers[0].CpuLimitMillicores != nil {
		t.Errorf("cpu_limit_millicores = %v, want nil", *m.Containers[0].CpuLimitMillicores)
	}
	for _, x := range miss {
		if x.Field == "cpu_limit_millicores" {
			t.Errorf("limit 없음이 missing에 남았다: %v", x)
		}
	}
}

// testCollector는 빈 /proc·cgroup 디렉터리와 가짜 Kubernetes API로 수집기를 만든다.
func testCollector(t *testing.T, client *fake.Clientset) *collector {
	t.Helper()
	cfg := config.Config{
		NodeName: "node-a", PodName: "agent-a", PodNamespace: "monitoring",
		ProbeTimeout: time.Second, ServiceLabel: "app", AgentSelector: "app=agent",
		GRPCPort: 9090, HostProc: t.TempDir(), HostCgroup: t.TempDir(),
	}
	c := &collector{cfg: cfg, client: client, tracker: rate.NewTracker()}
	c.readSockets = func(string, int) ([]*netlink.InetDiagTCPInfoResp, error) {
		t.Error("소켓을 읽으면 안 되는 테스트에서 읽음")
		return nil, nil
	}
	return c
}

// apiMissing은 보고의 missing 중 Kubernetes API 항목만 "대상 필드" → 사유로 모은다.
func apiMissing(r *pb.Report) map[string]pb.MissingReason {
	out := map[string]pb.MissingReason{}
	for _, m := range r.Missing {
		if m.Source == pb.MissingSource_MISSING_SOURCE_KUBERNETES_API {
			out[m.Target+" "+m.Field] = m.Reason
		}
	}
	return out
}

func TestCollectKubernetesAPI(t *testing.T) {
	t.Run("목록을 받으면 그 주기의 Pod와 헬스체크를 보고", func(t *testing.T) {
		client := fake.NewClientset(
			// IP가 없는 Pod는 헬스체크 없이 not_applicable로 끝난다.
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "boutique", Name: "cart-1", Labels: map[string]string{"app": "cart"}},
				Spec:       corev1.PodSpec{NodeName: "node-a"},
				Status:     corev1.PodStatus{Phase: corev1.PodRunning},
			},
		)
		r, _ := testCollector(t, client).collect()
		if len(r.Pods) != 1 || r.Pods[0].Service != "cart" {
			t.Fatalf("pods = %v", r.Pods)
		}
		if len(r.Probes) != 1 || r.Probes[0].Result != pb.ProbeResult_PROBE_RESULT_NOT_APPLICABLE || r.Probes[0].TargetPod != "boutique/cart-1" {
			t.Errorf("probes = %v", r.Probes)
		}
		if got := apiMissing(r); len(got) != 0 {
			t.Errorf("kubernetes_api missing = %v, want 없음", got)
		}
	})

	t.Run("API가 실패하면 그 주기에 missing을 남김", func(t *testing.T) {
		client := fake.NewClientset()
		client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("api down")
		})
		r, _ := testCollector(t, client).collect()
		if len(r.Pods) != 0 || len(r.Probes) != 0 || len(r.NodeProbes) != 0 {
			t.Errorf("pods, probes, node_probes = %d, %d, %d, want 0, 0, 0", len(r.Pods), len(r.Probes), len(r.NodeProbes))
		}
		want := map[string]pb.MissingReason{"node-a pods": readError, "node-a node_probes": readError}
		equal(t, apiMissing(r), want)
	})
}

// ---- 연결 보고 ----

// uid는 cgroup.Scan이 찾을 수 있는 형식의 Pod UID다(n은 마지막 자리).
func uid(n int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", n) }

// appID는 Pod n의 앱 컨테이너 ID다.
func appID(n int) string { return fmt.Sprintf("app%d", n) }

// pausePID는 Pod n의 pause(sandbox) 프로세스 PID다. 실제 노드(containerd)에서 이 프로세스는 AppArmor 프로필 없이
// 돌아, cri-containerd.apparmor.d 프로필로 도는 Agent가 그 ns/net을 열면 커널이 막는다.
func pausePID(n int) int { return 900 + n }

// connPod는 연결 보고 테스트용 Pod다. 앱 컨테이너 하나(ID appID(n))가 있다.
// ip가 ""이면 헬스체크를 하지 않는다(not_applicable).
func connPod(namespace, name, node string, n int, ip string, labels map[string]string, hostNetwork bool) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID(uid(n)), Labels: labels},
		Spec:       corev1.PodSpec{NodeName: node, HostNetwork: hostNetwork, Containers: []corev1.Container{{Name: "server"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "server", ContainerID: "containerd://" + appID(n)}}},
	}
}

// podCgroup은 HOST_CGROUP 아래에 Pod n의 cgroup을 만든다. 실제 노드처럼 pause scope(PID pausePID(n))가
// 이름순으로 앱 컨테이너 scope보다 앞에 온다. appPID가 0이면 앱 컨테이너의 cgroup.procs가 비어 있다.
func podCgroup(t *testing.T, root string, n, appPID int) {
	t.Helper()
	pod := filepath.Join(root, "kubepods", "pod"+uid(n))
	write(t, filepath.Join(pod, "cri-containerd-0sandbox.scope", "cgroup.procs"), fmt.Sprintf("%d\n", pausePID(n)))
	procs := ""
	if appPID > 0 {
		procs = fmt.Sprintf("%d\n", appPID)
	}
	write(t, filepath.Join(pod, "cri-containerd-"+appID(n)+".scope", "cgroup.procs"), procs)
}

// tcp는 tcp_info가 있는 sock_diag 응답 한 줄이다.
func tcp(state uint8, local, remote string, rttUs uint32) *netlink.InetDiagTCPInfoResp {
	l, r := netip.MustParseAddrPort(local), netip.MustParseAddrPort(remote)
	return &netlink.InetDiagTCPInfoResp{
		InetDiagMsg: &netlink.Socket{State: state, ID: netlink.SocketID{
			Source: net.IP(l.Addr().AsSlice()), SourcePort: l.Port(),
			Destination: net.IP(r.Addr().AsSlice()), DestinationPort: r.Port(),
		}},
		TCPInfo: &netlink.TCPInfo{Rtt: rttUs},
	}
}

// filterByNode는 가짜 클라이언트가 하지 않는 spec.nodeName field selector 거르기를 대신한다.
func filterByNode(client *fake.Clientset, pods []*corev1.Pod) {
	client.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		sel := a.(k8stesting.ListAction).GetListRestrictions().Fields
		if sel.Empty() {
			return false, nil, nil // 전체 Pod·Agent Pod 목록은 기본 동작이 돌려준다
		}
		list := &corev1.PodList{}
		for _, p := range pods {
			if sel.Matches(fields.Set{"spec.nodeName": p.Spec.NodeName}) {
				list.Items = append(list.Items, *p)
			}
		}
		return true, list, nil
	})
}

// sockReader는 PID마다 정해 둔 결과를 돌려주는 가짜 소켓 읽기 함수와, 읽은 PID 목록이다.
type sockReader struct {
	results map[int]func() ([]*netlink.InetDiagTCPInfoResp, error)
	read    []int
}

func (s *sockReader) fn(t *testing.T, wantHostProc string) func(string, int) ([]*netlink.InetDiagTCPInfoResp, error) {
	return func(hostProc string, pid int) ([]*netlink.InetDiagTCPInfoResp, error) {
		if hostProc != wantHostProc {
			t.Errorf("hostProc = %q, want %q", hostProc, wantHostProc)
		}
		s.read = append(s.read, pid)
		if pid > 900 { // pause 프로세스: AppArmor가 ns/net 열기를 막는다
			return nil, fmt.Errorf("open netns of pid %d: %w", pid, os.ErrPermission)
		}
		if f, ok := s.results[pid]; ok {
			return f()
		}
		return nil, fmt.Errorf("pid %d: 정하지 않은 PID", pid)
	}
}

func TestCollectConnections(t *testing.T) {
	const node = "node-a"
	pods := []*corev1.Pod{
		connPod("boutique", "cart-1", node, 1, "", map[string]string{"app": "cartservice"}, false),             // PID 42, 읽기 성공
		connPod("monitoring", "agent-a", node, 2, "", nil, false),                                              // Agent 자신(PID 43): 읽지 않음
		connPod("kube-system", "kube-proxy-a", node, 3, "", nil, true),                                         // hostNetwork(PID 44): 읽지 않음
		connPod("boutique", "front-1", node, 4, "", map[string]string{"app": "frontend"}, false),               // PID 45, 읽기 실패
		connPod("boutique", "ad-1", node, 5, "", map[string]string{"app": "adservice"}, false),                 // cgroup 없음
		connPod("boutique", "email-1", node, 6, "", map[string]string{"app": "emailservice"}, false),           // PID 46, 부분 결과
		connPod("boutique", "pay-1", node, 7, "", map[string]string{"app": "paymentservice"}, false),           // 앱 컨테이너에 PID 없음(pause에만 있음)
		connPod("boutique", "front-b", "node-b", 8, "10.244.1.7", map[string]string{"app": "frontend"}, false), // 다른 노드
		connPod("boutique", "ship-1", node, 9, "", map[string]string{"app": "shippingservice"}, false),         // 컨테이너 시작 전(ID 없음)
	}
	pods[8].Status.ContainerStatuses = nil
	redis := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "boutique", Name: "redis-cart"},
		Spec: corev1.ServiceSpec{ClusterIP: "10.96.0.30", Selector: map[string]string{"app": "redis-cart"},
			Ports: []corev1.ServicePort{{Port: 6379}}},
	}
	var objects []runtime.Object
	for _, p := range pods {
		objects = append(objects, p)
	}
	client := fake.NewClientset(append(objects, redis)...)
	filterByNode(client, pods)

	c := testCollector(t, client)
	podCgroup(t, c.cfg.HostCgroup, 1, 42)
	podCgroup(t, c.cfg.HostCgroup, 2, 43)
	podCgroup(t, c.cfg.HostCgroup, 3, 44)
	podCgroup(t, c.cfg.HostCgroup, 4, 45)
	podCgroup(t, c.cfg.HostCgroup, 6, 46)
	podCgroup(t, c.cfg.HostCgroup, 7, 0)
	podCgroup(t, c.cfg.HostCgroup, 9, 48)
	reader := &sockReader{results: map[int]func() ([]*netlink.InetDiagTCPInfoResp, error){
		42: func() ([]*netlink.InetDiagTCPInfoResp, error) {
			return []*netlink.InetDiagTCPInfoResp{
				tcp(netlink.TCP_ESTABLISHED, "10.244.0.5:41000", "10.96.0.30:6379", 1500), // Service
				tcp(netlink.TCP_ESTABLISHED, "10.244.0.5:41001", "10.244.1.7:8080", 2500), // 다른 노드 Pod IP
				tcp(netlink.TCP_SYN_SENT, "10.244.0.5:41002", "203.0.113.9:443", 0),       // 클러스터 밖
			}, nil
		},
		45: func() ([]*netlink.InetDiagTCPInfoResp, error) { return nil, os.ErrPermission },
		// 목록을 받는 도중 커널 쪽 목록이 바뀌면 결과와 함께 오류가 온다. 결과는 쓰지 않는다.
		46: func() ([]*netlink.InetDiagTCPInfoResp, error) {
			return []*netlink.InetDiagTCPInfoResp{tcp(netlink.TCP_ESTABLISHED, "10.244.0.9:41000", "10.96.0.30:6379", 100)}, netlink.ErrDumpInterrupted
		},
	}}
	c.readSockets = reader.fn(t, c.cfg.HostProc)

	r, cr := c.collect()

	if cr.AgentId != "agent-a" || cr.Node != node || !cr.ObservedAt.AsTime().Equal(r.ObservedAt.AsTime()) {
		t.Errorf("identity = %q, %q, %v, want agent-a, node-a, 기본 보고의 observed_at %v", cr.AgentId, cr.Node, cr.ObservedAt.AsTime(), r.ObservedAt.AsTime())
	}
	// Pod는 namespace/이름 순(cart-1, email-1, front-1)으로, pause가 아닌 앱 컨테이너 PID로 읽는다.
	if want := []int{42, 46, 45}; !reflect.DeepEqual(reader.read, want) {
		t.Errorf("읽은 PID = %v, want %v (Agent 자신 43, hostNetwork 44, pause 9xx 제외)", reader.read, want)
	}

	rtt := func(v float64) *float64 { return &v }
	cart := func(c *pb.Connection) *pb.Connection {
		c.Namespace, c.Pod, c.Service = "boutique", "cart-1", "cartservice"
		return c
	}
	want := []*pb.Connection{ // 상대 주소 순
		cart(&pb.Connection{Remote: "10.96.0.30:6379", RemoteNamespace: "boutique", RemoteService: "redis-cart", Established: 1, RttMs: rtt(1.5)}),
		cart(&pb.Connection{Remote: "10.244.1.7:8080", RemoteNamespace: "boutique", RemoteService: "frontend", Established: 1, RttMs: rtt(2.5)}),
		cart(&pb.Connection{Remote: "203.0.113.9:443", Connecting: 1}), // 이름을 붙이지 못한 주소
	}
	if len(cr.Connections) != len(want) {
		t.Fatalf("connections = %v, want %v", cr.Connections, want)
	}
	for i := range want {
		if !proto.Equal(cr.Connections[i], want[i]) {
			t.Errorf("connections[%d]\n got %v\nwant %v", i, cr.Connections[i], want[i])
		}
	}

	const netns = "MISSING_SOURCE_POD_NETNS boutique/"
	equal(t, reasons(t, cr.Missing), map[string]pb.MissingReason{
		netns + "front-1 connections": readError, // 소켓 읽기 실패
		netns + "ad-1 connections":    notFound,  // cgroup 없음
		netns + "email-1 connections": readError, // 부분 결과
		netns + "pay-1 connections":   notFound,  // 앱 컨테이너 PID 없음(pause PID로 대신 읽지 않음)
		netns + "ship-1 connections":  notFound,  // 컨테이너 ID 없음
	})
}

// 같은 Pod에서 같은 소켓 읽기 오류가 이어지면 로그는 처음 한 번만 남긴다. missing은 주기마다 남긴다.
func TestCollectConnectionsLogOnce(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	pod := connPod("boutique", "cart-1", "node-a", 1, "", map[string]string{"app": "cartservice"}, false)
	c := testCollector(t, fake.NewClientset(pod))
	podCgroup(t, c.cfg.HostCgroup, 1, 42)
	var readErr error
	c.readSockets = func(string, int) ([]*netlink.InetDiagTCPInfoResp, error) { return nil, readErr }

	steps := []struct {
		name     string
		err      error
		wantLogs int // 지금까지 남은 "pod sockets read failed" 로그 수
	}{
		{"처음 실패", os.ErrPermission, 1},
		{"같은 오류", os.ErrPermission, 1},
		{"성공", nil, 1},
		{"성공 뒤 다시 실패", os.ErrPermission, 2},
		{"다른 오류", os.ErrDeadlineExceeded, 3},
	}
	for _, s := range steps {
		readErr = s.err
		_, cr := c.collect()
		if got, want := len(cr.Missing), map[bool]int{true: 1, false: 0}[s.err != nil]; got != want {
			t.Errorf("%s: missing %d개, want %d개", s.name, got, want)
		}
		if got := strings.Count(buf.String(), "pod sockets read failed"); got != s.wantLogs {
			t.Errorf("%s: 로그 %d번, want %d번", s.name, got, s.wantLogs)
		}
	}
}

// 목록 하나라도 가져오지 못하면 연결 행 없이 노드 단위 missing 한 줄만 보낸다.
func TestCollectConnectionsAPIFailure(t *testing.T) {
	isAllPods := func(a k8stesting.Action) bool {
		r := a.(k8stesting.ListAction).GetListRestrictions()
		return a.GetNamespace() == "" && r.Fields.Empty() && r.Labels.Empty()
	}
	tests := []struct {
		name     string
		resource string
		fail     func(k8stesting.Action) bool
	}{
		{"자기 노드 Pod 목록", "pods", func(a k8stesting.Action) bool { return !a.(k8stesting.ListAction).GetListRestrictions().Fields.Empty() }},
		{"전체 Pod 목록", "pods", isAllPods},
		{"Service 목록", "services", func(k8stesting.Action) bool { return true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := connPod("boutique", "cart-1", "node-a", 1, "", map[string]string{"app": "cartservice"}, false)
			client := fake.NewClientset(pod)
			client.PrependReactor("list", tt.resource, func(a k8stesting.Action) (bool, runtime.Object, error) {
				if tt.fail(a) {
					return true, nil, errors.New("api down")
				}
				return false, nil, nil
			})
			c := testCollector(t, client) // 소켓을 읽으면 테스트가 실패한다
			podCgroup(t, c.cfg.HostCgroup, 1, 42)

			_, cr := c.collect()
			if len(cr.Connections) != 0 {
				t.Errorf("connections = %v, want 없음", cr.Connections)
			}
			equal(t, reasons(t, cr.Missing), map[string]pb.MissingReason{
				"MISSING_SOURCE_KUBERNETES_API node-a connections": readError,
			})
		})
	}
}
