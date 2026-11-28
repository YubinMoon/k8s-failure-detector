package kube

import (
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func owner(kind, name string, controller bool) []metav1.OwnerReference {
	return []metav1.OwnerReference{{Kind: kind, Name: name, Controller: &controller}}
}

func TestDescribe(t *testing.T) {
	meta := func(name string, labels map[string]string, owners []metav1.OwnerReference) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: "shop", Name: name, UID: types.UID("uid-1"), Labels: labels, OwnerReferences: owners}
	}
	base := PodInfo{Namespace: "shop", UID: "uid-1", CgroupUID: "uid-1"}
	tests := []struct {
		name string
		pod  corev1.Pod
		want func(*PodInfo)
	}{
		{
			name: "ReplicaSet 소유 + pod-template-hash",
			pod: corev1.Pod{ObjectMeta: meta("cartservice-5d8f7c9b4-abcde",
				map[string]string{"app": "cart", "pod-template-hash": "5d8f7c9b4"}, owner("ReplicaSet", "cartservice-5d8f7c9b4", true))},
			want: func(w *PodInfo) {
				w.Name, w.Workload, w.Service = "cartservice-5d8f7c9b4-abcde", "Deployment/cartservice", "cart"
			},
		},
		{
			name: "ReplicaSet 이름이 hash로 끝나지 않음",
			pod: corev1.Pod{ObjectMeta: meta("rs-x",
				map[string]string{"pod-template-hash": "5d8f7c9b4"}, owner("ReplicaSet", "rs", true))},
			want: func(w *PodInfo) { w.Name, w.Workload, w.Service = "rs-x", "ReplicaSet/rs", "rs" },
		},
		{
			name: "DaemonSet 소유, app 라벨 없음",
			pod:  corev1.Pod{ObjectMeta: meta("kindnet-x7k2p", nil, owner("DaemonSet", "kindnet", true))},
			want: func(w *PodInfo) { w.Name, w.Workload, w.Service = "kindnet-x7k2p", "DaemonSet/kindnet", "kindnet" },
		},
		{
			name: "라벨·소유자 없음",
			pod:  corev1.Pod{ObjectMeta: meta("loadgen", nil, nil)},
			want: func(w *PodInfo) { w.Name, w.Service = "loadgen", "loadgen" },
		},
		{
			name: "controller가 아닌 소유자는 무시",
			pod:  corev1.Pod{ObjectMeta: meta("orphan", nil, owner("Job", "batch", false))},
			want: func(w *PodInfo) { w.Name, w.Service = "orphan", "orphan" },
		},
		{
			name: "static Pod",
			pod: corev1.Pod{
				ObjectMeta: func() metav1.ObjectMeta {
					m := meta("etcd-cp", map[string]string{"component": "etcd"}, owner("Node", "cp", true))
					m.Annotations = map[string]string{"kubernetes.io/config.mirror": "0f3c9a"}
					return m
				}(),
				Spec: corev1.PodSpec{NodeName: "cp", HostNetwork: true},
			},
			want: func(w *PodInfo) {
				w.Name, w.CgroupUID, w.Workload, w.Service, w.HostNetwork = "etcd-cp", "0f3c9a", "Node/cp", "etcd", true
			},
		},
		{
			name: "static Pod 이름이 노드 이름으로 끝나지 않음",
			pod: corev1.Pod{
				ObjectMeta: meta("standalone", nil, owner("Node", "cp", true)),
				Spec:       corev1.PodSpec{NodeName: "cp"},
			},
			want: func(w *PodInfo) { w.Name, w.Workload, w.Service = "standalone", "Node/cp", "standalone" },
		},
		{
			name: "컨테이너 2개 중 하나만 상태 있음, 재시작 합, Ready",
			pod: corev1.Pod{
				ObjectMeta: meta("web", map[string]string{"app": "web"}, nil),
				Spec: corev1.PodSpec{
					InitContainers: []corev1.Container{{Name: "init"}},
					Containers:     []corev1.Container{{Name: "server"}, {Name: "sidecar"}},
				},
				Status: corev1.PodStatus{
					Phase:      corev1.PodRunning,
					Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
					ContainerStatuses: []corev1.ContainerStatus{
						{Name: "sidecar", ContainerID: "containerd://abc123", RestartCount: 2},
						{Name: "server", RestartCount: 3},
					},
				},
			},
			want: func(w *PodInfo) {
				w.Name, w.Service, w.Phase, w.Ready, w.Restarts = "web", "web", "Running", true, 5
				w.Containers = []Container{{Name: "server"}, {Name: "sidecar", ID: "abc123"}}
			},
		},
		{
			name: "CPU limit: 있으면 millicores, 없거나 0이면 비움",
			pod: corev1.Pod{
				ObjectMeta: meta("limits", nil, nil),
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: "server", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("200m")}}},
					{Name: "worker", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}},
					{Name: "zero", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("0")}}},
					{Name: "memory-only", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")}}},
				}},
			},
			want: func(w *PodInfo) {
				w.Name, w.Service = "limits", "limits"
				server, worker := 200.0, 1000.0
				w.Containers = []Container{
					{Name: "server", CPULimit: &server}, {Name: "worker", CPULimit: &worker},
					{Name: "zero"}, {Name: "memory-only"},
				}
			},
		},
		{
			name: "Ready 조건 없음, Ready=False",
			pod: corev1.Pod{
				ObjectMeta: meta("pending", nil, nil),
				Status: corev1.PodStatus{
					Phase:      corev1.PodPending,
					Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}},
				},
			},
			want: func(w *PodInfo) { w.Name, w.Service, w.Phase = "pending", "pending", "Pending" },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := base
			tt.want(&want)
			if got := Describe(&tt.pod, "app"); !reflect.DeepEqual(got, want) {
				t.Errorf("Describe()\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestPeers(t *testing.T) {
	t0 := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	agent := func(name, node, ip string, phase corev1.PodPhase, created time.Time) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(created)},
			Spec:       corev1.PodSpec{NodeName: node},
			Status:     corev1.PodStatus{PodIP: ip, Phase: phase},
		}
	}
	run := corev1.PodRunning
	tests := []struct {
		name string
		pods []*corev1.Pod
		want []Peer
	}{
		{name: "빈 입력", want: []Peer{}},
		{
			name: "자기 노드·IP 없음·종료된 Pod 제외, 노드 이름 순",
			pods: []*corev1.Pod{
				agent("a-w2", "w2", "10.0.2.5", run, t0),
				agent("a-self", "self", "10.0.0.5", run, t0),
				agent("a-w3", "w3", "", corev1.PodPending, t0),
				agent("a-w4", "w4", "10.0.4.5", corev1.PodFailed, t0),
				agent("a-w5", "w5", "10.0.5.5", corev1.PodSucceeded, t0),
				agent("a-w1", "w1", "fd00::1", run, t0),
			},
			want: []Peer{{"w1", "a-w1", "[fd00::1]:9090"}, {"w2", "a-w2", "10.0.2.5:9090"}},
		},
		{
			name: "같은 노드에 2개면 최신 1개",
			pods: []*corev1.Pod{
				agent("a-new", "w1", "10.0.1.9", run, t0.Add(time.Minute)),
				agent("a-old", "w1", "10.0.1.5", run, t0),
			},
			want: []Peer{{"w1", "a-new", "10.0.1.9:9090"}},
		},
		{
			name: "생성 시각이 같으면 이름이 뒤인 것",
			pods: []*corev1.Pod{agent("a-b", "w1", "10.0.1.2", run, t0), agent("a-a", "w1", "10.0.1.1", run, t0)},
			want: []Peer{{"w1", "a-b", "10.0.1.2:9090"}},
		},
		{
			name: "최신 Pod가 Failed면 남은 것을 쓴다",
			pods: []*corev1.Pod{
				agent("a-new", "w1", "10.0.1.9", corev1.PodFailed, t0.Add(time.Minute)),
				agent("a-old", "w1", "10.0.1.5", run, t0),
			},
			want: []Peer{{"w1", "a-old", "10.0.1.5:9090"}},
		},
		{
			name: "Pod 재생성 뒤에는 새 이름·주소",
			pods: []*corev1.Pod{agent("a-recreated", "w1", "10.0.1.77", run, t0.Add(time.Hour))},
			want: []Peer{{"w1", "a-recreated", "10.0.1.77:9090"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Peers(tt.pods, "self", 9090); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Peers()\n got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}
