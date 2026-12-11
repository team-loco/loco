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
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/fields"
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

// reads counts the GETs and LISTs among calls.
func reads(calls map[string]int) map[string]int {
	read := make(map[string]int)
	for call, count := range calls {
		if strings.HasPrefix(call, http.MethodGet+" ") {
			read[call] = count
		}
	}
	return read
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

var _ = Describe("Apiserver calls per reconcile", func() {
	It("reads only the Placement and its staged objects live once the cache holds the rest", func() {
		apps := []*loco.Placement{
			isolationTestPlacement("ws-api-calls", "api-calls-first"),
			isolationTestPlacement("ws-api-calls", "api-calls-second"),
			isolationTestPlacement("ws-api-calls", "api-calls-third"),
		}
		namespace := testEnvironmentNamespace(apps[0])
		transport := &apiCallTransport{calls: make(map[string]int)}
		counted := rest.CopyConfig(cfg)
		counted.Wrap(func(base http.RoundTripper) http.RoundTripper { transport.base = base; return transport })
		cacheOptions := CacheOptions(testNamespace, "", false)
		cacheOptions.DefaultNamespaces = map[string]cache.Config{testNamespace: {}, namespace: {}}
		cacheOptions.ByObject[&loco.Placement{}] = cache.ByObject{
			Field: fields.OneTermEqualSelector("metadata.namespace", namespace),
		}
		mgr, err := ctrl.NewManager(counted, ctrl.Options{
			Scheme: k8sClient.Scheme(), Cache: cacheOptions,
			Metrics: metricsserver.Options{BindAddress: disabledListener}, HealthProbeBindAddress: disabledListener,
		})
		Expect(err).NotTo(HaveOccurred())
		r := &PlacementReconciler{
			Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Scheme: mgr.GetScheme(),
			LocoNamespace: testNamespace, Gateway: testGateway, Telemetry: testTelemetry(),
		}
		managerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- mgr.Start(managerCtx) }()
		DeferCleanup(func() { stop(); Eventually(done, routeManagerWait).Should(Receive(BeNil())) })
		Expect(ensureTestNamespace(ctx, k8sClient, apps[0])).To(Succeed())
		for _, app := range apps {
			app.Annotations = map[string]string{loco.KeyPlacementRevision: "1"}
			Expect(k8sClient.Create(ctx, app)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, app))).To(Succeed()) })
		}
		key := client.ObjectKeyFromObject(apps[0])
		deployment := client.ObjectKey{Namespace: namespace, Name: testAppName(apps[0])}
		Eventually(func(g Gomega) {
			_, reconcileErr := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			g.Expect(reconcileErr).NotTo(HaveOccurred())
			var policies networkingv1.NetworkPolicyList
			g.Expect(mgr.GetClient().List(ctx, &policies, client.InNamespace(namespace))).To(Succeed())
			g.Expect(policies.Items).To(HaveLen(7))
			g.Expect(mgr.GetClient().Get(ctx, deployment, &appsv1.Deployment{})).To(Succeed())
		}, routeManagerWait, routeManagerPoll).Should(Succeed())
		_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		transport.take()
		_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		placementCalls := transport.take()
		_, err = r.reconcileEnvironment(ctx, ctrl.Request{Name: namespace})
		Expect(err).NotTo(HaveOccurred())
		environmentCalls := transport.take()
		GinkgoWriter.Printf("placement reconcile: %s\nenvironment reconcile: %s\n",
			describeCalls(placementCalls), describeCalls(environmentCalls))
		Expect(reads(placementCalls)).To(Equal(map[string]int{"GET placements": 1}), describeCalls(placementCalls))
		Expect(placementCalls).NotTo(HaveKey(HavePrefix(http.MethodDelete)), describeCalls(placementCalls))
		Expect(environmentCalls).To(Equal(map[string]int{"GET placements": 1}), describeCalls(environmentCalls))
	})
})
