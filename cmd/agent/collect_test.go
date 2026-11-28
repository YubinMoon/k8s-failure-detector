package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
	return &collector{cfg: cfg, client: client, tracker: rate.NewTracker()}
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
		r := testCollector(t, client).collect()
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
		r := testCollector(t, client).collect()
		if len(r.Pods) != 0 || len(r.Probes) != 0 || len(r.NodeProbes) != 0 {
			t.Errorf("pods, probes, node_probes = %d, %d, %d, want 0, 0, 0", len(r.Pods), len(r.Probes), len(r.NodeProbes))
		}
		want := map[string]pb.MissingReason{"node-a pods": readError, "node-a node_probes": readError}
		equal(t, apiMissing(r), want)
	})
}
