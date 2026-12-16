package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var _ = Describe("Bucket queue", func() {
	It("deploys a service while every bucket sync waits on a hung pool", func() {
		hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		DeferCleanup(hung.Close)
		ensureTestRootSecret()
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme: k8sClient.Scheme(), Cache: CacheOptions(testNamespace, "", false),
			Controller: config.Controller{SkipNameValidation: new(true)},
			Metrics:    metricsserver.Options{BindAddress: disabledListener}, HealthProbeBindAddress: disabledListener,
		})
		Expect(err).NotTo(HaveOccurred())
		r := &PlacementReconciler{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Scheme: mgr.GetScheme(),
			LocoNamespace: testNamespace, Gateway: testGateway, Telemetry: testTelemetry(),
			ObjectStore: ObjectStoreConfig{
				Endpoint: hung.URL, RootSecret: testRootSecret, Region: testRegion, HTTP: NewObjectStoreHTTP(),
				UsageInterval: time.Minute,
			}}
		Expect(r.SetupWithManager(mgr)).To(Succeed())
		managerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- mgr.Start(managerCtx) }()
		DeferCleanup(func() { stop(); Eventually(done, bucketSyncTimeout).Should(Receive(BeNil())) })
		Expect(mgr.GetCache().WaitForCacheSync(managerCtx)).To(BeTrue())

		for i := range bucketWorkers + 2 {
			name := fmt.Sprintf("hung-%d", i)
			bucket := &locov1alpha1.Placement{
				Name: name, Namespace: testWorkspaceNamespacePrefix + "env-hung",
				Annotations: map[string]string{locov1alpha1.KeyPlacementRevision: "1"},
				Spec: locov1alpha1.PlacementSpec{
					PlacementID: "p-" + name, Type: locov1alpha1.ResourceTypeBucket, Region: testRegion,
					ResourceID: name, WorkspaceID: "ws-hung", EnvironmentID: "env-hung",
					BucketSpec: &locov1alpha1.BucketSpec{BucketName: name, QuotaBytes: 1},
				},
			}
			Expect(ensureTestNamespace(ctx, k8sClient, bucket)).To(Succeed())
			Expect(k8sClient.Create(ctx, bucket)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(removeFinalizers(bucket))).To(Succeed()) })
		}
		service := isolationTestPlacement("ws-hung", "hung-service")
		service.Spec.ServiceSpec.Routing = nil
		Expect(ensureTestNamespace(ctx, k8sClient, service)).To(Succeed())
		Expect(k8sClient.Create(ctx, service)).To(Succeed())

		Eventually(func(g Gomega) {
			deployment := &appsv1.Deployment{}
			key := client.ObjectKey{Namespace: service.Namespace, Name: testAppName(service)}
			g.Expect(k8sClient.Get(ctx, key, deployment)).To(Succeed())
		}, routeManagerWait, routeManagerPoll).Should(Succeed())
	})
})

// removeFinalizers lets a test's Placement go without its cleanup.
func removeFinalizers(app *locov1alpha1.Placement) error {
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(app), app); err != nil {
		return err
	}
	app.Finalizers = nil
	if err := k8sClient.Update(ctx, app); err != nil {
		return err
	}
	return k8sClient.Delete(ctx, app)
}
