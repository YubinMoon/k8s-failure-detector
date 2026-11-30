package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/vishvananda/netlink"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/client-go/kubernetes"

	"github.com/YubinMoon/k8s-failure-detector/internal/cgroup"
	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/kube"
	"github.com/YubinMoon/k8s-failure-detector/internal/probe"
	"github.com/YubinMoon/k8s-failure-detector/internal/procfs"
	"github.com/YubinMoon/k8s-failure-detector/internal/rate"
	"github.com/YubinMoon/k8s-failure-detector/internal/sockdiag"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

// kubeTimeout은 한 주기에서 Kubernetes API에 목록 네 개(자기 노드 Pod, Agent Pod, 전체 Pod, Service)를
// 묻는 데 함께 쓰는 제한 시간이다. 연결 보고용 두 개(전체 Pod, Service)는 기존 두 개 뒤에 부르므로,
// 기존 호출이 먼저 시간을 쓰고 기본 보고는 영향을 받지 않는다. 한 주기의 최대 시간도 늘지 않는다.
const kubeTimeout = 2 * time.Second

const (
	srcCgroup = pb.MissingSource_MISSING_SOURCE_CGROUP
	srcNetns  = pb.MissingSource_MISSING_SOURCE_POD_NETNS
	srcAPI    = pb.MissingSource_MISSING_SOURCE_KUBERNETES_API
)

func missing(src pb.MissingSource, target string, reason pb.MissingReason, fields ...string) []*pb.Missing {
	var out []*pb.Missing
	for _, f := range fields {
		out = append(out, &pb.Missing{Source: src, Target: target, Field: f, Reason: reason})
	}
	return out
}

// collector는 한 주기의 수집을 맡는다. collect는 고루틴 하나에서만 부른다.
type collector struct {
	cfg     config.Config
	client  kubernetes.Interface
	tracker *rate.Tracker
	// readSockets는 Pod 프로세스(pid)의 네트워크 namespace에서 TCP 소켓 목록을 읽는다.
	// 운영에서는 sockdiag.Read이고, 테스트에서는 커널·권한 없이 돌도록 가짜 함수를 넣는다.
	readSockets func(hostProc string, pid int) ([]*netlink.InetDiagTCPInfoResp, error)
	// sockErrs는 지난 주기의 소켓 읽기 오류(<namespace>/<pod> → 오류 문장)다. 같은 오류가 이어질 때 로그를 줄이는 데만 쓴다.
	sockErrs map[string]string
}

// collect는 한 주기를 수집해 기본 보고 1건과 연결 보고 1건을 만든다.
func (c *collector) collect() (*pb.Report, *pb.ConnectionReport) {
	cfg := c.cfg
	tick := time.Now()
	r := &pb.Report{
		AgentId:    cfg.PodName,
		Node:       cfg.NodeName,
		ObservedAt: timestamppb.New(tick),
	}
	// 연결 보고는 같은 주기 기본 보고와 같은 수집 시각을 쓴다.
	cr := &pb.ConnectionReport{
		AgentId:    cfg.PodName,
		Node:       cfg.NodeName,
		ObservedAt: timestamppb.New(tick),
	}
	const readError = pb.MissingReason_MISSING_REASON_READ_ERROR

	// 이번 주기의 Pod 목록을 Kubernetes API에 직접 묻는다.
	// 실패하면 그 목록은 비우고 missing에 남겨, API 문제가 이번 보고에 바로 드러나게 한다.
	apiCtx, cancel := context.WithTimeout(context.Background(), kubeTimeout)
	pods, podsErr := kube.NodePods(apiCtx, c.client, cfg.NodeName)
	if podsErr != nil {
		slog.Warn("list node pods failed", "err", podsErr)
		r.Missing = append(r.Missing, missing(srcAPI, cfg.NodeName, readError, "pods")...)
	}
	agents, err := kube.AgentPods(apiCtx, c.client, cfg.PodNamespace, cfg.AgentSelector)
	if err != nil {
		slog.Warn("list agent pods failed", "err", err)
		r.Missing = append(r.Missing, missing(srcAPI, cfg.NodeName, readError, "node_probes")...)
	}
	// 연결 상대 주소에 이름을 붙일 목록. 기존 두 호출 뒤에 같은 제한 시간 안에서 묻는다.
	allPods, allErr := kube.AllPods(apiCtx, c.client)
	if allErr != nil {
		slog.Warn("list all pods failed", "err", allErr)
	}
	services, svcErr := kube.Services(apiCtx, c.client)
	if svcErr != nil {
		slog.Warn("list services failed", "err", svcErr)
	}
	cancel()

	// 목록이 하나라도 없으면 이번 주기에는 연결 행을 보내지 않고 노드 단위 missing 한 줄만 남긴다.
	// 이름을 붙이지 못한 상대가 모두 "외부"로 그려지는 것을 막기 위해서다.
	listsOK := podsErr == nil && allErr == nil && svcErr == nil
	var names kube.Names
	if listsOK {
		names = kube.NewNames(services, allPods, cfg.ServiceLabel)
	} else {
		cr.Missing = missing(srcAPI, cfg.NodeName, readError, "connections")
	}

	// Probe를 먼저 시작하고, 도는 동안 리소스를 읽는다. 결과는 각자 자기 자리에 쓴다.
	// 종료 신호로 취소된 Probe가 실패로 보고되지 않도록 제한 시간만 건다.
	var wg sync.WaitGroup
	infos := make([]kube.PodInfo, len(pods))
	r.Probes = make([]*pb.Probe, len(pods))
	for i, pod := range pods {
		infos[i] = kube.Describe(pod, cfg.ServiceLabel)
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), cfg.ProbeTimeout)
			defer cancel()
			p := probe.Check(ctx, probe.TargetFor(pod))
			p.TargetPod = pod.Namespace + "/" + pod.Name
			p.Service = infos[i].Service
			p.Source = "agent:" + cfg.NodeName
			r.Probes[i] = p
		})
	}

	peers := kube.Peers(agents, cfg.NodeName, cfg.GRPCPort)
	r.NodeProbes = make([]*pb.NodeProbe, len(peers))
	for i, peer := range peers {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), cfg.ProbeTimeout)
			defer cancel()
			p := probe.Node(ctx, peer.Address)
			p.TargetNode = peer.Node
			p.TargetAgentPod = peer.Pod
			r.NodeProbes[i] = p
		})
	}

	node, miss, err := procfs.Node(cfg.HostProc, cfg.NodeName, cfg.NodeIfaceExclude, c.tracker, time.Now())
	if err != nil {
		slog.Warn("procfs read failed", "err", err)
	}
	r.NodeMetrics = node
	r.Missing = append(r.Missing, miss...)

	podDirs, scanErr := cgroup.Scan(cfg.HostCgroup)
	if scanErr != nil {
		slog.Warn("cgroup scan failed", "err", scanErr)
	}
	sockErrs := map[string]string{} // 이번 주기의 소켓 읽기 오류
	for _, info := range infos {
		dir := podDirs[info.CgroupUID]
		var dirErr error
		if scanErr != nil {
			dirErr = fmt.Errorf("cgroup scan: %v", scanErr) // 탐색 실패는 "없음"이 아니라 읽기 실패다
		} else if dir == "" {
			dirErr = cgroup.ErrNotFound
		}
		m, podMiss := podMetrics(info, dir, dirErr, cfg.HostProc, c.tracker, time.Now())
		r.Pods = append(r.Pods, m)
		r.Missing = append(r.Missing, podMiss...)

		// 연결은 hostNetwork Pod(노드와 namespace를 같이 씀)와 Agent 자신의 Pod를 빼고 읽는다.
		// Agent Pod에는 헬스체크·노드 사이 측정·Collector 전송 연결이 있어, 읽으면 Agent에서 모든 서비스로 가는 선이 생긴다.
		self := info.Namespace == cfg.PodNamespace && info.Name == cfg.PodName
		if listsOK && !info.HostNetwork && !self {
			conns, connMiss, readErr := podConnections(info, dir, dirErr, cfg.HostProc, names, c.readSockets)
			cr.Connections = append(cr.Connections, conns...)
			cr.Missing = append(cr.Missing, connMiss...)
			if readErr != nil {
				// 권한·AppArmor 문제를 찾을 수 있게 로그로 남기되, 같은 Pod에서 지난 주기와 같은 오류면
				// 다시 남기지 않는다(주기마다 Pod마다 같은 줄이 쌓이지 않게). missing은 주기마다 남는다.
				pod := info.Namespace + "/" + info.Name
				sockErrs[pod] = readErr.Error()
				if c.sockErrs[pod] != readErr.Error() {
					slog.Warn("pod sockets read failed", "pod", pod, "err", readErr)
				}
			}
		}
	}
	c.sockErrs = sockErrs // 이번 주기에 실패하지 않은 Pod는 빠지므로, 다시 실패하면 로그가 남는다

	wg.Wait()
	c.tracker.Prune(tick)
	return r, cr
}

// podConnections는 Pod 하나가 연 TCP 연결을 읽어 (Pod, 상대 주소)마다 한 줄로 만든다.
// dirErr는 podDir을 얻지 못한 이유다(얻었으면 nil).
// 읽지 못하면 연결 행 없이 missing 한 줄을 돌려준다. "연결 없음"(빈 목록)과 "보지 못함"을 구분하기 위해서다.
// 사유는 Pod 네트워크 수집과 같이, cgroup·PID를 찾지 못하면 CGROUP_NOT_FOUND이고 그 밖에는 READ_ERROR다.
// readErr는 소켓 목록 읽기 오류다(로그용, 없으면 nil).
func podConnections(info kube.PodInfo, podDir string, dirErr error, hostProc string, names kube.Names,
	read func(hostProc string, pid int) ([]*netlink.InetDiagTCPInfoResp, error)) (conns []*pb.Connection, miss []*pb.Missing, readErr error) {
	pod := info.Namespace + "/" + info.Name
	if dirErr != nil {
		return nil, missing(srcNetns, pod, missingReason(dirErr), "connections"), nil
	}
	// Pod 네트워크(net/dev)와 달리 pause가 아닌 앱 컨테이너의 PID를 쓴다(AppArmor, cgroup.ContainerPID 참고).
	// 앱 컨테이너 PID가 없으면(시작 전·재시작 중) pause PID로 대신 읽지 않고 missing으로 남긴다.
	var ids []string
	for _, ctr := range info.Containers {
		ids = append(ids, ctr.ID)
	}
	pid, err := cgroup.ContainerPID(podDir, ids)
	if err != nil {
		return nil, missing(srcNetns, pod, missingReason(err), "connections"), nil
	}
	socks, err := read(hostProc, pid)
	if err != nil {
		// 부분 결과(netlink.ErrDumpInterrupted와 함께 온 목록)도 빠지거나 어긋났을 수 있어 쓰지 않는다.
		return nil, missing(srcNetns, pod, missingReason(err), "connections"), err
	}

	for _, g := range sockdiag.Group(socks) {
		remote := names.Lookup(g.Remote) // 찾지 못하면 이름 없이 주소만 남는다(화면에서 "외부")
		conns = append(conns, &pb.Connection{
			Namespace:       info.Namespace,
			Pod:             info.Name,
			Service:         info.Service,
			Remote:          g.Remote.String(),
			RemoteNamespace: remote.Namespace,
			RemoteService:   remote.Service,
			Established:     g.Established,
			Connecting:      g.Connecting,
			Retransmitting:  g.Retransmitting,
			RttMs:           g.RTTms,
		})
	}
	return conns, nil, nil
}

func missingReason(err error) pb.MissingReason {
	if errors.Is(err, cgroup.ErrNotFound) {
		return pb.MissingReason_MISSING_REASON_CGROUP_NOT_FOUND
	}
	return pb.MissingReason_MISSING_REASON_READ_ERROR
}

// podMetrics는 Pod 하나의 리소스를 읽는다. dirErr는 podDir을 얻지 못한 이유다(얻었으면 nil).
// 읽지 못한 값은 비우고 그 사유를 miss에 담는다.
func podMetrics(info kube.PodInfo, podDir string, dirErr error, hostProc string, tr *rate.Tracker, now time.Time) (m *pb.PodMetrics, miss []*pb.Missing) {
	pod := info.Namespace + "/" + info.Name
	m = &pb.PodMetrics{
		Namespace: info.Namespace,
		Pod:       info.Name,
		PodUid:    info.UID,
		Service:   info.Service,
		Workload:  info.Workload,
		Phase:     info.Phase,
		Ready:     info.Ready,
		Restarts:  info.Restarts,
	}

	for _, c := range info.Containers {
		// CPU limit은 Kubernetes API 값이라 cgroup을 읽지 못해도 채운다.
		cm := &pb.ContainerMetrics{Name: c.Name, ContainerId: c.ID, CpuLimitMillicores: c.CPULimit}
		m.Containers = append(m.Containers, cm)
		target := cmp.Or(c.ID, pod+"/"+c.Name)

		dir := ""
		err := dirErr
		if err == nil {
			dir, err = cgroup.ContainerDir(podDir, c.ID)
		}
		if err != nil {
			miss = append(miss, missing(srcCgroup, target, missingReason(err), "cpu_millicores", "memory_bytes")...)
			continue
		}

		if usec, err := cgroup.CPUUsageUsec(dir); err != nil {
			miss = append(miss, missing(srcCgroup, target, missingReason(err), "cpu_millicores")...)
		} else if perSec, r := tr.Rate("ctr/"+c.ID+"/cpu", usec, now); r != 0 {
			miss = append(miss, missing(srcCgroup, target, r, "cpu_millicores")...)
		} else {
			milli := perSec / 1000 // µs/s → millicores
			cm.CpuMillicores = &milli
		}

		if mem, err := cgroup.MemoryCurrent(dir); err != nil {
			miss = append(miss, missing(srcCgroup, target, missingReason(err), "memory_bytes")...)
		} else {
			cm.MemoryBytes = &mem
		}
	}

	if info.HostNetwork {
		return // Pod IP = 노드 IP. 측정 대상이 아니다
	}

	var eth0 procfs.NetDev
	err := dirErr
	if err == nil {
		eth0, err = podEth0(podDir, hostProc)
	}
	if err != nil {
		miss = append(miss, missing(srcNetns, pod, missingReason(err), "network")...)
		return
	}

	rxBps, rxReason := tr.Rate("pod/"+info.UID+"/rx", eth0.RxBytes, now)
	if rxReason != 0 {
		miss = append(miss, missing(srcNetns, pod, rxReason, "rx_bps")...)
	}
	txBps, txReason := tr.Rate("pod/"+info.UID+"/tx", eth0.TxBytes, now)
	if txReason != 0 {
		miss = append(miss, missing(srcNetns, pod, txReason, "tx_bps")...)
	}
	net := &pb.PodNetwork{
		RxBytes: &eth0.RxBytes,
		TxBytes: &eth0.TxBytes,
	}
	if rxReason == 0 {
		net.RxBps = &rxBps
	}
	if txReason == 0 {
		net.TxBps = &txBps
	}
	m.Network = net
	return
}

// podEth0은 Pod 프로세스 하나의 네트워크 namespace에서 eth0 통계를 읽는다.
func podEth0(podDir, hostProc string) (procfs.NetDev, error) {
	pid, err := cgroup.PodPID(podDir)
	if err != nil {
		return procfs.NetDev{}, err
	}
	path := filepath.Join(hostProc, strconv.Itoa(pid), "net/dev")
	devs, err := procfs.ReadNetDev(path)
	if err != nil {
		return procfs.NetDev{}, err
	}
	for _, d := range devs {
		if d.Iface == "eth0" {
			return d, nil
		}
	}
	return procfs.NetDev{}, fmt.Errorf("%s: eth0 not found", path)
}
