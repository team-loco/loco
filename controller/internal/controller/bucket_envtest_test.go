package controller

import (
	"time"

	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	testingclock "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"

	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testBucketHost         = "uploads-x7k2.onloco.app"
	testBucketStorageClass = "fast-ssd"
)

var bucketStart = time.Date(2027, time.January, 4, 10, 0, 0, 0, time.UTC)

type bucketFixture struct {
	app   *locov1alpha1.Placement
	r     *PlacementReconciler
	fake  *fakeRustFS
	clock *testingclock.FakePassiveClock
}

func newBucketFixture(name string) *bucketFixture {
	GinkgoHelper()
	placementID := "p-bucket-" + name
	app := &locov1alpha1.Placement{
		Name: "resource-bucket-" + name, Namespace: testWorkspaceNamespacePrefix + "env-bucket-" + name,
		Annotations: map[string]string{
			locov1alpha1.KeyPlacementID:       placementID,
			locov1alpha1.KeyPlacementRevision: "1",
		},
		Spec: locov1alpha1.PlacementSpec{
			PlacementID: placementID, Type: locov1alpha1.ResourceTypeBucket, Region: testRegion,
			ResourceID: "bucket-" + name, Slug: name, OrganizationID: testOrganizationID, WorkspaceID: "ws-bucket",
			EnvironmentID: "env-bucket-" + name, EnvironmentName: testEnvironmentName, DeploymentID: "d-" + name,
			BucketSpec: &locov1alpha1.BucketSpec{
				BucketName:  testBucketName,
				VolumeSize:  "10Gi",
				HostName:    testBucketHost,
				ExpiryRules: []locov1alpha1.BucketExpiryRule{{Prefix: "tmp/", Days: 7}},
			},
		},
	}
	app.Spec.EnvSecretRef = &locov1alpha1.EnvSecretRef{Name: "env-" + placementID, Revision: 1}
	Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
	Expect(k8sClient.Create(ctx, app)).To(Succeed())

	staged := &corev1.Secret{
		Name: "env-" + placementID, Namespace: testNamespace,
		Labels: map[string]string{
			locov1alpha1.KeyPlacementID:       placementID,
			locov1alpha1.KeyPlacementRevision: "1",
		},
		Data: map[string][]byte{
			locov1alpha1.BucketAccessKeyID:             []byte(testCurrentKey),
			locov1alpha1.BucketSecretAccessKey:         []byte("current-secret"),
			locov1alpha1.BucketPreviousAccessKeyID:     []byte("previous"),
			locov1alpha1.BucketPreviousSecretAccessKey: []byte("previous-secret"),
			locov1alpha1.BucketPreviousKeysExpireAt:    []byte(bucketStart.Add(2 * time.Minute).Format(time.RFC3339)),
		},
	}
	Expect(k8sClient.Create(ctx, staged)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, staged))).To(Succeed()) })

	config, err := ParseBucketConfig(chartBucketConfig(GinkgoT()))
	Expect(err).NotTo(HaveOccurred())
	config.StorageClassName = testBucketStorageClass
	fake, endpoint := newFakeRustFS(GinkgoT())
	clock := testingclock.NewFakePassiveClock(bucketStart)
	r := &PlacementReconciler{
		LocoNamespace: testNamespace, Client: k8sClient, APIReader: k8sClient, Scheme: k8sClient.Scheme(),
		Gateway: testGateway, Telemetry: testTelemetry(), Clock: clock, HealthyAfter: time.Minute,
		Buckets:      config,
		bucketServer: func(*locov1alpha1.Placement) string { return endpoint },
	}
	f := &bucketFixture{app: app, r: r, fake: fake, clock: clock}
	DeferCleanup(func() { f.delete() })
	return f
}

func (f *bucketFixture) reconcile() (ctrl.Result, error) {
	result, err := f.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.app)})
	if getErr := k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app); !apierrors.IsNotFound(getErr) {
		Expect(getErr).NotTo(HaveOccurred())
	}
	return result, err
}

func (f *bucketFixture) get(name string, object client.Object) {
	GinkgoHelper()
	Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.app.Namespace, Name: name}, object)).To(Succeed())
}

func (f *bucketFixture) name() string {
	return locov1alpha1.PlacementName(f.app.Spec.ResourceID)
}

// readyPod stands in for the pod the StatefulSet controller, which envtest lacks, would create.
func (f *bucketFixture) readyPod() {
	GinkgoHelper()
	set := &appsv1.StatefulSet{}
	f.get(f.name(), set)
	pod := &corev1.Pod{
		Name: f.name() + "-0", Namespace: f.app.Namespace, Labels: set.Spec.Template.Labels,
		Spec: set.Spec.Template.Spec,
	}
	pod.Spec.Volumes = nil
	pod.Spec.Containers[0].VolumeMounts = nil
	Expect(k8sClient.Create(ctx, pod)).To(Succeed())
	started := metav1.NewTime(bucketStart)
	pod.Status = corev1.PodStatus{
		Phase:     corev1.PodRunning,
		StartTime: &started,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: started},
			{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: started},
		},
		ContainerStatuses: []corev1.ContainerStatus{{
			Name: pod.Spec.Containers[0].Name, Ready: true, Image: pod.Spec.Containers[0].Image,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: started}},
		}},
	}
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
	root := &corev1.Secret{}
	f.get(bucketRootSecretName(f.app), root)
	f.fake.setRoot(string(root.Data[bucketRootAccessKey]))
}

// delete removes the Placement through its finalizer, as the controller does when the API deletes a bucket.
func (f *bucketFixture) delete() {
	GinkgoHelper()
	key := client.ObjectKeyFromObject(f.app)
	Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, f.app))).To(Succeed())
	_, err := f.reconcile()
	Expect(err).NotTo(HaveOccurred())
	Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &locov1alpha1.Placement{}))).To(BeTrue())
}

func isPlacementController(app *locov1alpha1.Placement) func(client.Object) bool {
	return func(object client.Object) bool { return metav1.IsControlledBy(object, app) }
}

var _ = Describe("Bucket placements", func() {
	It("runs one restricted RustFS server with its own volume, deleted with the bucket", func() {
		f := newBucketFixture("objects")
		result, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero(), "the pod watch reconciles once the server is ready")

		set := &appsv1.StatefulSet{}
		f.get(f.name(), set)
		Expect(set).To(Satisfy(isPlacementController(f.app)))
		Expect(*set.Spec.Replicas).To(BeEquivalentTo(1))
		retention := set.Spec.PersistentVolumeClaimRetentionPolicy
		Expect(retention.WhenDeleted).To(Equal(appsv1.DeletePersistentVolumeClaimRetentionPolicyType))
		Expect(set.Spec.VolumeClaimTemplates).To(HaveLen(1))
		claim := set.Spec.VolumeClaimTemplates[0].Spec
		Expect(claim.Resources.Requests.Storage().Equal(resource.MustParse("10Gi"))).To(BeTrue())
		Expect(claim.StorageClassName).To(HaveValue(Equal(testBucketStorageClass)))

		template := set.Spec.Template
		Expect(template.Labels).To(HaveKeyWithValue(locolabels.LabelResourceID, f.app.Spec.ResourceID))
		Expect(template.Labels).To(HaveKeyWithValue(locolabels.LabelEnvironmentID, f.app.Spec.EnvironmentID))
		Expect(template.Labels).To(HaveKeyWithValue(locolabels.LabelWorkspaceID, f.app.Spec.WorkspaceID))
		Expect(template.Labels).To(HaveKeyWithValue(locolabels.LabelOrganizationID, testOrganizationID))
		Expect(template.Labels).To(HaveKeyWithValue(locolabels.LabelResourceType, resourceTypeBucket))
		pod := template.Spec.SecurityContext
		Expect(pod.RunAsUser).To(HaveValue(BeEquivalentTo(10001)))
		Expect(pod.FSGroup).To(HaveValue(BeEquivalentTo(10001)))
		Expect(pod.RunAsNonRoot).To(HaveValue(BeTrue()))
		Expect(pod.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))
		Expect(template.Spec.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(template.Spec.Containers).To(HaveLen(1))
		server := template.Spec.Containers[0]
		Expect(server.Image).To(Equal(f.r.Buckets.image()))
		Expect(server.SecurityContext.ReadOnlyRootFilesystem).To(HaveValue(BeTrue()))
		Expect(server.SecurityContext.AllowPrivilegeEscalation).To(HaveValue(BeFalse()))
		Expect(server.SecurityContext.Capabilities.Drop).To(ConsistOf(corev1.Capability("ALL")))
		Expect(server.Resources.Limits.Memory().Equal(*f.r.Buckets.Resources.Limits.Memory())).To(BeTrue())
		Expect(server.StartupProbe.HTTPGet.Path).To(Equal(bucketReadyPath))
		Expect(server.StartupProbe.PeriodSeconds * server.StartupProbe.FailureThreshold).To(BeNumerically(">=", 300))
		Expect(server.Env).To(ContainElements(
			corev1.EnvVar{Name: "RUSTFS_OBS_ENDPOINT", Value: testTelemetry().otlpHTTPEndpoint()},
			corev1.EnvVar{Name: "RUSTFS_OBS_SERVICE_NAME", Value: f.app.Spec.Slug},
			corev1.EnvVar{Name: "RUSTFS_OBS_ENVIRONMENT", Value: testEnvironmentName},
			corev1.EnvVar{Name: "RUSTFS_OBS_LOG_DIRECTORY", Value: ""},
			corev1.EnvVar{Name: "RUSTFS_CONSOLE_ENABLE", Value: "false"},
			corev1.EnvVar{Name: "RUSTFS_OBS_LOGGER_LEVEL", Value: f.r.Buckets.LogLevel},
			corev1.EnvVar{Name: "RUSTFS_OBS_METER_INTERVAL", Value: "60"},
			corev1.EnvVar{Name: "RUSTFS_OBS_SAMPLE_RATIO", Value: "0.01"},
		))
		Expect(server.EnvFrom).To(ConsistOf(corev1.EnvFromSource{
			SecretRef: &corev1.SecretEnvSource{Name: bucketRootSecretName(f.app)},
		}))

		root := &corev1.Secret{}
		f.get(bucketRootSecretName(f.app), root)
		Expect(root).To(Satisfy(isPlacementController(f.app)))
		Expect(root.Data[bucketRootAccessKey]).To(HaveLen(20))
		Expect(root.Data[bucketRootSecretKey]).To(HaveLen(40))
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		again := &corev1.Secret{}
		f.get(bucketRootSecretName(f.app), again)
		Expect(again.Data).To(Equal(root.Data))

		service := &corev1.Service{}
		f.get(f.name(), service)
		Expect(service).To(Satisfy(isPlacementController(f.app)))
		Expect(service.Spec.Ports).To(HaveLen(1))
		Expect(service.Spec.Ports[0].Port).To(Equal(servicePort))
		Expect(service.Spec.Ports[0].TargetPort).To(Equal(intstr.FromString(applicationPortName)))
		Expect(server.Ports).To(ConsistOf(HaveField("Name", applicationPortName)))
		Expect(server.Ports[0].ContainerPort).To(Equal(bucketPort))

		policy := &networkingv1.NetworkPolicy{}
		f.get(getGatewayPolicyName(f.app), policy)
		Expect(policy).To(Satisfy(isPlacementController(f.app)))
		Expect(policy.Spec.PodSelector.MatchLabels).To(Equal(map[string]string{labelApp: f.name()}))
		Expect(policy.Spec.Ingress).To(HaveLen(1))
		inLoco := &metav1.LabelSelector{MatchLabels: map[string]string{labelNamespaceName: testNamespace}}
		Expect(policy.Spec.Ingress[0].From).To(ConsistOf(
			networkingv1.NetworkPolicyPeer{NamespaceSelector: inLoco, PodSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{labelGatewayName: testGateway, labelGatewayNamespace: testNamespace},
			}},
			networkingv1.NetworkPolicyPeer{NamespaceSelector: inLoco, PodSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{labelAppKubernetesName: controllerPodName},
			}},
		))
	})

	It("keeps a bucket's volume as created when the size or the chart's StorageClass changes", func() {
		f := newBucketFixture("volume")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())

		f.app.Spec.BucketSpec.VolumeSize = "20Gi"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		f.r.Buckets.StorageClassName = "slow-hdd"
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.app.Status.Rollout.Problem).To(BeNil())

		set := &appsv1.StatefulSet{}
		f.get(f.name(), set)
		claim := set.Spec.VolumeClaimTemplates[0].Spec
		Expect(claim.Resources.Requests.Storage().Equal(resource.MustParse("10Gi"))).To(BeTrue())
		Expect(claim.StorageClassName).To(HaveValue(Equal(testBucketStorageClass)))
	})

	It("routes the bucket's hostname over HTTPS only, untouched, with streaming timeouts", func() {
		f := newBucketFixture("route")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())

		route := &v1Gateway.HTTPRoute{}
		f.get(getRouteName(f.app), route)
		Expect(route).To(Satisfy(isPlacementController(f.app)))
		Expect(route.Spec.Hostnames).To(ConsistOf(v1Gateway.Hostname(testBucketHost)))
		Expect(route.Spec.ParentRefs).To(HaveLen(1))
		parent := route.Spec.ParentRefs[0]
		Expect(parent.Name).To(BeEquivalentTo(testGateway))
		Expect(parent.Port).To(HaveValue(Equal(gatewayHTTPSPort)))
		Expect(parent.SectionName).To(BeNil())
		Expect(route.Spec.Rules).To(HaveLen(1))
		rule := route.Spec.Rules[0]
		Expect(rule.Filters).To(BeEmpty())
		Expect(rule.BackendRefs).To(HaveLen(1))
		Expect(rule.BackendRefs[0].Name).To(BeEquivalentTo(f.name()))

		timeouts := &egv1a1.BackendTrafficPolicy{}
		f.get(getRouteName(f.app), timeouts)
		Expect(timeouts).To(Satisfy(isPlacementController(f.app)))
		Expect(timeouts.Spec.TargetRefs).To(ConsistOf(HaveField("Name", v1Gateway.ObjectName(getRouteName(f.app)))))
		http := timeouts.Spec.Timeout.HTTP
		Expect(http.RequestTimeout).To(HaveValue(BeEquivalentTo(f.r.Buckets.Route.RequestTimeout)))
		Expect(http.StreamIdleTimeout).To(HaveValue(BeEquivalentTo(f.r.Buckets.Route.StreamIdleTimeout)))
	})

	It("reports ready only once the pod is ready and the server holds the bucket's keys and rules", func() {
		f := newBucketFixture("status")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.app.Status.ReadyReplicas).To(BeZero())
		Expect(f.app.Status.Rollout.Available).To(BeFalse())
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeZero())

		f.readyPod()
		result, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(2*time.Minute), "the previous keys expire in two minutes")
		Expect(f.app.Status.ReadyReplicas).To(BeEquivalentTo(1))
		rollout := f.app.Status.Rollout
		Expect(rollout.Available).To(BeTrue())
		Expect(rollout.Healthy).To(BeTrue())
		Expect(rollout.DeployedRevision).To(BeEquivalentTo(1))
		Expect(rollout.Problem).To(BeNil())
		users, lifecycle := f.fake.state(testBucketName)
		Expect(users).To(HaveKey(testCurrentKey))
		Expect(users).To(HaveKey("previous"))
		Expect(lifecycle).To(ContainSubstring("<Prefix>tmp/</Prefix>"))

		f.clock.SetTime(bucketStart.Add(2 * time.Minute))
		result, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(bucketResync))
		users, _ = f.fake.state(testBucketName)
		Expect(users).To(HaveLen(1))
		Expect(users).To(HaveKey(testCurrentKey))

		f.fake.setFailing(true)
		result, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(bucketRetry))
		rollout = f.app.Status.Rollout
		Expect(rollout.Available).To(BeTrue(), "a converged bucket keeps serving through a failed repair")
		Expect(rollout.Healthy).To(BeTrue())
		Expect(rollout.Problem).NotTo(BeNil())
		Expect(rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemReconcileFailed))
		Expect(
			rollout.Problem.Detail,
		).To(Equal("failed to set up bucket: create bucket: rustfs answered 500 InternalError"))
	})

	It("stays unavailable when the first setup fails", func() {
		f := newBucketFixture("never")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		f.readyPod()
		f.fake.setFailing(true)
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		rollout := f.app.Status.Rollout
		Expect(rollout.Available).To(BeFalse())
		Expect(rollout.DeployedRevision).To(BeZero())
		Expect(rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemReconcileFailed))
	})
})
