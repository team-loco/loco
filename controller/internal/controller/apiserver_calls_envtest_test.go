package controller

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// apiCallTransport counts the requests a client sends, leaving out the informers' watches.
type apiCallTransport struct {
	base  http.RoundTripper
	mu    sync.Mutex
	calls map[string]int
}

func (t *apiCallTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !req.URL.Query().Has("watch") {
		t.mu.Lock()
		t.calls[req.Method+" "+apiResource(req.URL.Path)]++
		t.mu.Unlock()
	}
	return t.base.RoundTrip(req)
}

// apiResource is the resource a request path names, without its namespace or object name.
func apiResource(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		if part == "namespaces" && i+2 < len(parts) {
			return parts[i+2]
		}
		if part == "namespaces" {
			return part
		}
	}
	switch {
	case parts[0] == "apis" && len(parts) > 3:
		return parts[3]
	case parts[0] == "api" && len(parts) > 2:
		return parts[2]
	default:
		return path
	}
}

func (t *apiCallTransport) take() map[string]int {
	t.mu.Lock()
	defer t.mu.Unlock()
	calls := t.calls
	t.calls = make(map[string]int)
	return calls
}

func describeCalls(calls map[string]int) string {
	total := 0
	lines := make([]string, 0, len(calls))
	for _, call := range slices.Sorted(maps.Keys(calls)) {
		total += calls[call]
		lines = append(lines, fmt.Sprintf("%s x%d", call, calls[call]))
	}
	return fmt.Sprintf("%d calls: %s", total, strings.Join(lines, ", "))
}

// cachedPlacements runs a manager caching the Placements' namespace and counts the requests its client sends.
type cachedPlacements struct {
	apps      []*loco.Placement
	namespace string
	transport *apiCallTransport
	cache     client.Client
	r         *PlacementReconciler
}

func startCachedPlacements(workspaceID string, resourceIDs ...string) *cachedPlacements {
	f := &cachedPlacements{transport: &apiCallTransport{calls: make(map[string]int)}}
	for _, resourceID := range resourceIDs {
		f.apps = append(f.apps, isolationTestPlacement(workspaceID, resourceID))
	}
	f.namespace = testEnvironmentNamespace(f.apps[0])
	counted := rest.CopyConfig(cfg)
	counted.Wrap(func(base http.RoundTripper) http.RoundTripper { f.transport.base = base; return f.transport })
	cacheOptions := CacheOptions(testNamespace, "", false)
	cacheOptions.DefaultNamespaces = map[string]cache.Config{testNamespace: {}, f.namespace: {}}
	cacheOptions.ByObject[&loco.Placement{}] = cache.ByObject{
		Field: fields.OneTermEqualSelector("metadata.namespace", f.namespace),
	}
	mgr, err := ctrl.NewManager(counted, ctrl.Options{
		Scheme: k8sClient.Scheme(), Cache: cacheOptions,
		Metrics: metricsserver.Options{BindAddress: disabledListener}, HealthProbeBindAddress: disabledListener,
	})
	Expect(err).NotTo(HaveOccurred())
	f.cache = mgr.GetClient()
	f.r = &PlacementReconciler{
		Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Scheme: mgr.GetScheme(),
		LocoNamespace: testNamespace, Gateway: testGateway, Telemetry: testTelemetry(),
	}
	managerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mgr.Start(managerCtx) }()
	DeferCleanup(func() { stop(); Eventually(done, routeManagerWait).Should(Receive(BeNil())) })
	Expect(ensureTestNamespace(ctx, k8sClient, f.apps[0])).To(Succeed())
	for _, app := range f.apps {
		app.Annotations = map[string]string{loco.KeyPlacementRevision: "1"}
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, app))).To(Succeed()) })
	}
	return f
}

// settle reconciles the first Placement until a reconcile only reads it, and returns that reconcile's calls.
func (f *cachedPlacements) settle() map[string]int {
	key := client.ObjectKeyFromObject(f.apps[0])
	var calls map[string]int
	Eventually(func(g Gomega) {
		f.transport.take()
		_, err := f.r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		g.Expect(err).NotTo(HaveOccurred())
		calls = f.transport.take()
		g.Expect(calls).To(Equal(map[string]int{"GET placements": 1}), describeCalls(calls))
	}, routeManagerWait, routeManagerPoll).Should(Succeed())
	return calls
}

var _ = Describe("Apiserver calls per reconcile", func() {
	It("reads only the Placement live once its applied objects are current", func() {
		f := startCachedPlacements("ws-api-calls", "api-calls-first", "api-calls-second", "api-calls-third")
		placementCalls := f.settle()
		var policies networkingv1.NetworkPolicyList
		Expect(f.cache.List(ctx, &policies, client.InNamespace(f.namespace))).To(Succeed())
		Expect(policies.Items).To(HaveLen(7))
		_, err := f.r.reconcileEnvironment(ctx, ctrl.Request{Name: f.namespace})
		Expect(err).NotTo(HaveOccurred())
		environmentCalls := f.transport.take()
		GinkgoWriter.Printf("placement reconcile: %s\nenvironment reconcile: %s\n",
			describeCalls(placementCalls), describeCalls(environmentCalls))
		Expect(environmentCalls).To(Equal(map[string]int{"GET placements": 1}), describeCalls(environmentCalls))
	})

	It("re-applies owned objects an outside edit changed or removed", func() {
		f := startCachedPlacements("ws-outside-edit", "outside-edit")
		f.settle()
		key := client.ObjectKey{Namespace: f.namespace, Name: testAppName(f.apps[0])}
		deployment := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, key, deployment)).To(Succeed())
		image := deployment.Spec.Template.Spec.Containers[0].Image
		deployment.Spec.Template.Spec.Containers[0].Image = "registry.example/outside:edit"
		Expect(k8sClient.Update(ctx, deployment)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &corev1.Service{Name: key.Name, Namespace: key.Namespace})).To(Succeed())
		Eventually(func(g Gomega) {
			_, err := f.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.apps[0])})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(k8sClient.Get(ctx, key, deployment)).To(Succeed())
			g.Expect(deployment.Spec.Template.Spec.Containers[0].Image).To(Equal(image))
			g.Expect(k8sClient.Get(ctx, key, &corev1.Service{})).To(Succeed())
		}, routeManagerWait, routeManagerPoll).Should(Succeed())
		f.settle()
	})

	It("re-applies a Service deleted after its apply in the same reconcile", func() {
		f := startCachedPlacements("ws-mid-delete", "mid-delete")
		f.settle()
		app := f.apps[0]
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), app)).To(Succeed())
		app.Annotations[loco.KeyPlacementRevision] = "2"
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		key := client.ObjectKey{Namespace: f.namespace, Name: testAppName(app)}
		cached := f.r.Client
		hook := &serviceDeletedAfterApply{Client: cached, key: key, cache: f.cache}
		f.r.Client = hook
		_, err := f.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(app)})
		Expect(err).NotTo(HaveOccurred())
		Expect(hook.deleted).To(BeTrue())
		f.r.Client = cached
		Eventually(func(g Gomega) {
			_, err := f.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(app)})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(k8sClient.Get(ctx, key, &corev1.Service{})).To(Succeed())
		}, routeManagerWait, routeManagerPoll).Should(Succeed())
	})

	It("restores a Deployment owner reference an outside edit removed", func() {
		f := startCachedPlacements("ws-outside-owner", "outside-owner")
		f.settle()
		key := client.ObjectKey{Namespace: f.namespace, Name: testAppName(f.apps[0])}
		deployment := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, key, deployment)).To(Succeed())
		Expect(deployment.OwnerReferences).NotTo(BeEmpty())
		deployment.OwnerReferences = nil
		Expect(k8sClient.Update(ctx, deployment)).To(Succeed())
		Eventually(func(g Gomega) {
			_, err := f.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.apps[0])})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(k8sClient.Get(ctx, key, deployment)).To(Succeed())
			g.Expect(deployment.OwnerReferences).NotTo(BeEmpty())
		}, routeManagerWait, routeManagerPoll).Should(Succeed())
		f.settle()
	})
})

// serviceDeletedAfterApply deletes the Placement's Service after its first apply, once the cache has seen it go.
type serviceDeletedAfterApply struct {
	client.Client
	key     client.ObjectKey
	cache   client.Client
	deleted bool
}

func (c *serviceDeletedAfterApply) Apply(
	ctx context.Context, obj runtime.ApplyConfiguration, opts ...client.ApplyOption,
) error {
	if err := c.Client.Apply(ctx, obj, opts...); err != nil {
		return err
	}
	svc, ok := obj.(*corev1ac.ServiceApplyConfiguration)
	if !ok || c.deleted || *svc.Name != c.key.Name {
		return nil
	}
	c.deleted = true
	Expect(k8sClient.Delete(ctx, &corev1.Service{Name: c.key.Name, Namespace: c.key.Namespace})).To(Succeed())
	Eventually(func() bool {
		return apierrors.IsNotFound(c.cache.Get(ctx, c.key, &corev1.Service{}))
	}, routeManagerWait, routeManagerPoll).Should(BeTrue())
	return nil
}
