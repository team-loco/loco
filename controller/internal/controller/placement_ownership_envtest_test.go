package controller

import (
	"fmt"

	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var _ = Describe("Placement ownership", func() {
	It("owns its workloads and references the agent's environment Secret", func() {
		app := isolationTestPlacement("ownership", "ownership")
		app.Spec.PlacementID = "placement-identity"
		app.Annotations = map[string]string{loco.KeyPlacementRevision: "1"}
		app.Spec.ServiceSpec.Routing = testRouting()
		app.Spec.ServiceSpec.Resources.Scalers = loco.ScalersSpec{Enabled: true, CPUTarget: 70}
		name := loco.EnvSecretName(app.Spec.ResourceID)
		app.Spec.ServiceSpec.Deployment.EnvSecretRef = &loco.EnvSecretRef{Name: name, Revision: 1}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		secret := &corev1.Secret{Name: name, Namespace: app.Namespace,
			OwnerReferences: testOwnerReferences(app),
			Labels:          map[string]string{loco.KeyPlacementRevision: "1"},
			Data:            map[string][]byte{"TOKEN": []byte("synthetic")},
		}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
		version := secret.ResourceVersion
		r := &PlacementReconciler{Client: k8sClient, APIReader: k8sClient,
			Gateway: testGateway, LocoNamespace: testNamespace, Telemetry: testTelemetry(),
		}
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		children := []client.Object{
			&appsv1.Deployment{Name: app.Name}, &corev1.Service{Name: app.Name},
			&autoscalingv2.HorizontalPodAutoscaler{Name: app.Name}, &corev1.ServiceAccount{Name: app.Name},
			&corev1.Secret{Name: name}, &corev1.Service{Name: app.Spec.Slug},
			&gatewayv1.HTTPRoute{Name: getRouteName(app)}, &egv1a1.BackendTrafficPolicy{Name: getRouteName(app)},
			&networkingv1.NetworkPolicy{Name: getGatewayPolicyName(app)},
		}
		for _, child := range children {
			child.SetNamespace(app.Namespace)
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(child), child)).To(Succeed())
			Expect(metav1.IsControlledBy(child, app)).To(BeTrue(), "%T has the wrong owner", child)
			fmt.Fprintf(
				GinkgoWriter,
				"child=%T namespace=%s name=%s owner=Placement/%s uid_match=true\n",
				child,
				child.GetNamespace(),
				child.GetName(),
				app.Name,
			)
		}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(secret), secret)).To(Succeed())
		Expect(secret.ResourceVersion).To(Equal(version))
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), dep)).To(Succeed())
		Expect(dep.Spec.Template.Spec.Containers[0].EnvFrom[0].SecretRef.Name).To(Equal(secret.Name))
		fmt.Fprintf(
			GinkgoWriter,
			"input=Placement/%s spec.placementId=%s secret=%s secret_rewritten=false\n",
			app.Name,
			app.Spec.PlacementID,
			secret.Name,
		)
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		for _, child := range children {
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(child), child))).To(BeTrue())
		}
	})
})
