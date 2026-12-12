package controller

import (
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/team-loco/loco/controller/internal/managed"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const convergePlacementID = "p-converge"

var _ = Describe("Placement reconcile", func() {
	It("defaults SDK injection on and sampling to every trace, and preserves an explicit opt-out", func() {
		for _, tc := range []struct {
			name     string
			settings map[string]any
			want     bool
		}{
			{name: "injection-omitted", want: true},
			{name: "injection-empty", settings: map[string]any{}, want: true},
			{name: "injection-disabled", settings: map[string]any{"injectOtel": false}},
		} {
			app := testPlacement()
			app.Name, app.Namespace = tc.name, testNamespace
			obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(app)
			Expect(err).NotTo(HaveOccurred())
			raw := &unstructured.Unstructured{Object: obj}
			raw.SetGroupVersionKind(locov1alpha1.GroupVersion.WithKind("Placement"))
			unstructured.RemoveNestedField(raw.Object, "spec", "serviceSpec", "deployment", "observability")
			if tc.settings != nil {
				Expect(unstructured.SetNestedMap(raw.Object, tc.settings,
					"spec", "serviceSpec", "deployment", "observability")).To(Succeed())
			}
			Expect(k8sClient.Create(ctx, raw)).To(Succeed())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(raw), app)).To(Succeed())
			Expect(app.Spec.ServiceSpec.Deployment.Observability.InjectOtel).To(Equal(tc.want))
			Expect(app.Spec.ServiceSpec.Deployment.Observability.TraceSampling).To(BeEquivalentTo(100))
			Expect(k8sClient.Delete(ctx, app)).To(Succeed())
		}
	})

	It("converges without rewriting unchanged objects and releases its finalizer on delete", func() {
		pullSecretName := testPullSecretName
		pullSecret := &corev1.Secret{
			Name: pullSecretName, Namespace: testNamespace,
			Type: corev1.SecretTypeDockerConfigJson,
			Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
		}
		Expect(k8sClient.Create(ctx, pullSecret)).To(Succeed())

		const convergeName = "converge"
		app := &locov1alpha1.Placement{
			Name: "resource-" + convergeName, Namespace: testWorkspaceNamespacePrefix + "env-ws",
			Annotations: map[string]string{locov1alpha1.KeyPlacementID: convergePlacementID},
			Spec: locov1alpha1.PlacementSpec{
				PlacementID:   convergePlacementID,
				Disk:          testDisk,
				Type:          testAppType,
				Region:        testRegion,
				ResourceID:    convergeName,
				Slug:          convergeName,
				WorkspaceID:   "ws",
				EnvironmentID: "env-ws",
				ServiceSpec: &locov1alpha1.ServiceSpec{
					Deployment: &locov1alpha1.ServiceDeploymentSpec{
						Platform:      testPlatform,
						Image:         "registry.example.com/app:v1",
						Observability: locov1alpha1.ObservabilityConfig{InjectOtel: true},
						Port:          new(int32(8080)),
						Env:           map[string]string{"B": "2", "A": "1", "C": "3"},
						EnvSecretRef:  &locov1alpha1.EnvSecretRef{Name: "env-converge", Revision: 2},
					},
					Resources:            testResources(),
					RestartPolicy:        testRestartPolicy,
					DeployTimeoutSeconds: testDeployTimeout,
				},
			},
		}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		podNamespace := &corev1.Namespace{Name: testEnvironmentNamespace(app)}
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, podNamespace))).To(Succeed())

		r := &PlacementReconciler{
			Gateway: testGateway,

			Client:         k8sClient,
			APIReader:      k8sClient,
			Scheme:         k8sClient.Scheme(),
			LocoNamespace:  testNamespace,
			Telemetry:      testTelemetry(),
			PullSecretName: pullSecretName,
		}
		appKey := client.ObjectKeyFromObject(app)
		req := reconcile.Request{NamespacedName: appKey}
		depKey := client.ObjectKey{
			Namespace: testEnvironmentNamespace(app),
			Name:      testAppName(app),
		}
		envSecretName := locov1alpha1.PlacementEnvSecretName(&app.Spec, 2)
		envKey := client.ObjectKey{Namespace: depKey.Namespace, Name: envSecretName}
		imageKey := client.ObjectKey{Namespace: depKey.Namespace, Name: workspacePullSecretName}

		result, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(envSecretRequeue))
		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())
		Expect(app.Status.Rollout == nil || !app.Status.Rollout.Available).To(BeTrue())
		dep := &appsv1.Deployment{}
		err = k8sClient.Get(ctx, depKey, dep)
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "a Deployment was created before its secrets arrived")

		staged := &corev1.Secret{
			Name: "env-converge", Namespace: testNamespace,
			Labels: map[string]string{
				locov1alpha1.KeyPlacementID:       convergePlacementID,
				locov1alpha1.KeyPlacementRevision: "1",
			},
			Data: map[string][]byte{"DATABASE_URL": []byte("postgres://old")},
		}
		Expect(k8sClient.Create(ctx, staged)).To(Succeed())
		result, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(envSecretRequeue))

		staged.Labels[locov1alpha1.KeyPlacementRevision] = "2"
		staged.Data["DATABASE_URL"] = []byte("postgres://new")
		Expect(k8sClient.Update(ctx, staged)).To(Succeed())
		result, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, depKey, dep)).To(Succeed())
		container := dep.Spec.Template.Spec.Containers[0]
		Expect(container.EnvFrom[0].SecretRef.Name).To(Equal(envSecretName))
		Expect(
			dep.Spec.Selector.MatchLabels,
		).To(Equal(map[string]string{labelApp: testAppName(app)}))
		Expect(
			dep.Spec.Template.Labels,
		).To(HaveKeyWithValue(labelAppKubernetesName, testAppName(app)))
		Expect(container.Env).To(ContainElement(corev1.EnvVar{
			Name:  envOTLPEndpoint,
			Value: testCollectorEndpoint,
		}))
		Expect(container.Env).To(ContainElement(corev1.EnvVar{
			Name:  envOTelServiceName,
			Value: convergeName,
		}))
		plainStart := len(container.Env) - len(app.Spec.ServiceSpec.Deployment.Env)
		Expect(container.Env[plainStart:]).To(Equal([]corev1.EnvVar{
			{Name: "A", Value: "1"},
			{Name: "B", Value: "2"},
			{Name: "C", Value: "3"},
		}))
		checksum := dep.Spec.Template.Annotations[locolabels.AnnotationEnvSecretChecksum]
		Expect(checksum).NotTo(BeEmpty())
		envSecret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, envKey, envSecret)).To(Succeed())
		Expect(envSecret.Data).To(Equal(map[string][]byte{"DATABASE_URL": []byte("postgres://new")}))
		imageSecret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, imageKey, imageSecret)).To(Succeed())
		Expect(imageSecret.Type).To(Equal(corev1.SecretTypeDockerConfigJson))
		Expect(imageSecret.Data).To(Equal(pullSecret.Data))
		Expect(imageSecret.Labels).To(HaveKeyWithValue(locolabels.LabelManagedBy, locolabels.ControllerManagedBy))
		Expect(imageSecret.Labels).To(HaveKeyWithValue(locolabels.LabelWorkspaceID, app.Spec.WorkspaceID))
		Expect(imageSecret.OwnerReferences).To(BeEmpty())
		sa := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, depKey, sa)).To(Succeed())
		Expect(sa.ImagePullSecrets).To(ConsistOf(corev1.LocalObjectReference{Name: workspacePullSecretName}))
		Expect(k8sClient.Get(ctx, depKey, &corev1.Service{})).To(Succeed())
		gatewayPolicyKey := client.ObjectKey{Namespace: depKey.Namespace, Name: getGatewayPolicyName(app)}
		err = k8sClient.Get(ctx, gatewayPolicyKey, &networkingv1.NetworkPolicy{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())
		Expect(app.Status.Rollout == nil || !app.Status.Rollout.Available).To(BeTrue())
		Expect(app.Finalizers).To(ConsistOf(locov1alpha1.FinalizerAppResourcesCleanup))
		depVersion := dep.ResourceVersion

		// The first repeat records the applied spec its predecessor's applies produced; the next one writes nothing.
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())
		appVersion := app.ResourceVersion
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, depKey, dep)).To(Succeed())
		Expect(dep.ResourceVersion).To(Equal(depVersion))
		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())
		Expect(app.ResourceVersion).To(Equal(appVersion))

		previous := staged
		staged = staged.DeepCopy()
		staged.Name = "env-converge-next"
		staged.ResourceVersion, staged.UID = "", ""
		staged.Labels[locov1alpha1.KeyPlacementRevision] = "3"
		staged.Data["DATABASE_URL"] = []byte("postgres://next")
		Expect(k8sClient.Create(ctx, staged)).To(Succeed())
		// The old reference cannot satisfy the newly requested revision.
		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())
		app.Spec.ServiceSpec.Deployment.EnvSecretRef.Revision = 3
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		result, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(envSecretRequeue))
		envKey.Name = locov1alpha1.PlacementEnvSecretName(&app.Spec, 3)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, envKey, envSecret))).To(BeTrue())
		Expect(k8sClient.Get(ctx, depKey, dep)).To(Succeed())
		Expect(dep.Spec.Template.Annotations).To(HaveKeyWithValue(locolabels.AnnotationEnvSecretChecksum, checksum))

		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())
		app.Spec.ServiceSpec.Deployment.EnvSecretRef.Name = staged.Name
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, envKey, envSecret)).To(Succeed())
		Expect(envSecret.Data).To(HaveKeyWithValue("DATABASE_URL", []byte("postgres://next")))
		Expect(k8sClient.Get(ctx, depKey, dep)).To(Succeed())
		next := dep.Spec.Template.Annotations[locolabels.AnnotationEnvSecretChecksum]
		Expect(next).NotTo(Or(BeEmpty(), Equal(checksum)), "new secret values left the pod template alone")

		Expect(k8sClient.Update(ctx, staged)).To(Succeed())
		generation := dep.Generation
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, depKey, dep)).To(Succeed())
		Expect(dep.Generation).To(Equal(generation), "restaging the same secret values changed the pod template")

		rotated := []byte(`{"auths":{"registry.example.com":{}}}`)
		pullSecret.Data = map[string][]byte{corev1.DockerConfigJsonKey: rotated}
		Expect(k8sClient.Update(ctx, pullSecret)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, imageKey, imageSecret)).To(Succeed())
		Expect(imageSecret.Data).To(HaveKeyWithValue(corev1.DockerConfigJsonKey, rotated))

		r.PullSecretName = ""
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(ctx, imageKey, imageSecret)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		Expect(k8sClient.Get(ctx, depKey, sa)).To(Succeed())
		Expect(sa.ImagePullSecrets).To(BeEmpty())

		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())
		app.Spec.ServiceSpec.Deployment.EnvSecretRef = nil
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(ctx, envKey, envSecret)
		Expect(err).NotTo(HaveOccurred())
		Expect(metav1.IsControlledBy(envSecret, app)).To(BeTrue())
		Expect(k8sClient.Get(ctx, depKey, dep)).To(Succeed())
		Expect(dep.Spec.Template.Spec.Containers[0].EnvFrom).To(BeEmpty())
		Expect(dep.Spec.Template.Annotations).NotTo(HaveKey(locolabels.AnnotationEnvSecretChecksum))

		Expect(k8sClient.Delete(ctx, staged)).To(Succeed())
		Expect(k8sClient.Delete(ctx, previous)).To(Succeed())
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(ctx, appKey, app)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		Expect(k8sClient.Delete(ctx, pullSecret)).To(Succeed())
	})

	It("shares one pull secret across the apps of a workspace", func() {
		pullSecret := &corev1.Secret{
			Name: "shared-registry-pull", Namespace: testNamespace,
			Type: corev1.SecretTypeDockerConfigJson,
			Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
		}
		Expect(k8sClient.Create(ctx, pullSecret)).To(Succeed())

		first := isolationTestPlacement("ws-shared-pull", "shared-pull-first")
		second := isolationTestPlacement("ws-shared-pull", "shared-pull-second")
		first.Spec.ServiceSpec.Routing = nil
		second.Spec.ServiceSpec.Routing = nil
		Expect(ensureTestNamespace(ctx, k8sClient, first)).To(Succeed())
		Expect(k8sClient.Create(ctx, first)).To(Succeed())
		Expect(ensureTestNamespace(ctx, k8sClient, second)).To(Succeed())
		Expect(k8sClient.Create(ctx, second)).To(Succeed())

		r := &PlacementReconciler{
			Gateway: testGateway,

			Client:         k8sClient,
			APIReader:      k8sClient,
			Scheme:         k8sClient.Scheme(),
			LocoNamespace:  testNamespace,
			Telemetry:      testTelemetry(),
			PullSecretName: pullSecret.Name,
		}
		firstKey := client.ObjectKeyFromObject(first)
		secondKey := client.ObjectKeyFromObject(second)
		firstReq := reconcile.Request{NamespacedName: firstKey}
		secondReq := reconcile.Request{NamespacedName: secondKey}
		namespace := testEnvironmentNamespace(first)
		secretKey := client.ObjectKey{Namespace: namespace, Name: workspacePullSecretName}
		firstName := testAppName(first)
		secondName := testAppName(second)
		firstSAKey := client.ObjectKey{Namespace: namespace, Name: firstName}
		secondSAKey := client.ObjectKey{Namespace: namespace, Name: secondName}
		reference := corev1.LocalObjectReference{Name: workspacePullSecretName}

		_, err := r.Reconcile(ctx, firstReq)
		Expect(err).NotTo(HaveOccurred())
		_, err = r.Reconcile(ctx, secondReq)
		Expect(err).NotTo(HaveOccurred())

		secrets := &corev1.SecretList{}
		Expect(k8sClient.List(ctx, secrets, client.InNamespace(namespace))).To(Succeed())
		var pullSecrets []string
		for _, secret := range secrets.Items {
			if secret.Type == corev1.SecretTypeDockerConfigJson {
				pullSecrets = append(pullSecrets, secret.Name)
			}
		}
		Expect(pullSecrets).To(ConsistOf(workspacePullSecretName))

		sa := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, firstSAKey, sa)).To(Succeed())
		Expect(sa.ImagePullSecrets).To(ConsistOf(reference))
		Expect(k8sClient.Get(ctx, secondSAKey, sa)).To(Succeed())
		Expect(sa.ImagePullSecrets).To(ConsistOf(reference))

		rotated := []byte(`{"auths":{"registry.example.com":{}}}`)
		pullSecret.Data = map[string][]byte{corev1.DockerConfigJsonKey: rotated}
		Expect(k8sClient.Update(ctx, pullSecret)).To(Succeed())
		requests := r.placementPerEnvironment(ctx, pullSecret)
		var workspaceRequests []reconcile.Request
		for _, req := range requests {
			if req == firstReq || req == secondReq {
				workspaceRequests = append(workspaceRequests, req)
			}
		}
		Expect(workspaceRequests).To(HaveLen(1))
		_, err = r.Reconcile(ctx, workspaceRequests[0])
		Expect(err).NotTo(HaveOccurred())
		workspaceSecret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, secretKey, workspaceSecret)).To(Succeed())
		Expect(workspaceSecret.Data).To(HaveKeyWithValue(corev1.DockerConfigJsonKey, rotated))

		Expect(k8sClient.Delete(ctx, first)).To(Succeed())
		_, err = r.Reconcile(ctx, firstReq)
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(ctx, firstKey, first)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		Expect(k8sClient.Get(ctx, secretKey, workspaceSecret)).To(Succeed())
		Expect(k8sClient.Get(ctx, secondSAKey, sa)).To(Succeed())
		Expect(sa.ImagePullSecrets).To(ConsistOf(reference))

		r.PullSecretName = ""
		_, err = r.Reconcile(ctx, secondReq)
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(ctx, secretKey, workspaceSecret)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		Expect(k8sClient.Get(ctx, secondSAKey, sa)).To(Succeed())
		Expect(sa.ImagePullSecrets).To(BeEmpty())

		Expect(k8sClient.Delete(ctx, second)).To(Succeed())
		_, err = r.Reconcile(ctx, secondReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Delete(ctx, pullSecret)).To(Succeed())
	})

	It("copies the agent's workspace pull secret in registry token mode", func() {
		app := isolationTestPlacement("ws-token-pull", "token-pull")
		app.Spec.ServiceSpec.Routing = nil
		sibling := isolationTestPlacement("ws-token-pull", "token-pull-sibling")
		sibling.Spec.ServiceSpec.Routing = nil
		elsewhere := isolationTestPlacement("ws-token-elsewhere", "token-pull-elsewhere")
		elsewhere.Spec.ServiceSpec.Routing = nil
		for _, created := range []*locov1alpha1.Placement{app, sibling, elsewhere} {
			Expect(ensureTestNamespace(ctx, k8sClient, created)).To(Succeed())
			Expect(k8sClient.Create(ctx, created)).To(Succeed())
		}

		r := &PlacementReconciler{
			Gateway: testGateway,

			Client:            k8sClient,
			APIReader:         k8sClient,
			Scheme:            k8sClient.Scheme(),
			LocoNamespace:     testNamespace,
			Telemetry:         testTelemetry(),
			RegistryTokenMode: true,
		}
		appKey := client.ObjectKeyFromObject(app)
		req := reconcile.Request{NamespacedName: appKey}
		namespace := testEnvironmentNamespace(app)
		copyKey := client.ObjectKey{Namespace: namespace, Name: workspacePullSecretName}
		saKey := client.ObjectKey{Namespace: namespace, Name: testAppName(app)}

		result, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(registryPullSecretRequeue))
		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())
		Expect(app.Status.Rollout == nil || !app.Status.Rollout.Available).To(BeTrue())
		err = k8sClient.Get(ctx, copyKey, &corev1.Secret{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		sourceName := locov1alpha1.RegistryPullSecretName(app.Spec.WorkspaceID)
		issued := []byte(`{"auths":{"registry.example.com":{"username":"loco-pull","password":"first"}}}`)
		source := &corev1.Secret{
			Name: sourceName, Namespace: testNamespace,
			Labels: map[string]string{locov1alpha1.LabelRegistryPull: app.Spec.WorkspaceID},
			Type:   corev1.SecretTypeDockerConfigJson,
			Data:   map[string][]byte{corev1.DockerConfigJsonKey: issued},
		}
		Expect(k8sClient.Create(ctx, source)).To(Succeed())
		Expect(r.isPullSecret(source)).To(BeTrue())
		siblingReq := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(sibling)}
		Expect(r.placementsForPullSecret(ctx, source)).To(ConsistOf(req, siblingReq))

		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		copied := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, copyKey, copied)).To(Succeed())
		Expect(copied.Type).To(Equal(corev1.SecretTypeDockerConfigJson))
		Expect(copied.Data).To(Equal(source.Data))
		sa := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, saKey, sa)).To(Succeed())
		Expect(sa.ImagePullSecrets).To(ConsistOf(corev1.LocalObjectReference{Name: workspacePullSecretName}))
		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())

		renewed := []byte(`{"auths":{"registry.example.com":{"username":"loco-pull","password":"second"}}}`)
		source.Data = map[string][]byte{corev1.DockerConfigJsonKey: renewed}
		Expect(k8sClient.Update(ctx, source)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, copyKey, copied)).To(Succeed())
		Expect(copied.Data).To(HaveKeyWithValue(corev1.DockerConfigJsonKey, renewed))

		Expect(k8sClient.Delete(ctx, source)).To(Succeed())
		result, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(registryPullSecretRequeue))
		Expect(k8sClient.Get(ctx, copyKey, copied)).To(Succeed())
		Expect(copied.Data).To(HaveKeyWithValue(corev1.DockerConfigJsonKey, renewed))

		for _, created := range []*locov1alpha1.Placement{app, sibling, elsewhere} {
			Expect(k8sClient.Delete(ctx, created)).To(Succeed())
			createdReq := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(created)}
			_, err = r.Reconcile(ctx, createdReq)
			Expect(err).NotTo(HaveOccurred())
		}
	})

	It("adds the app name label to a deployment created without it and keeps its selector", func() {
		app := isolationTestPlacement("ws-name-label", "name-label")
		app.Spec.ServiceSpec.Routing = nil
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())

		previous := desiredDeployment(
			app,
			testEnvironmentNamespace(app),
			envSecretMount{},
			testTelemetry(),
			testMinReadySeconds,
			testDrainSeconds,
		)
		delete(previous.Spec.Template.Labels, labelAppKubernetesName)
		Expect(k8sClient.Apply(ctx, previous, managed.ApplyOptions()...)).To(Succeed())

		r := &PlacementReconciler{
			Client:    k8sClient,
			APIReader: k8sClient,
			Scheme:    k8sClient.Scheme(),
			Telemetry: testTelemetry(),
			Gateway:   testGateway,

			MinReadySeconds: testMinReadySeconds,
			DrainSeconds:    testDrainSeconds,
		}
		appKey := client.ObjectKeyFromObject(app)
		req := reconcile.Request{NamespacedName: appKey}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		dep := &appsv1.Deployment{}
		depKey := client.ObjectKey{
			Namespace: testEnvironmentNamespace(app),
			Name:      testAppName(app),
		}
		Expect(k8sClient.Get(ctx, depKey, dep)).To(Succeed())
		Expect(
			dep.Spec.Selector.MatchLabels,
		).To(Equal(map[string]string{labelApp: testAppName(app)}))
		Expect(
			dep.Spec.Template.Labels,
		).To(HaveKeyWithValue(labelAppKubernetesName, testAppName(app)))

		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
	})

	It("lets a system variable win over a plain env entry of the same name", func() {
		app := isolationTestPlacement("ws-system-env", "system-env")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.Deployment.Env = map[string]string{envRegion: "user-value", "A": "1"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())

		r := &PlacementReconciler{
			Gateway: testGateway,

			Client:        k8sClient,
			APIReader:     k8sClient,
			Scheme:        k8sClient.Scheme(),
			LocoNamespace: testNamespace,
			Telemetry:     testTelemetry(),
		}
		appKey := client.ObjectKeyFromObject(app)
		req := reconcile.Request{NamespacedName: appKey}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		dep := &appsv1.Deployment{}
		depKey := client.ObjectKey{
			Namespace: testEnvironmentNamespace(app),
			Name:      testAppName(app),
		}
		Expect(k8sClient.Get(ctx, depKey, dep)).To(Succeed())
		var regions []corev1.EnvVar
		for _, envVar := range dep.Spec.Template.Spec.Containers[0].Env {
			if envVar.Name == envRegion {
				regions = append(regions, envVar)
			}
		}
		Expect(regions).To(ConsistOf(corev1.EnvVar{Name: envRegion, Value: app.Spec.Region}))
		Expect(dep.Spec.Template.Spec.Containers[0].Env).To(ContainElement(corev1.EnvVar{Name: "A", Value: "1"}))

		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
	})

	It("marks an invalid spec failed and still lets it be deleted", func() {
		app := &locov1alpha1.Placement{
			Name:       "invalid",
			Namespace:  testNamespace,
			Finalizers: []string{locov1alpha1.FinalizerAppResourcesCleanup},
			Spec: locov1alpha1.PlacementSpec{
				PlacementID: convergePlacementID, Type: testAppType, Region: testRegion, ResourceID: "invalid",
				Disk: testDisk, WorkspaceID: "ws", EnvironmentID: "env-invalid"},
		}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())

		r := &PlacementReconciler{
			Client:    k8sClient,
			APIReader: k8sClient,
			Scheme:    k8sClient.Scheme(),
			Telemetry: testTelemetry(),
			Gateway:   testGateway,
		}
		appKey := client.ObjectKeyFromObject(app)
		req := reconcile.Request{NamespacedName: appKey}

		_, err := r.Reconcile(ctx, req)
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, reconcile.TerminalError(nil))).To(BeTrue())
		Expect(k8sClient.Get(ctx, appKey, app)).To(Succeed())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemConfigError))

		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(ctx, appKey, app)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})
	It("retains the workspace namespace after the last Placement is deleted", func() {
		cases := map[string]map[string]string{
			"ws-ns-unmanaged": nil,
			"ws-ns-managed":   managed.Labels(),
		}
		for workspaceID, labels := range cases {
			app := &locov1alpha1.Placement{
				Name:       "ns-guard-" + workspaceID,
				Namespace:  testWorkspaceNamespacePrefix + workspaceID,
				Finalizers: []string{locov1alpha1.FinalizerAppResourcesCleanup},
				Spec: locov1alpha1.PlacementSpec{
					PlacementID: convergePlacementID,
					Disk:        testDisk,
					Type:        testAppType, Region: testRegion, ResourceID: workspaceID, WorkspaceID: workspaceID,
					EnvironmentID: workspaceID,
				},
			}
			Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
			Expect(k8sClient.Create(ctx, app)).To(Succeed())
			nsKey := client.ObjectKey{Name: testEnvironmentNamespace(app)}
			namespace := &corev1.Namespace{}
			Expect(k8sClient.Get(ctx, nsKey, namespace)).To(Succeed())
			namespace.Labels = labels
			Expect(k8sClient.Update(ctx, namespace)).To(Succeed())

			r := &PlacementReconciler{
				Client:    k8sClient,
				APIReader: k8sClient,
				Scheme:    k8sClient.Scheme(),
				Telemetry: testTelemetry(),
				Gateway:   testGateway,
			}
			appKey := client.ObjectKeyFromObject(app)
			Expect(k8sClient.Delete(ctx, app)).To(Succeed())
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: appKey})
			Expect(err).NotTo(HaveOccurred())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, appKey, app))).To(BeTrue())

			ns := &corev1.Namespace{}
			Expect(k8sClient.Get(ctx, nsKey, ns)).To(Succeed())
			Expect(ns.DeletionTimestamp).To(BeNil())
		}
	})
	It("refuses a status patch built from a stale copy", func() {
		app := isolationTestPlacement("ws-stale-status", "stale-status")
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		stale := app.DeepCopy()
		rolledOut := metav1.NewTime(time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC))
		app.Status.Rollout = &locov1alpha1.RolloutStatus{
			Available: true,
			Replicas: []locov1alpha1.ReplicaStatus{
				{UID: "serving", State: locov1alpha1.ReplicaServing, StateSince: &rolledOut},
			},
		}
		Expect(k8sClient.Status().Update(ctx, app)).To(Succeed())

		r := &PlacementReconciler{Client: k8sClient}
		restamped := stale.DeepCopy()
		restamped.Status.Rollout = &locov1alpha1.RolloutStatus{Available: true}
		err := r.patchStatus(ctx, restamped, stale)
		Expect(apierrors.IsConflict(err)).To(BeTrue(), "patching status from a stale copy returned %v", err)

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), app)).To(Succeed())
		Expect(app.Status.Rollout.Replicas[0].StateSince.Time).To(BeTemporally("==", rolledOut.Time))
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
	})
	It("rejects a Placement without the values the controller requires", func() {
		valid := isolationTestPlacement("ws-required", "required-valid")
		Expect(ensureTestNamespace(ctx, k8sClient, valid)).To(Succeed())
		Expect(k8sClient.Create(ctx, valid)).To(Succeed())
		Expect(k8sClient.Delete(ctx, valid)).To(Succeed())

		missing := map[string]func(*locov1alpha1.ServiceSpec){
			"resources":       func(spec *locov1alpha1.ServiceSpec) { spec.Resources = nil },
			"cpu":             func(spec *locov1alpha1.ServiceSpec) { spec.Resources.CPU = "" },
			"memory":          func(spec *locov1alpha1.ServiceSpec) { spec.Resources.Memory = "" },
			"min replicas":    func(spec *locov1alpha1.ServiceSpec) { spec.Resources.Replicas.Min = 0 },
			"max replicas":    func(spec *locov1alpha1.ServiceSpec) { spec.Resources.Replicas.Max = 0 },
			"port":            func(spec *locov1alpha1.ServiceSpec) { spec.Deployment.Port = new(int32(0)) },
			"path prefix":     func(spec *locov1alpha1.ServiceSpec) { spec.Routing.PathPrefix = "" },
			"idle timeout":    func(spec *locov1alpha1.ServiceSpec) { spec.Routing.IdleTimeout = 0 },
			"health interval": func(spec *locov1alpha1.ServiceSpec) { spec.Deployment.HealthCheck.Interval = 0 },
		}
		for name, unset := range missing {
			app := isolationTestPlacement("ws-required", "required-missing")
			app.Spec.ServiceSpec.Deployment.HealthCheck = &locov1alpha1.HealthCheckSpec{
				Path: "/health", Interval: 5, Timeout: 2, FailThreshold: 3,
			}
			unset(app.Spec.ServiceSpec)
			err := k8sClient.Create(ctx, app)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "creating a Placement without %s returned %v", name, err)
		}
	})
})
