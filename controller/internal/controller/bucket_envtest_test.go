package controller

import (
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var _ = Describe("Bucket Placement", func() {
	bucket := func(name string) *locov1alpha1.Placement {
		return &locov1alpha1.Placement{
			Name:      name,
			Namespace: testNamespace,
			Spec: locov1alpha1.PlacementSpec{
				PlacementID: "p-" + name, Type: locov1alpha1.ResourceTypeBucket, Region: testRegion,
				ResourceID: name, WorkspaceID: "ws", EnvironmentID: "env-" + name,
				BucketSpec: &locov1alpha1.BucketSpec{BucketName: name, QuotaBytes: 1 << 30},
			},
		}
	}

	It("records a config error and takes no finalizer", func() {
		app := bucket("bucket-unsupported")
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		r := &PlacementReconciler{
			Client:    k8sClient,
			APIReader: k8sClient,
			Scheme:    k8sClient.Scheme(),
			Telemetry: testTelemetry(),
			Gateway:   testGateway,
		}
		key := client.ObjectKeyFromObject(app)

		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(errors.Is(err, reconcile.TerminalError(nil))).To(BeTrue())
		Expect(k8sClient.Get(ctx, key, app)).To(Succeed())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemConfigError))
		Expect(app.Finalizers).To(BeEmpty())
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
	})

	It("keeps a bucket's name", func() {
		app := bucket("bucket-rename")
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		app.Spec.BucketSpec.BucketName = "bucket-renamed"
		Expect(k8sClient.Update(ctx, app)).To(MatchError(ContainSubstring("bucketName is immutable")))
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
	})

	It("refuses a disk on a bucket and a service without one", func() {
		withDisk := bucket("bucket-disk")
		withDisk.Spec.Disk = testDisk
		Expect(ensureTestNamespace(ctx, k8sClient, withDisk)).To(Succeed())
		Expect(k8sClient.Create(ctx, withDisk)).To(MatchError(ContainSubstring("a bucket takes no disk")))

		diskless := isolationTestPlacement("bucket-disk", "service-diskless")
		diskless.Spec.Disk = ""
		Expect(ensureTestNamespace(ctx, k8sClient, diskless)).To(Succeed())
		Expect(k8sClient.Create(ctx, diskless)).To(MatchError(ContainSubstring("every other type needs one")))
	})
})
