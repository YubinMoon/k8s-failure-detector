package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/YubinMoon/k8s-failure-detector/internal/cgroup"
	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	"github.com/YubinMoon/k8s-failure-detector/internal/kube"
	"github.com/YubinMoon/k8s-failure-detector/internal/probe"
	"github.com/YubinMoon/k8s-failure-detector/internal/procfs"
	"github.com/YubinMoon/k8s-failure-detector/internal/rate"
	"github.com/YubinMoon/k8s-failure-detector/internal/server"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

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
	watcher *kube.Watcher
	sources *server.Sources
	tracker *rate.Tracker
}

// collect는 한 주기를 수집해 보고 1건을 만든다.
func (c *collector) collect() *pb.Report {
	cfg, tick := c.cfg, time.Now()
	r := &pb.Report{AgentId: cfg.PodName, Node: cfg.NodeName, ObservedAt: timestamppb.New(tick)}
	const readError = pb.MissingReason_MISSING_REASON_READ_ERROR

	pods, podsOK := c.watcher.NodePods()
	agents, agentsOK := c.watcher.AgentPods()
	if !podsOK {
		pods, r.Missing = nil, append(r.Missing, missing(srcAPI, cfg.NodeName, readError, "pods")...)
	}
	if !agentsOK {
		agents, r.Missing = nil, append(r.Missing, missing(srcAPI, cfg.NodeName, readError, "node_probes")...)
	}
	if podsOK && agentsOK {
		c.sources.Report("kubernetes_api", nil)
	}

	// Probe를 먼저 시작하고, 도는 동안 리소스를 읽는다. 결과는 각자 자기 자리에 쓴다.
	// 종료 신호로 취소된 Probe가 실패로 보고되지 않도록 제한 시간만 건다.
	var wg sync.WaitGroup
	timed := func(f func(ctx context.Context)) {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), cfg.ProbeTimeout)
			defer cancel()
			f(ctx)
		})
	}
	infos := make([]kube.PodInfo, len(pods))
	r.Probes = make([]*pb.Probe, len(pods))
	for i, pod := range pods {
		infos[i] = kube.Describe(pod, cfg.ServiceLabel)
		timed(func(ctx context.Context) {
			p := probe.Check(ctx, probe.TargetFor(pod))
			p.TargetPod, p.Service, p.Source = pod.Namespace+"/"+pod.Name, infos[i].Service, "agent:"+cfg.NodeName
			r.Probes[i] = p
		})
	}
	peers := kube.Peers(agents, cfg.NodeName, cfg.GRPCPort)
	r.NodeProbes = make([]*pb.NodeProbe, len(peers))
	for i, peer := range peers {
		timed(func(ctx context.Context) {
			p := probe.Node(ctx, peer.Address)
			p.TargetNode, p.TargetAgentPod = peer.Node, peer.Pod
			r.NodeProbes[i] = p
		})
	}

	node, miss, err := procfs.Node(cfg.HostProc, cfg.NodeName, cfg.NodeIfaceExclude, c.tracker, time.Now())
	c.sources.Report("procfs", err)
	r.NodeMetrics, r.Missing = node, append(r.Missing, miss...)

	podDirs, scanErr := cgroup.Scan(cfg.HostCgroup)
	var cgErrs, netErrs []error
	for _, info := range infos {
		dir, dirErr := podDirs[info.CgroupUID], error(nil)
		if scanErr != nil {
			dirErr = fmt.Errorf("cgroup scan: %v", scanErr) // 탐색 실패는 "없음"이 아니라 읽기 실패다
		} else if dir == "" {
			dirErr = cgroup.ErrNotFound
		}
		m, miss, cgErr, netErr := podMetrics(info, dir, dirErr, cfg.HostProc, c.tracker, time.Now())
		r.Pods, r.Missing = append(r.Pods, m), append(r.Missing, miss...)
		cgErrs, netErrs = append(cgErrs, cgErr), append(netErrs, netErr)
	}
	// 탐색이 실패하면 Pod마다 같은 오류가 쌓이므로 하나만 남긴다.
	if scanErr != nil {
		cgErrs, netErrs = []error{scanErr}, []error{scanErr}
	}
	c.sources.Report("cgroup", errors.Join(cgErrs...))
	c.sources.Report("pod_netns", errors.Join(netErrs...))

	wg.Wait()
	c.tracker.Prune(tick)
	return r
}

// podMetrics는 Pod 하나의 리소스를 읽는다. dirErr는 podDir을 얻지 못한 이유다(얻었으면 nil).
// cgErr·netErr는 출처 진단용이며, 종료된 Pod에서는 정상인 ErrNotFound는 넣지 않는다.
func podMetrics(info kube.PodInfo, podDir string, dirErr error, hostProc string, tr *rate.Tracker, now time.Time) (m *pb.PodMetrics, miss []*pb.Missing, cgErr, netErr error) {
	pod := info.Namespace + "/" + info.Name
	m = &pb.PodMetrics{
		Namespace: info.Namespace, Pod: info.Name, PodUid: info.UID, Service: info.Service,
		Workload: info.Workload, Phase: info.Phase, Ready: info.Ready, Restarts: info.Restarts,
	}
	// reason은 오류를 missing 사유로 바꾸고, 출처 오류면 dst에 모은다.
	reason := func(dst *error, err error) pb.MissingReason {
		if errors.Is(err, cgroup.ErrNotFound) {
			return pb.MissingReason_MISSING_REASON_CGROUP_NOT_FOUND
		}
		*dst = errors.Join(*dst, err)
		return pb.MissingReason_MISSING_REASON_READ_ERROR
	}

	for _, c := range info.Containers {
		cm := &pb.ContainerMetrics{Name: c.Name, ContainerId: c.ID}
		m.Containers = append(m.Containers, cm)
		target := cmp.Or(c.ID, pod+"/"+c.Name)
		dir, err := "", dirErr
		if err == nil {
			dir, err = cgroup.ContainerDir(podDir, c.ID)
		}
		if err != nil {
			miss = append(miss, missing(srcCgroup, target, reason(&cgErr, err), "cpu_millicores", "memory_bytes")...)
			continue
		}
		if usec, err := cgroup.CPUUsageUsec(dir); err != nil {
			miss = append(miss, missing(srcCgroup, target, reason(&cgErr, err), "cpu_millicores")...)
		} else if perSec, r := tr.Rate("ctr/"+c.ID+"/cpu", usec, now); r != 0 {
			miss = append(miss, missing(srcCgroup, target, r, "cpu_millicores")...)
		} else {
			milli := perSec / 1000 // µs/s → millicores
			cm.CpuMillicores = &milli
		}
		if mem, err := cgroup.MemoryCurrent(dir); err != nil {
			miss = append(miss, missing(srcCgroup, target, reason(&cgErr, err), "memory_bytes")...)
		} else {
			cm.MemoryBytes = &mem
		}
	}

	if info.HostNetwork {
		return // Pod IP = 노드 IP. 측정 대상이 아니다
	}
	eth0, err := procfs.NetDev{}, dirErr
	if err == nil {
		eth0, err = podEth0(podDir, hostProc)
	}
	if err != nil {
		miss = append(miss, missing(srcNetns, pod, reason(&netErr, err), "network")...)
		return
	}
	bps := func(dir string, value uint64) *float64 {
		v, r := tr.Rate("pod/"+info.UID+"/"+dir, value, now)
		if r != 0 {
			miss = append(miss, missing(srcNetns, pod, r, dir+"_bps")...)
			return nil
		}
		return &v
	}
	m.Network = &pb.PodNetwork{
		RxBytes: &eth0.RxBytes, TxBytes: &eth0.TxBytes,
		RxBps: bps("rx", eth0.RxBytes), TxBps: bps("tx", eth0.TxBytes),
	}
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
