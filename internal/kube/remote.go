package kube

import (
	"net/netip"

	corev1 "k8s.io/api/core/v1"
)

// Remote는 연결 상대 주소에 붙인 이름이다. 이름을 붙이지 못하면 두 값 모두 ""이다.
type Remote struct{ Namespace, Service string }

// Names는 연결 상대 주소 → 이름 표다. 한 주기의 Pod·Service 목록으로 만든다.
//
// Pod 안의 소켓에는 Service ClusterIP가 상대로 남으므로(주소 변환은 노드에서 일어난다)
// 대부분 Service로 찾고, Pod IP로 직접 연결한 경우(headless Service 등)는 Pod로 찾는다.
type Names struct {
	services map[netip.AddrPort]Remote // Service ClusterIP:포트 → 이름
	pods     map[netip.Addr]Remote     // Pod IP → 이름 (포트는 보지 않는다)
}

// NewNames는 Service와 Pod 목록으로 이름 표를 만든다.
// serviceLabel은 Pod 쪽 서비스 이름(Describe)에 쓰는 라벨과 같은 값(SERVICE_LABEL)이다.
func NewNames(services []corev1.Service, pods []*corev1.Pod, serviceLabel string) Names {
	n := Names{services: map[netip.AddrPort]Remote{}, pods: map[netip.Addr]Remote{}}

	for _, s := range services {
		// headless Service("None")와 ExternalName Service("")는 ClusterIP가 없어 해석에 실패한다.
		ip, err := netip.ParseAddr(s.Spec.ClusterIP)
		if err != nil {
			continue
		}
		// Pod 쪽 서비스 이름과 같아지도록 selector의 서비스 라벨 값을 쓴다.
		// selector가 없거나 그 라벨이 없으면 Service 이름을 쓴다(이름이 어긋날 수 있음).
		name := s.Spec.Selector[serviceLabel]
		if name == "" {
			name = s.Name
		}
		for _, p := range s.Spec.Ports {
			n.services[netip.AddrPortFrom(ip.Unmap(), uint16(p.Port))] = Remote{Namespace: s.Namespace, Service: name}
		}
	}

	for _, p := range pods {
		// hostNetwork Pod는 Pod IP가 노드 IP라 여러 Pod가 같은 주소를 쓴다.
		// 끝난 Pod(Succeeded·Failed)의 IP는 새 Pod에 다시 쓰일 수 있다. 둘 다 뺀다.
		if p.Spec.HostNetwork || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		ip, err := netip.ParseAddr(p.Status.PodIP) // IP가 아직 없는 Pod("")도 여기서 빠진다
		if err != nil {
			continue
		}
		n.pods[ip.Unmap()] = Remote{Namespace: p.Namespace, Service: Describe(p, serviceLabel).Service}
	}
	return n
}

// Lookup은 상대 주소의 이름을 돌려준다. Service ClusterIP:포트를 먼저 찾고, 없으면 Pod IP로 찾는다.
// 둘 다 아니면 빈 Remote(클러스터 밖 등)를 돌려준다.
func (n Names) Lookup(addr netip.AddrPort) Remote {
	if r, ok := n.services[addr]; ok {
		return r
	}
	return n.pods[addr.Addr()]
}
