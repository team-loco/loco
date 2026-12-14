package controller

import (
	"strconv"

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

const testEnvSecretKey = "TOKEN"

var _ = Describe("Placement ownership", func() {
	It("owns its workloads and copies the agent's staged Secret", func() {
		app := isolationTestPlacement("ownership", "ownership")
		app.Spec.PlacementID = "placement-identity"
		app.Annotations = map[string]string{loco.KeyPlacementRevision: "1"}
		app.Spec.ServiceSpec.Routing = testRouting()
		app.Spec.ServiceSpec.Resources.Scalers = loco.ScalersSpec{Enabled: true, CPUTarget: 70}
		name := loco.PlacementEnvSecretName(&app.Spec, 1)
		app.Spec.ServiceSpec.Deployment.EnvSecretRef = &loco.EnvSecretRef{
			Name:     loco.StagedEnvSecretName(app.Spec.PlacementID),
			Revision: 1,
		}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		secret := &corev1.Secret{Name: loco.StagedEnvSecretName(app.Spec.PlacementID), Namespace: testNamespace,
			Labels: map[string]string{loco.KeyPlacementID: app.Spec.PlacementID, loco.KeyPlacementRevision: "1"},
			Data:   map[string][]byte{testEnvSecretKey: []byte("synthetic")},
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
			Expect(metav1.GetControllerOf(child).BlockOwnerDeletion).To(HaveValue(BeTrue()),
				"%T must block foreground deletion", child)
		}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(secret), secret)).To(Succeed())
		Expect(secret.ResourceVersion).To(Equal(version))
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), dep)).To(Succeed())
		Expect(dep.Spec.Template.Spec.Containers[0].EnvFrom[0].SecretRef.Name).To(Equal(name))
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, req.NamespacedName, app))).To(BeTrue())
		// Envtest has no garbage collector; e2e verifies the owned children are removed.
	})

	It("restores the pod template when canceling with unchanged Secret values", func() {
		app := isolationTestPlacement("secret-cancel", "secret-cancel")
		app.Spec.PlacementID = "secret-cancel"
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		source := &corev1.Secret{Name: loco.StagedEnvSecretName(app.Spec.PlacementID), Namespace: testNamespace,
			Labels: map[string]string{loco.KeyPlacementID: app.Spec.PlacementID},
			Data:   map[string][]byte{testEnvSecretKey: []byte("first")}}
		Expect(k8sClient.Create(ctx, source)).To(Succeed())
		owner := *metav1.NewControllerRef(app, loco.GroupVersion.WithKind("Placement"))
		owner.UID = "predecessor"
		foreign := &corev1.Secret{Name: loco.PlacementEnvSecretName(&app.Spec, 1), Namespace: app.Namespace,
			Labels: managedLabels(app), OwnerReferences: []metav1.OwnerReference{owner}, Data: source.Data}
		foreign.Labels[loco.KeyPlacementRevision] = "1"
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())
		r := &PlacementReconciler{Client: k8sClient, APIReader: k8sClient, LocoNamespace: testNamespace}
		place := func(revision int64) corev1.PodTemplateSpec {
			GinkgoHelper()
			source.Labels[loco.KeyPlacementRevision] = strconv.FormatInt(revision, 10)
			Expect(k8sClient.Update(ctx, source)).To(Succeed())
			app.Annotations = map[string]string{loco.KeyPlacementRevision: strconv.FormatInt(revision, 10)}
			app.Spec.Container().EnvSecretRef = &loco.EnvSecretRef{Name: source.Name, Revision: revision}
			mount, err := r.ensureEnvSecret(ctx, app)
			Expect(err).NotTo(HaveOccurred())
			_, err = r.ensureDeployment(ctx, app, mount)
			Expect(err).NotTo(HaveOccurred())
			return appDeployment(app).Spec.Template
		}
		previous := place(2)
		Expect(
			previous.Spec.Containers[0].EnvFrom[0].SecretRef.Name,
		).To(Equal(loco.PlacementEnvSecretName(&app.Spec, 2)))
		templateReplicaSet(app, "serving")
		app.Spec.Container().Image = "registry.example.com/app:stuck"
		Expect(place(3)).NotTo(Equal(previous))
		app.Spec.Container().Image = testImage
		Expect(place(4)).To(Equal(previous))
		Expect(r.pruneServiceEnvSecrets(ctx, app)).To(Succeed())
		first := &corev1.Secret{}
		key := client.ObjectKey{Namespace: app.Namespace, Name: previous.Spec.Containers[0].EnvFrom[0].SecretRef.Name}
		Expect(k8sClient.Get(ctx, key, first)).To(Succeed())

		app.Spec.Container().Image = "registry.example.com/app:stuck"
		place(5)
		source.Data[testEnvSecretKey] = []byte("second")
		app.Spec.Container().Image = testImage
		changed := place(6)
		Expect(changed).NotTo(Equal(previous))
		name := changed.Spec.Containers[0].EnvFrom[0].SecretRef.Name
		Expect(name).To(Equal(loco.PlacementEnvSecretName(&app.Spec, 6)))
		current := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: app.Namespace, Name: name}, current)).To(Succeed())
		Expect(string(current.Data[testEnvSecretKey])).To(Equal("second"))
		Expect(k8sClient.Get(ctx, key, first)).To(Succeed())
		Expect(string(first.Data[testEnvSecretKey])).To(Equal("first"))
	})

	It("retains copied Secret revisions referenced during a service rollout", func() {
		app := isolationTestPlacement("secret-rollout", "secret-rollout")
		app.Annotations = map[string]string{loco.KeyPlacementRevision: "1"}
		app.Spec.PlacementID = "secret-rollout"
		source := &corev1.Secret{Name: loco.StagedEnvSecretName(app.Spec.PlacementID), Namespace: testNamespace,
			Labels: map[string]string{loco.KeyPlacementID: app.Spec.PlacementID, loco.KeyPlacementRevision: "1"},
			Data:   map[string][]byte{testEnvSecretKey: []byte("old")}}
		app.Spec.Container().EnvSecretRef = &loco.EnvSecretRef{Name: source.Name, Revision: 1}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, source)).To(Succeed())
		r := &PlacementReconciler{
			Client:        k8sClient,
			APIReader:     k8sClient,
			Gateway:       testGateway,
			LocoNamespace: testNamespace,
			Telemetry:     testTelemetry(),
		}
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, req.NamespacedName, dep)).To(Succeed())
		set := &appsv1.ReplicaSet{
			Name:      app.Name + "-old",
			Namespace: app.Namespace,
			Labels:    dep.Spec.Template.Labels,
			Spec: appsv1.ReplicaSetSpec{
				Replicas: new(int32(1)),
				Selector: dep.Spec.Selector,
				Template: dep.Spec.Template,
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())
		pod := &corev1.Pod{
			Name:      app.Name + "-old",
			Namespace: app.Namespace,
			Labels:    dep.Spec.Template.Labels,
			Spec:      dep.Spec.Template.Spec,
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		source.Labels[loco.KeyPlacementRevision] = "2"
		source.Data[testEnvSecretKey] = []byte("new")
		Expect(k8sClient.Update(ctx, source)).To(Succeed())
		Expect(k8sClient.Get(ctx, req.NamespacedName, app)).To(Succeed())
		app.Annotations[loco.KeyPlacementRevision] = "2"
		app.Spec.Container().EnvSecretRef.Revision = 2
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		newName := loco.PlacementEnvSecretName(&app.Spec, 2)
		Expect(k8sClient.Get(ctx, req.NamespacedName, dep)).To(Succeed())
		Expect(dep.Spec.Template.Spec.Containers[0].EnvFrom[0].SecretRef.Name).To(Equal(newName))
		old := &corev1.Secret{}
		oldKey := client.ObjectKey{Namespace: app.Namespace, Name: loco.PlacementEnvSecretName(&app.Spec, 1)}
		Expect(k8sClient.Get(ctx, oldKey, old)).To(Succeed())
		Expect(string(old.Data[testEnvSecretKey])).To(Equal("old"))
		Expect(k8sClient.Delete(ctx, set)).To(Succeed())
		Expect(r.pruneServiceEnvSecrets(ctx, app)).To(Succeed())
		Expect(k8sClient.Get(ctx, oldKey, old)).To(Succeed())
		Expect(k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0))).To(Succeed())
		Expect(r.pruneServiceEnvSecrets(ctx, app)).To(Succeed())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, oldKey, old))).To(BeTrue())
		current := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: app.Namespace, Name: newName}, current)).To(Succeed())
		Expect(string(current.Data[testEnvSecretKey])).To(Equal("new"))
		Expect(metav1.IsControlledBy(current, app)).To(BeTrue())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(source), source)).To(Succeed())
		Expect(source.OwnerReferences).To(BeEmpty())
	})
})
