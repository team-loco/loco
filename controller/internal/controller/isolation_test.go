package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/team-loco/loco/controller/internal/isolation"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func isolationTestPlacement(workspaceID, resourceID string) *locov1alpha1.Placement {
	return &locov1alpha1.Placement{
		Name: locov1alpha1.PlacementName(
			resourceID,
		),
		Namespace: testWorkspaceNamespacePrefix + "env-" + workspaceID,
		UID:       "isolation-uid-" + types.UID(resourceID),
		Spec: locov1alpha1.PlacementSpec{
			PlacementID:    testPlacementID,
			Disk:           testDisk,
			Type:           testAppType,
			OrganizationID: testOrganizationID,
			ResourceID:     resourceID,
			Slug:           resourceID,
			WorkspaceID:    workspaceID,
			EnvironmentID:  "env-" + workspaceID,
			Region:         testRegion,
			ServiceSpec: &locov1alpha1.ServiceSpec{
				Deployment: &locov1alpha1.ServiceDeploymentSpec{
					Platform: testPlatform,
					Image:    testImage,
					Port:     new(int32(8000)),
				},
				Resources: &locov1alpha1.ResourcesSpec{
					CPU:      testCPU,
					Memory:   "64Mi",
					Replicas: locov1alpha1.ReplicasSpec{Min: 1, Max: 1},
				},
				Routing:              testRouting(),
				RestartPolicy:        testRestartPolicy,
				DeployTimeoutSeconds: testDeployTimeout,
			},
		},
	}
}

func policyResourceVersions(namespace string) map[string]string {
	list := &networkingv1.NetworkPolicyList{}
	Expect(k8sClient.List(ctx, list, client.InNamespace(namespace))).To(Succeed())
	versions := make(map[string]string, len(list.Items))
	for _, policy := range list.Items {
		versions[policy.Name] = policy.ResourceVersion
	}
	return versions
}

func getPolicy(namespace, name string) *networkingv1.NetworkPolicy {
	policy := &networkingv1.NetworkPolicy{}
	key := client.ObjectKey{Namespace: namespace, Name: name}
	Expect(k8sClient.Get(ctx, key, policy)).To(Succeed())
	return policy
}

var _ = Describe("Environment isolation", func() {
	var reconciler *PlacementReconciler

	BeforeEach(func() {
		reconciler = &PlacementReconciler{
			Gateway: testGateway,

			Client:        k8sClient,
			APIReader:     k8sClient,
			Scheme:        scheme.Scheme,
			LocoNamespace: testLocoNamespace,
			Telemetry:     testTelemetry(),
		}
	})

	It("labels the workspace namespace with ownership and restricted pod security", func() {
		app := isolationTestPlacement("ws-labels", "labels")
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())

		ns := &corev1.Namespace{}
		key := client.ObjectKey{Name: testEnvironmentNamespace(app)}
		Expect(k8sClient.Get(ctx, key, ns)).To(Succeed())
		Expect(ns.Labels).To(HaveKeyWithValue("pod-security.kubernetes.io/enforce", "restricted"))
		Expect(ns.Labels).To(HaveKeyWithValue("pod-security.kubernetes.io/audit", "restricted"))
		Expect(ns.Labels).To(HaveKeyWithValue("pod-security.kubernetes.io/warn", "restricted"))
		Expect(ns.Labels).To(HaveKeyWithValue(locolabels.LabelLocoApp, "true"))
		Expect(ns.Labels).To(HaveKeyWithValue(locolabels.LabelOrganizationID, testOrganizationID))
		Expect(ns.Labels).To(HaveKeyWithValue(locolabels.LabelWorkspaceID, "ws-labels"))
		Expect(ns.Labels).To(HaveKeyWithValue(locolabels.LabelEnvironmentID, "env-ws-labels"))
		Expect(ns.Labels).NotTo(HaveKey(locolabels.LabelResourceID))
	})

	It("keeps labels it does not own on an existing namespace", func() {
		app := isolationTestPlacement("ws-existing", "existing")
		existing := &corev1.Namespace{
			Name:   testEnvironmentNamespace(app),
			Labels: map[string]string{"unrelated": "kept"}}
		Expect(k8sClient.Create(ctx, existing)).To(Succeed())
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())

		ns := &corev1.Namespace{}
		key := client.ObjectKey{Name: testEnvironmentNamespace(app)}
		Expect(k8sClient.Get(ctx, key, ns)).To(Succeed())
		Expect(ns.Labels).To(HaveKeyWithValue("pod-security.kubernetes.io/enforce", "restricted"))
		Expect(ns.Labels).To(HaveKeyWithValue("unrelated", "kept"))
	})

	It("deletes the workspace access policy an older controller left", func() {
		app := isolationTestPlacement("ws-legacy", "legacy")
		namespace := testEnvironmentNamespace(app)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		legacy := &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: policyWorkspaceAccess, Namespace: namespace, Labels: workspaceObjectLabels(app)},
		}
		Expect(k8sClient.Create(ctx, legacy)).To(Succeed())
		// Deleting the legacy policy before its replacement exists would cut traffic within
		// the environment until the replacement is created.
		replaced := false
		watching, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		reconciler.Client = interceptor.NewClient(watching, interceptor.Funcs{Delete: func(
			ctx context.Context, underlying client.WithWatch, obj client.Object, opts ...client.DeleteOption,
		) error {
			if obj.GetName() == policyWorkspaceAccess {
				key := client.ObjectKey{Namespace: namespace, Name: policyEnvironmentAccess}
				replaced = k8sClient.Get(ctx, key, &networkingv1.NetworkPolicy{}) == nil
			}
			return underlying.Delete(ctx, obj, opts...)
		}})

		Expect(reconciler.ensureEnvironmentNetworkPolicies(ctx, app)).To(Succeed())
		Eventually(policyResourceVersions).WithArguments(namespace).ShouldNot(HaveKey(policyWorkspaceAccess))
		Expect(policyResourceVersions(namespace)).To(HaveKey(policyEnvironmentAccess))
		Expect(replaced).To(BeTrue(), "allow-workspace was deleted before allow-environment existed")
	})

	It("creates the environment policies once for every app in the environment", func() {
		first := isolationTestPlacement("ws-policies", "policies-first")
		second := isolationTestPlacement("ws-policies", "policies-second")
		namespace := testEnvironmentNamespace(first)
		Expect(ensureTestNamespace(ctx, k8sClient, first)).To(Succeed())
		Expect(reconciler.ensureEnvironmentNetworkPolicies(ctx, first)).To(Succeed())

		versions := policyResourceVersions(namespace)
		Expect(versions).To(HaveLen(6))
		Expect(versions).To(HaveKey(isolation.PolicyDefaultDeny))
		Expect(versions).To(HaveKey(policyEnvironmentAccess))
		Expect(versions).To(HaveKey(isolation.PolicyDNSEgress))
		Expect(versions).To(HaveKey(policyTelemetryEgress))
		Expect(versions).To(HaveKey(policyGatewayEgress))
		Expect(versions).To(HaveKey(isolation.PolicyInternetEgress))

		Expect(reconciler.ensureEnvironmentNetworkPolicies(ctx, second)).To(Succeed())
		Expect(reconciler.ensureEnvironmentNetworkPolicies(ctx, first)).To(Succeed())
		Expect(policyResourceVersions(namespace)).To(Equal(versions))

		dns := getPolicy(namespace, isolation.PolicyDNSEgress)
		Expect(dns.Spec.Egress).To(HaveLen(1))
		Expect(dns.Spec.Egress[0].To).To(BeEmpty())
		Expect(dns.Spec.Egress[0].Ports).To(HaveLen(2))
		Expect(dns.Spec.Egress[0].Ports[0].Port.IntValue()).To(Equal(53))

		access := getPolicy(namespace, policyEnvironmentAccess)
		Expect(access.Spec.PodSelector.MatchLabels).To(BeEmpty())
		Expect(access.Spec.Ingress).To(HaveLen(1))
		Expect(access.Spec.Ingress[0].Ports).To(BeEmpty())
		Expect(
			access.Spec.Ingress[0].From[0].NamespaceSelector.MatchLabels,
		).To(HaveKeyWithValue(locolabels.LabelEnvironmentID, first.Spec.EnvironmentID))
		Expect(access.Spec.Ingress[0].From[0].NamespaceSelector.MatchLabels).NotTo(HaveKey(locolabels.LabelWorkspaceID))
		Expect(access.Spec.Ingress[0].From[0].PodSelector).NotTo(BeNil())
		Expect(access.Spec.Ingress[0].From).To(HaveLen(1))
		Expect(access.Spec.Ingress[0].From[0].PodSelector.MatchLabels).To(BeEmpty())
		Expect(access.Spec.Egress).To(HaveLen(1))
		Expect(access.Spec.Egress[0].Ports).To(BeEmpty())
		Expect(access.Spec.Egress[0].To).To(HaveLen(1))
		Expect(
			access.Spec.Egress[0].To[0].NamespaceSelector.MatchLabels,
		).To(HaveKeyWithValue(locolabels.LabelEnvironmentID, first.Spec.EnvironmentID))
		Expect(access.Spec.Egress[0].To[0].NamespaceSelector.MatchLabels).NotTo(HaveKey(locolabels.LabelWorkspaceID))
		Expect(access.Spec.Egress[0].To[0].PodSelector).NotTo(BeNil())
		Expect(access.Spec.Egress[0].To[0].PodSelector.MatchLabels).To(BeEmpty())

		telemetry := getPolicy(namespace, policyTelemetryEgress)
		telemetryNamespace := telemetry.Spec.Egress[0].To[0].NamespaceSelector.MatchLabels
		Expect(telemetryNamespace).To(HaveKeyWithValue(labelNamespaceName, testTelemetryNamespace))
		telemetryPods := telemetry.Spec.Egress[0].To[0].PodSelector.MatchLabels
		Expect(telemetryPods).To(Equal(map[string]string{labelAppKubernetesName: testCollectorService}))
		telemetryPorts := make([]int32, 0, len(telemetry.Spec.Egress[0].Ports))
		for _, port := range telemetry.Spec.Egress[0].Ports {
			telemetryPorts = append(telemetryPorts, port.Port.IntVal)
		}
		Expect(telemetryPorts).To(ConsistOf(testCollectorGRPCPort, testCollectorHTTPPort))

		internet := getPolicy(namespace, isolation.PolicyInternetEgress)
		Expect(internet.Spec.Egress[0].To[0].IPBlock.Except).To(ContainElement("169.254.0.0/16"))
	})

	It("gives a routed app its own gateway policy and removes it when routing is disabled", func() {
		app := isolationTestPlacement("ws-gateway", "gateway")
		namespace := testEnvironmentNamespace(app)
		policyName := getGatewayPolicyName(app)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(reconciler.ensureGatewayIngressPolicy(ctx, app)).To(Succeed())

		policy := getPolicy(namespace, policyName)
		Expect(
			policy.Spec.PodSelector.MatchLabels,
		).To(Equal(map[string]string{labelApp: testAppName(app)}))
		Expect(*policy.Spec.Ingress[0].Ports[0].Port).To(Equal(intstr.FromString("http")))
		gatewayPods := policy.Spec.Ingress[0].From[0].PodSelector.MatchLabels
		Expect(gatewayPods).To(HaveKeyWithValue(labelGatewayName, testGateway))
		gatewayNamespace := policy.Spec.Ingress[0].From[0].NamespaceSelector.MatchLabels
		Expect(gatewayNamespace).To(HaveKeyWithValue(labelNamespaceName, testLocoNamespace))

		app.Spec.ServiceSpec.Routing = nil
		Expect(reconciler.ensureGatewayIngressPolicy(ctx, app)).To(Succeed())
		key := client.ObjectKey{Namespace: namespace, Name: policyName}
		err := k8sClient.Get(ctx, key, &networkingv1.NetworkPolicy{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("runs the app without a service account token under restricted pod security", func() {
		app := isolationTestPlacement("ws-pods", "pods")
		namespace := testEnvironmentNamespace(app)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(reconciler.ensureServiceAccount(ctx, app)).To(Succeed())
		_, err := reconciler.ensureDeployment(ctx, app, envSecretMount{})
		Expect(err).NotTo(HaveOccurred())

		sa := &corev1.ServiceAccount{}
		appKey := client.ObjectKey{Namespace: namespace, Name: testAppName(app)}
		Expect(k8sClient.Get(ctx, appKey, sa)).To(Succeed())
		Expect(sa.AutomountServiceAccountToken).To(HaveValue(BeFalse()))

		deployment := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, appKey, deployment)).To(Succeed())
		Expect(deployment.Spec.Template.Spec.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(deployment.Spec.Template.Spec.HostUsers).To(HaveValue(BeFalse()))

		templateSpec := deployment.Spec.Template.Spec.DeepCopy()
		admitted := &corev1.Pod{
			Name: "from-template", Namespace: namespace,
			Spec: *templateSpec,
		}
		Expect(k8sClient.Create(ctx, admitted)).To(Succeed())

		hostRoot := admitted.DeepCopy()
		hostRoot.ObjectMeta = metav1.ObjectMeta{Name: "host-root", Namespace: namespace}
		hostRoot.Spec.HostUsers = new(true)
		hostRoot.Spec.SecurityContext.RunAsUser = new(int64(0))
		err = k8sClient.Create(ctx, hostRoot)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`violates PodSecurity "restricted:latest"`))

		rejected := admitted.DeepCopy()
		rejected.ObjectMeta = metav1.ObjectMeta{Name: "without-security-context", Namespace: namespace}
		rejected.Spec.SecurityContext = nil
		rejected.Spec.Containers[0].SecurityContext = nil
		err = k8sClient.Create(ctx, rejected)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`violates PodSecurity "restricted:latest"`))
	})

})
