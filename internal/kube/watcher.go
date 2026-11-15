// Package kube는 Kubernetes API에서 자기 노드의 Pod와 다른 Agent Pod 목록을 얻는다.
package kube

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
)

// NewClient는 in-cluster 설정으로 클라이언트를 만든다.
func NewClient() (kubernetes.Interface, error) {
	// rest.Config.Timeout은 설정하지 않는다. watch가 그 시간마다 끊긴다.
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(cfg)
}

// Watcher는 자기 노드의 Pod와 Agent Pod를 각각 informer로 구독한다.
type Watcher struct {
	factories        []informers.SharedInformerFactory
	nodePods, agents cache.SharedIndexInformer
}

// NewWatcher는 (1) 모든 namespace에서 spec.nodeName=node인 Pod,
// (2) agentNamespace에서 agentSelector에 맞는 Pod를 구독하는 Watcher를 만든다.
// onWatchError는 list/watch가 실패할 때마다 불린다.
func NewWatcher(client kubernetes.Interface, node, agentNamespace, agentSelector string, onWatchError func(error)) *Watcher {
	w := &Watcher{factories: []informers.SharedInformerFactory{
		informers.NewSharedInformerFactoryWithOptions(client, 0,
			informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.FieldSelector = "spec.nodeName=" + node })),
		informers.NewSharedInformerFactoryWithOptions(client, 0,
			informers.WithNamespace(agentNamespace),
			informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = agentSelector })),
	}}
	w.nodePods = w.factories[0].Core().V1().Pods().Informer()
	w.agents = w.factories[1].Core().V1().Pods().Informer()
	for _, inf := range []cache.SharedIndexInformer{w.nodePods, w.agents} {
		// 시작 전에만 실패 없이 설정된다. 여기서는 아직 시작 전이다.
		_ = inf.SetWatchErrorHandler(func(_ *cache.Reflector, err error) { onWatchError(err) })
	}
	return w
}

// Run은 informer를 시작하고 첫 동기화를 syncTimeout까지 기다린다.
// 시간 안에 안 되면 error를 돌려주지만 informer는 ctx가 끝날 때까지 계속 동작한다.
func (w *Watcher) Run(ctx context.Context, syncTimeout time.Duration) error {
	for _, f := range w.factories {
		f.Start(ctx.Done())
	}
	syncCtx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	if !cache.WaitForCacheSync(syncCtx.Done(), w.nodePods.HasSynced, w.agents.HasSynced) {
		return errors.New("kube: pod informer가 제한 시간 안에 동기화되지 않았다")
	}
	return nil
}

// NodePods는 자기 노드의 Pod를 namespace/이름 순으로 돌려준다. 돌려준 객체는 읽기 전용이다.
func (w *Watcher) NodePods() (pods []*corev1.Pod, synced bool) { return list(w.nodePods) }

// AgentPods는 Agent Pod를 namespace/이름 순으로 돌려준다. 돌려준 객체는 읽기 전용이다.
func (w *Watcher) AgentPods() (pods []*corev1.Pod, synced bool) { return list(w.agents) }

func list(inf cache.SharedIndexInformer) ([]*corev1.Pod, bool) {
	var pods []*corev1.Pod
	for _, obj := range inf.GetStore().List() {
		if p, ok := obj.(*corev1.Pod); ok {
			pods = append(pods, p)
		}
	}
	slices.SortFunc(pods, func(a, b *corev1.Pod) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return pods, inf.HasSynced()
}
