package kube

import (
	"net/netip"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func service(namespace, name, clusterIP string, selector map[string]string, ports ...int32) corev1.Service {
	s := corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       corev1.ServiceSpec{ClusterIP: clusterIP, Selector: selector},
	}
	for _, p := range ports {
		s.Spec.Ports = append(s.Spec.Ports, corev1.ServicePort{Port: p})
	}
	return s
}

func ipPod(namespace, name, ip string, labels map[string]string, hostNetwork bool, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels},
		Spec:       corev1.PodSpec{HostNetwork: hostNetwork},
		Status:     corev1.PodStatus{PodIP: ip, Phase: phase},
	}
}

func app(name string) map[string]string { return map[string]string{"app": name} }

func TestNames(t *testing.T) {
	run := corev1.PodRunning
	// ReplicaSet 소유이고 app 라벨이 없는 Pod는 Pod 쪽 서비스 이름(Describe)처럼 Deployment 이름을 쓴다.
	loadgen := ipPod("boutique", "loadgenerator-5d8f7c9b4-x1", "10.244.2.7", map[string]string{"pod-template-hash": "5d8f7c9b4"}, false, run)
	loadgen.OwnerReferences = owner("ReplicaSet", "loadgenerator-5d8f7c9b4", true)

	n := NewNames(
		[]corev1.Service{
			service("boutique", "cartservice", "10.96.0.20", app("cart"), 7070),               // selector 라벨 값을 쓴다
			service("boutique", "frontend-external", "10.96.0.30", app("frontend"), 80, 8080), // 포트 2개
			service("kube-system", "kube-dns", "10.96.0.10", map[string]string{"k8s-app": "kube-dns"}, 53, 9153),
			service("default", "kubernetes", "10.96.0.1", nil, 443),                // selector 없음
			service("boutique", "redis-headless", "None", app("redis-cart"), 6379), // headless
			service("boutique", "external-db", "", nil, 5432),                      // ExternalName처럼 ClusterIP 없음
			service("boutique", "v6", "fd00:10:96::a", app("v6app"), 80),
		},
		[]*corev1.Pod{
			ipPod("boutique", "cartservice-1", "10.244.1.5", app("cart"), false, run),
			ipPod("boutique", "redis-cart-1", "10.244.1.20", app("redis-cart"), false, run),
			loadgen,
			ipPod("kube-system", "kube-proxy-x", "192.168.0.10", app("kube-proxy"), true, run), // hostNetwork
			ipPod("boutique", "job-1", "10.244.1.9", app("job"), false, corev1.PodSucceeded),
			ipPod("boutique", "crashed-1", "10.244.1.10", app("crashed"), false, corev1.PodFailed),
			ipPod("boutique", "pending-1", "", app("pending"), false, corev1.PodPending), // IP 없음
		},
		"app",
	)

	tests := []struct {
		name, addr string
		want       Remote
	}{
		{"Service: selector의 서비스 라벨 값", "10.96.0.20:7070", Remote{"boutique", "cart"}},
		{"Service: 포트 여러 개 중 첫째", "10.96.0.30:80", Remote{"boutique", "frontend"}},
		{"Service: 포트 여러 개 중 둘째", "10.96.0.30:8080", Remote{"boutique", "frontend"}},
		{"Service: 없는 포트는 찾지 못함", "10.96.0.30:443", Remote{}},
		{"Service: selector에 서비스 라벨 없음 → Service 이름", "10.96.0.10:53", Remote{"kube-system", "kube-dns"}},
		{"Service: selector 없음 → Service 이름", "10.96.0.1:443", Remote{"default", "kubernetes"}},
		{"Service: IPv6 ClusterIP", "[fd00:10:96::a]:80", Remote{"boutique", "v6app"}},
		{"Pod IP: 포트와 상관없이 그 Pod의 서비스", "10.244.1.5:7070", Remote{"boutique", "cart"}},
		{"Pod IP: 다른 포트", "10.244.1.5:9999", Remote{"boutique", "cart"}},
		{"Pod IP: headless Service로 가는 연결은 Pod IP로 찾음", "10.244.1.20:6379", Remote{"boutique", "redis-cart"}},
		{"Pod IP: 라벨이 없으면 워크로드 이름", "10.244.2.7:8089", Remote{"boutique", "loadgenerator"}},
		{"hostNetwork Pod 제외", "192.168.0.10:10256", Remote{}},
		{"Succeeded Pod 제외", "10.244.1.9:80", Remote{}},
		{"Failed Pod 제외", "10.244.1.10:80", Remote{}},
		{"찾지 못한 주소", "8.8.8.8:443", Remote{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := n.Lookup(netip.MustParseAddrPort(tt.addr)); got != tt.want {
				t.Errorf("Lookup(%s) = %+v, want %+v", tt.addr, got, tt.want)
			}
		})
	}
}

// 목록이 비어 있어도(클러스터에 Service가 없어도) 모든 주소가 이름 없이 남는다.
func TestNamesEmpty(t *testing.T) {
	if got := NewNames(nil, nil, "app").Lookup(netip.MustParseAddrPort("10.96.0.20:7070")); got != (Remote{}) {
		t.Errorf("Lookup = %+v, want 빈 값", got)
	}
}
