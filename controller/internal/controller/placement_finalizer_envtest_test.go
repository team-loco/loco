package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// beforePatchClient runs hook once, just before the first Patch.
type beforePatchClient struct {
	client.Client
	hook func()
}

func (c *beforePatchClient) Patch(
	ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption,
) error {
	if c.hook != nil {
		hook := c.hook
		c.hook = nil
		hook()
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

var _ = Describe("Placement finalizer removal", func() {
	It("retries quietly when foregroundDeletion leaves after the controller's read", func() {
		app := isolationTestPlacement("finalizer-race", "finalizer-race")
		app.Finalizers = []string{loco.FinalizerAppResourcesCleanup, metav1.FinalizerDeleteDependents}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		Expect(k8sClient.Delete(ctx, app, client.PropagationPolicy(metav1.DeletePropagationForeground))).To(Succeed())

		key := client.ObjectKeyFromObject(app)
		gc := func() {
			GinkgoHelper()
			current := &loco.Placement{}
			Expect(k8sClient.Get(ctx, key, current)).To(Succeed())
			current.Finalizers = []string{loco.FinalizerAppResourcesCleanup}
			Expect(k8sClient.Update(ctx, current)).To(Succeed())
		}
		r := &PlacementReconciler{
			Client:        &beforePatchClient{Client: k8sClient, hook: gc},
			APIReader:     k8sClient,
			LocoNamespace: testNamespace,
		}
		req := reconcile.Request{NamespacedName: key}

		result, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(cacheBehindRequeue))
		Expect(k8sClient.Get(ctx, key, app)).To(Succeed())
		Expect(app.Finalizers).To(ConsistOf(loco.FinalizerAppResourcesCleanup))

		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, app))).To(BeTrue())
	})
})
