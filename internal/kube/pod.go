package kube

import (
	"cmp"
	"net"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// PodInfo는 Pod에서 보고·cgroup 연결에 쓰는 정보만 뽑은 것이다.
type PodInfo struct {
	Namespace, Name, UID string
	CgroupUID            string // cgroup.Scan 결과의 키. static Pod는 mirror 주석 값, 그 밖에는 UID
	Service              string // serviceLabel 라벨 값 → 없으면 워크로드 이름(static Pod는 Pod 이름에서 "-<노드>"를 뗀 값) → 없으면 Pod 이름
	Workload             string // "Deployment/cartservice" 형식, 소유자가 없으면 ""
	Phase                string
	Ready                bool
	Restarts             uint32 // containerStatuses의 restartCount 합
	HostNetwork          bool
	Containers           []Container // spec.containers 순서(init 컨테이너 제외)
}

// Container의 ID는 "containerd://" 같은 접두어를 뗀 값이고, 아직 없으면 ""이다.
type Container struct {
	Name, ID string
	CPULimit *float64 // Pod spec resources.limits.cpu (millicores). limit이 없거나 0이면 nil
}

// Describe는 Pod를 PodInfo로 바꾼다.
func Describe(pod *corev1.Pod, serviceLabel string) PodInfo {
	info := PodInfo{
		Namespace:   pod.Namespace,
		Name:        pod.Name,
		UID:         string(pod.UID),
		CgroupUID:   cmp.Or(pod.Annotations[corev1.MirrorPodAnnotationKey], string(pod.UID)),
		Workload:    workload(pod),
		Phase:       string(pod.Status.Phase),
		HostNetwork: pod.Spec.HostNetwork,
	}
	kind, name, _ := strings.Cut(info.Workload, "/")
	if kind == "Node" { // static Pod의 워크로드 이름은 노드 이름이다
		name = strings.TrimSuffix(pod.Name, "-"+pod.Spec.NodeName)
	}
	info.Service = cmp.Or(pod.Labels[serviceLabel], name, pod.Name)
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			info.Ready = c.Status == corev1.ConditionTrue
		}
	}
	ids := map[string]string{}
	for _, s := range pod.Status.ContainerStatuses {
		info.Restarts += uint32(max(s.RestartCount, 0))
		if _, id, ok := strings.Cut(s.ContainerID, "://"); ok {
			ids[s.Name] = id
		}
	}
	for _, c := range pod.Spec.Containers {
		ctr := Container{Name: c.Name, ID: ids[c.Name]}
		// limit이 없으면 수집 실패가 아니라 설정이 없는 것이므로 비워 두기만 한다.
		if q := c.Resources.Limits.Cpu(); !q.IsZero() {
			milli := float64(q.MilliValue())
			ctr.CPULimit = &milli
		}
		info.Containers = append(info.Containers, ctr)
	}
	return info
}

// workload는 controller 소유자를 "Kind/Name"으로 돌려준다.
// ReplicaSet은 API를 조회하지 않고 pod-template-hash 라벨로 Deployment 이름을 되돌린다.
func workload(pod *corev1.Pod) string {
	for _, o := range pod.OwnerReferences {
		if o.Controller == nil || !*o.Controller {
			continue
		}
		if hash := pod.Labels["pod-template-hash"]; o.Kind == "ReplicaSet" && hash != "" {
			if name, ok := strings.CutSuffix(o.Name, "-"+hash); ok {
				return "Deployment/" + name
			}
		}
		return o.Kind + "/" + o.Name
	}
	return ""
}

// Peer는 다른 노드의 Agent 하나다. Address는 Pod IP:grpcPort.
type Peer struct{ Node, Pod, Address string }

// Peers는 selfNode를 뺀 노드마다 Agent Pod 하나를 골라 노드 이름 순으로 돌려준다.
func Peers(agentPods []*corev1.Pod, selfNode string, grpcPort int) []Peer {
	newest := map[string]*corev1.Pod{}
	for _, p := range agentPods {
		if p.Spec.NodeName == selfNode || p.Status.PodIP == "" ||
			p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		// 교체 중에는 한 노드에 Agent Pod가 둘일 수 있다. 가장 늦게 만들어진 것(같으면 이름이 뒤인 것)을 쓴다.
		cur := newest[p.Spec.NodeName]
		if cur == nil || cmp.Or(p.CreationTimestamp.Compare(cur.CreationTimestamp.Time), cmp.Compare(p.Name, cur.Name)) > 0 {
			newest[p.Spec.NodeName] = p
		}
	}
	peers := make([]Peer, 0, len(newest))
	for node, p := range newest {
		peers = append(peers, Peer{Node: node, Pod: p.Name, Address: net.JoinHostPort(p.Status.PodIP, strconv.Itoa(grpcPort))})
	}
	slices.SortFunc(peers, func(a, b Peer) int { return cmp.Compare(a.Node, b.Node) })
	return peers
}
