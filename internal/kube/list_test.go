package kube

import (
	"context"
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func listPod(namespace, name, node string, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels},
		Spec:       corev1.PodSpec{NodeName: node},
	}
}

func names(pods []*corev1.Pod) []string {
	out := []string{}
	for _, p := range pods {
		out = append(out, p.Namespace+"/"+p.Name)
	}
	return out
}

func TestNodePods(t *testing.T) {
	client := fake.NewClientset(
		listPod("monitoring", "agent-a", "node-a", nil),
		listPod("boutique", "cart-1", "node-a", nil),
		listPod("boutique", "ad-1", "node-a", nil),
	)
	// 가짜 클라이언트는 field selector로 거르지 않으므로, 보낸 조건만 따로 확인한다.
	var fields string
	client.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		fields = action.(k8stesting.ListAction).GetListRestrictions().Fields.String()
		return false, nil, nil // 목록은 기본 동작이 돌려준다
	})

	pods, err := NodePods(context.Background(), client, "node-a")
	if err != nil {
		t.Fatal(err)
	}
	if fields != "spec.nodeName=node-a" {
		t.Errorf("field selector = %q, want spec.nodeName=node-a", fields)
	}
	want := []string{"boutique/ad-1", "boutique/cart-1", "monitoring/agent-a"} // namespace/이름 순
	if got := names(pods); !reflect.DeepEqual(got, want) {
		t.Errorf("pods = %v, want %v", got, want)
	}
}

func TestAgentPods(t *testing.T) {
	agent := map[string]string{"app.kubernetes.io/name": "monitoring-agent"}
	client := fake.NewClientset(
		listPod("monitoring", "agent-b", "node-b", agent),
		listPod("monitoring", "agent-a", "node-a", agent),
		listPod("monitoring", "collector", "node-a", map[string]string{"app.kubernetes.io/name": "collector"}),
		listPod("other", "agent-x", "node-a", agent), // 다른 namespace는 보지 않는다
	)
	pods, err := AgentPods(context.Background(), client, "monitoring", "app.kubernetes.io/name=monitoring-agent")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"monitoring/agent-a", "monitoring/agent-b"}
	if got := names(pods); !reflect.DeepEqual(got, want) {
		t.Errorf("pods = %v, want %v", got, want)
	}
}

// 연결 보고의 상대 이름 붙이기에 쓰는 전체 Pod 목록은 조건 없이 모든 namespace에 묻는다.
func TestAllPods(t *testing.T) {
	client := fake.NewClientset(
		listPod("monitoring", "agent-a", "node-a", nil),
		listPod("boutique", "cart-1", "node-b", nil),
		listPod("boutique", "ad-1", "node-c", nil),
	)
	var namespace, restrictions string
	client.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		r := action.(k8stesting.ListAction).GetListRestrictions()
		namespace, restrictions = action.GetNamespace(), r.Fields.String()+r.Labels.String()
		return false, nil, nil
	})

	pods, err := AllPods(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	if namespace != "" || restrictions != "" {
		t.Errorf("namespace, 조건 = %q, %q, want 둘 다 빈 값", namespace, restrictions)
	}
	want := []string{"boutique/ad-1", "boutique/cart-1", "monitoring/agent-a"} // 모든 노드, namespace/이름 순
	if got := names(pods); !reflect.DeepEqual(got, want) {
		t.Errorf("pods = %v, want %v", got, want)
	}
}

func TestServices(t *testing.T) {
	client := fake.NewClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "boutique", Name: "cartservice"}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "kube-dns"}},
	)
	svcs, err := Services(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, s := range svcs {
		got[s.Namespace+"/"+s.Name] = true
	}
	if want := map[string]bool{"boutique/cartservice": true, "kube-system/kube-dns": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("services = %v, want %v", got, want)
	}
}

func TestListError(t *testing.T) {
	client := fake.NewClientset()
	for _, resource := range []string{"pods", "services"} {
		client.PrependReactor("list", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("api down")
		})
	}
	if _, err := NodePods(context.Background(), client, "node-a"); err == nil {
		t.Error("NodePods: 오류가 없다")
	}
	if _, err := AgentPods(context.Background(), client, "monitoring", "app=agent"); err == nil {
		t.Error("AgentPods: 오류가 없다")
	}
	if _, err := AllPods(context.Background(), client); err == nil {
		t.Error("AllPods: 오류가 없다")
	}
	if _, err := Services(context.Background(), client); err == nil {
		t.Error("Services: 오류가 없다")
	}
}
