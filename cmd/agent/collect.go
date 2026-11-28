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

	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/client-go/kubernetes"

	"github.com/YubinMoon/k8s-failure-detector/internal/cgroup"
	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/kube"
	"github.com/YubinMoon/k8s-failure-detector/internal/probe"
	"github.com/YubinMoon/k8s-failure-detector/internal/procfs"
	"github.com/YubinMoon/k8s-failure-detector/internal/rate"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

// kubeTimeout은 한 주기에서 Kubernetes API에 Pod 목록 두 개를 묻는 데 쓰는 제한 시간이다.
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
}

// collect는 한 주기를 수집해 보고 1건을 만든다.
func (c *collector) collect() *pb.Report {
	cfg := c.cfg
	tick := time.Now()
	r := &pb.Report{
		AgentId:    cfg.PodName,
		Node:       cfg.NodeName,
		ObservedAt: timestamppb.New(tick),
	}
	const readError = pb.MissingReason_MISSING_REASON_READ_ERROR

	// 이번 주기의 Pod 목록을 Kubernetes API에 직접 묻는다.
	// 실패하면 그 목록은 비우고 missing에 남겨, API 문제가 이번 보고에 바로 드러나게 한다.
	apiCtx, cancel := context.WithTimeout(context.Background(), kubeTimeout)
	pods, err := kube.NodePods(apiCtx, c.client, cfg.NodeName)
	if err != nil {
		slog.Warn("list node pods failed", "err", err)
		r.Missing = append(r.Missing, missing(srcAPI, cfg.NodeName, readError, "pods")...)
	}
	agents, err := kube.AgentPods(apiCtx, c.client, cfg.PodNamespace, cfg.AgentSelector)
	if err != nil {
		slog.Warn("list agent pods failed", "err", err)
		r.Missing = append(r.Missing, missing(srcAPI, cfg.NodeName, readError, "node_probes")...)
	}
	cancel()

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
	}

	wg.Wait()
	c.tracker.Prune(tick)
	return r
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
