package controller

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The cache client isolates event-state lookup and pruning from API and pod-list costs.
type rolloutEventBenchmarkClient struct {
	client.Client
	namespace corev1.Namespace
	current   corev1.Pod
	listed    corev1.Pod
}

func (c *rolloutEventBenchmarkClient) Get(
	_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption,
) error {
	switch obj := obj.(type) {
	case *corev1.Namespace:
		*obj = c.namespace
	case *corev1.Pod:
		*obj = c.current
	}
	return nil
}

func (c *rolloutEventBenchmarkClient) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	pods, ok := list.(*corev1.PodList)
	if !ok {
		return fmt.Errorf("unexpected list type %T", list)
	}
	pods.Items = []corev1.Pod{c.listed}
	return nil
}

func BenchmarkListRolloutPods(b *testing.B) {
	for _, applications := range []int{1, 1000, 100000} {
		b.Run(fmt.Sprintf("applications=%d", applications), func(b *testing.B) {
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			app := workspaceApp("target", "target")
			kube := &rolloutEventBenchmarkClient{namespace: corev1.Namespace{
				Name: testEnvironmentNamespace(app), Labels: environmentNamespaceLabels(app),
			}}
			r := &PlacementReconciler{Client: kube}
			for i := range applications {
				owner := workspaceApp(fmt.Sprintf("application-%d", i), "resource")
				if i == 0 {
					owner = app
				}
				kube.current = corev1.Pod{
					UID: types.UID(fmt.Sprintf("pod-%d", i)), Name: "benchmark-pod", Namespace: kube.namespace.Name,
					OwnerReferences: testOwnerReferences(owner)}
				if i == 0 {
					kube.listed = kube.current
				}
				requests := r.placementForPodEvent(b.Context(), &eventsv1.Event{Namespace: kube.namespace.Name,
					Reason: pullReasonPulling, EventTime: metav1.NewMicroTime(time.Now()),
					Regarding: corev1.ObjectReference{Kind: podKind, Name: kube.current.Name, UID: kube.current.UID}})
				if len(requests) != 1 {
					b.Fatal("event was not recorded")
				}
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			retained := float64(after.HeapAlloc-before.HeapAlloc) / float64(applications)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				pods, events, err := r.listRolloutPods(b.Context(), app)
				if err != nil || len(pods) != 1 || len(events) != 1 {
					b.Fatalf("pods=%d events=%d error=%v", len(pods), len(events), err)
				}
			}
			runtime.KeepAlive(r)
			if applications >= 1000 {
				b.ReportMetric(retained, "retained-B/event")
			}
		})
	}
}

func BenchmarkDeletedReplicas(b *testing.B) {
	for _, applications := range []int{1, 1000, 100000} {
		b.Run(fmt.Sprintf("applications=%d", applications), func(b *testing.B) {
			r := &PlacementReconciler{}
			now := time.Now()
			key := types.NamespacedName{Namespace: "control", Name: "target"}
			for i := range applications {
				owner := types.NamespacedName{Namespace: key.Namespace, Name: fmt.Sprintf("application-%d", i)}
				if i == 0 {
					owner = key
				}
				r.recordDeletedPod(owner, &corev1.Pod{UID: types.UID(fmt.Sprintf("pod-%d", i))}, now)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if len(r.deletedReplicas(key, now)) != 1 {
					b.Fatal("deleted pod lost")
				}
			}
		})
	}
}

// BenchmarkCachedPodEventMemory reports the heap one trimmed event takes in an informer's indexer.
func BenchmarkCachedPodEventMemory(b *testing.B) {
	const events = 100000
	for _, tt := range []struct{ name, reason, note string }{
		{"ignored", "Started", "Started container web"},
		{"readiness", reasonUnhealthy, kubeletReadinessFailed + " HTTP probe failed with statuscode: 503"},
		{"sandbox", reasonSandboxFailed, "Failed to create pod sandbox: rpc error: code = Unknown desc = " +
			"failed to start noop process for unshare: fork/exec /proc/self/exe: no space left on device"},
	} {
		b.Run(tt.name, func(b *testing.B) {
			for range b.N {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				indexer := toolscache.NewIndexer(toolscache.MetaNamespaceKeyFunc,
					toolscache.Indexers{toolscache.NamespaceIndex: toolscache.MetaNamespaceIndexFunc})
				for i := range events {
					pod := fmt.Sprintf("web-7d9f8b6c5d-%05d", i)
					trimmed, err := trimPodEvent(&eventsv1.Event{
						Name:            pod + ".18f2a3b4c5d6e7f8",
						Namespace:       fmt.Sprintf("loco-env-01jx%022d", i%1000),
						ResourceVersion: strconv.Itoa(1000000 + i),
						UID:             types.UID(fmt.Sprintf("0d6c1f0e-8a3b-4f7c-9e2d-%012d", i)),
						Reason:          tt.reason,
						Note:            tt.note,
						EventTime:       metav1.NowMicro(),
						Regarding:       corev1.ObjectReference{Kind: podKind, Name: pod, UID: types.UID(pod)},
					})
					if err != nil {
						b.Fatal(err)
					}
					if err = indexer.Add(trimmed); err != nil {
						b.Fatal(err)
					}
				}
				runtime.GC()
				runtime.ReadMemStats(&after)
				b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc)/events, "bytes/event")
				runtime.KeepAlive(indexer)
			}
		})
	}
}
