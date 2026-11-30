// Package kube는 Kubernetes API에서 자기 노드의 Pod, 다른 Agent Pod, 연결 상대 이름에 쓸 전체 Pod·Service 목록을 얻는다.
package kube

import (
	"cmp"
	"context"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// NewClient는 Pod 안에서 쓰는 설정(ServiceAccount 토큰)으로 클라이언트를 만든다.
func NewClient() (kubernetes.Interface, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(cfg)
}

// NodePods는 모든 namespace에서 node에 배치된 Pod를 namespace/이름 순으로 돌려준다.
// 수집 주기마다 API 서버에 직접 묻는다. 제한 시간은 ctx로 정한다.
func NodePods(ctx context.Context, client kubernetes.Interface, node string) ([]*corev1.Pod, error) {
	list, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + node})
	if err != nil {
		return nil, err
	}
	return sorted(list.Items), nil
}

// AgentPods는 namespace에서 selector 라벨에 맞는 Agent Pod를 namespace/이름 순으로 돌려준다.
func AgentPods(ctx context.Context, client kubernetes.Interface, namespace, selector string) ([]*corev1.Pod, error) {
	list, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	return sorted(list.Items), nil
}

// AllPods는 모든 namespace·모든 노드의 Pod를 namespace/이름 순으로 돌려준다.
// 연결 보고에서 상대 Pod IP에 이름을 붙이는 데 쓴다.
func AllPods(ctx context.Context, client kubernetes.Interface) ([]*corev1.Pod, error) {
	list, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return sorted(list.Items), nil
}

// Services는 모든 namespace의 Service를 돌려준다.
// 연결 보고에서 상대 Service ClusterIP:포트에 이름을 붙이는 데 쓴다.
func Services(ctx context.Context, client kubernetes.Interface) ([]corev1.Service, error) {
	list, err := client.CoreV1().Services("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// sorted는 Pod 목록을 포인터 목록으로 바꿔 namespace/이름 순으로 정렬한다.
// 보고 안의 Pod 순서가 주기마다 같아지도록 정렬한다.
func sorted(items []corev1.Pod) []*corev1.Pod {
	pods := make([]*corev1.Pod, 0, len(items))
	for i := range items {
		pods = append(pods, &items[i])
	}
	slices.SortFunc(pods, func(a, b *corev1.Pod) int {
		if a.Namespace != b.Namespace {
			return cmp.Compare(a.Namespace, b.Namespace)
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return pods
}
