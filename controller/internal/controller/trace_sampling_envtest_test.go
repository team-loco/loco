package controller

import (
	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"
)

var _ = Describe("Gateway trace sampling", func() {
	It("samples the app route at the app's rate and removes the policy with the route and the app", func() {
		reconciler := &ApplicationReconciler{
			Gateway:                  testGateway,
			WorkspaceNamespacePrefix: testWorkspaceNamespacePrefix,
			Client:                   k8sClient,
			APIReader:                k8sClient,
			Scheme:                   scheme.Scheme,
			LocoNamespace:            testLocoNamespace,
		}
		app := isolationTestApplication("ws-sampling", "sampling")
		app.Spec.ServiceSpec.Deployment.Observability.TraceSampling = 25
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		key := client.ObjectKey{Namespace: testEnvironmentNamespace(app), Name: getRouteName(app)}
		samplingFraction := func() *v1Gateway.Fraction {
			policy := &egv1a1.BackendTrafficPolicy{}
			Expect(k8sClient.Get(ctx, key, policy)).To(Succeed())
			Expect(policy.Spec.TargetRefs).To(HaveLen(1))
			Expect(policy.Spec.TargetRefs[0].Kind).To(BeEquivalentTo(kindHTTPRoute))
			Expect(policy.Spec.TargetRefs[0].Name).To(BeEquivalentTo(key.Name))
			return policy.Spec.Telemetry.Tracing.SamplingFraction
		}
		policyGone := func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, key, &egv1a1.BackendTrafficPolicy{}))
		}

		Expect(reconciler.ensureHTTPRoute(ctx, app)).To(Succeed())
		Expect(samplingFraction()).To(Equal(&v1Gateway.Fraction{Numerator: 25, Denominator: new(int32(100))}))

		app.Spec.ServiceSpec.Deployment.Observability.TraceSampling = 0
		Expect(reconciler.ensureHTTPRoute(ctx, app)).To(Succeed())
		Expect(samplingFraction().Numerator).To(BeZero())

		app.Spec.ServiceSpec.Routing = nil
		Expect(reconciler.ensureHTTPRoute(ctx, app)).To(Succeed())
		Expect(policyGone()).To(BeTrue())

		app.Spec.ServiceSpec.Routing = testRouting()
		Expect(reconciler.ensureHTTPRoute(ctx, app)).To(Succeed())
		Expect(reconciler.deleteAppObjects(ctx, app)).To(Succeed())
		Expect(policyGone()).To(BeTrue())
	})
})
