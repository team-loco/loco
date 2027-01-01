package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const stopWorkspace = "ws-stop"

func appDeployment(app *locov1alpha1.Placement) *appsv1.Deployment {
	dep := &appsv1.Deployment{}
	key := client.ObjectKey{Namespace: testEnvironmentNamespace(app), Name: testAppName(app)}
	Expect(k8sClient.Get(ctx, key, dep)).To(Succeed())
	return dep
}

// createReplicaSet stands in for the Deployment controller, which envtest does not run, with a
// ReplicaSet the controller recorded at the revision. Its template differs from the Deployment's, as
// an earlier revision's would, so the controller leaves the recorded revision alone.
func createReplicaSet(app *locov1alpha1.Placement, name, revision string, replicas int32) *appsv1.ReplicaSet {
	GinkgoHelper()
	dep := appDeployment(app)
	template := *dep.Spec.Template.DeepCopy()
	if template.Annotations == nil {
		template.Annotations = map[string]string{}
	}
	template.Annotations["test.loco.io/revision"] = revision
	set := &appsv1.ReplicaSet{
		Name:      name,
		Namespace: dep.Namespace,
		Labels:    template.Labels,
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(dep, appsv1.SchemeGroupVersion.WithKind("Deployment")),
		},
		Annotations: map[string]string{
			annotationDeploymentRevision:      revision,
			locov1alpha1.KeyPlacementRevision: revision,
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: new(replicas),
			Selector: dep.Spec.Selector,
			Template: template,
		},
	}
	Expect(k8sClient.Create(ctx, set)).To(Succeed())
	return set
}

func replicaSetReplicas(set *appsv1.ReplicaSet) int32 {
	current := &appsv1.ReplicaSet{}
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(set), current)).To(Succeed())
	return ptr.Deref(current.Spec.Replicas, 0)
}

func setRestarted(pod *corev1.Pod, restarts int32) {
	pod.Status.Phase = corev1.PodRunning
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:         pod.Spec.Containers[0].Name,
		Image:        pod.Spec.Containers[0].Image,
		RestartCount: restarts,
		State:        corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			Reason: "Error", ExitCode: 1, FinishedAt: metav1.Now(),
		}},
	}}
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
}

// restartTo restarts the pod's container once per reconcile until it has restarted restarts times.
func restartTo(r *PlacementReconciler, app *locov1alpha1.Placement, pod *corev1.Pod, restarts int32) {
	GinkgoHelper()
	for count := int32(1); count <= restarts; count++ {
		setRestarted(pod, count)
		reconcileStuckApp(r, app)
	}
}

// stalePlacements serves the Placement as a lagging informer cache would: the copy it holds.
type stalePlacements struct {
	client.Client
	app *locov1alpha1.Placement
}

func (c stalePlacements) Get(
	ctx context.Context,
	key client.ObjectKey,
	obj client.Object,
	opts ...client.GetOption,
) error {
	if app, ok := obj.(*locov1alpha1.Placement); ok && key == client.ObjectKeyFromObject(c.app) {
		c.app.DeepCopyInto(app)
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// hiddenAutoscalers serves reads as a cache that has not seen any HPA yet.
type hiddenAutoscalers struct{ client.Client }

func (c hiddenAutoscalers) Get(
	ctx context.Context,
	key client.ObjectKey,
	obj client.Object,
	opts ...client.GetOption,
) error {
	if _, ok := obj.(*autoscalingv2.HorizontalPodAutoscaler); ok {
		return apierrors.NewNotFound(autoscalingv2.Resource("horizontalpodautoscalers"), key.Name)
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

var _ = Describe("Placement whose replica used up its restart budget", func() {
	var r *PlacementReconciler

	BeforeEach(func() {
		r = &PlacementReconciler{
			Gateway: testGateway,

			Client:        k8sClient,
			APIReader:     k8sClient,
			Scheme:        k8sClient.Scheme(),
			LocoNamespace: testNamespace,
			Telemetry:     testTelemetry(),
			HealthyAfter:  testHealthyAfter,
		}
	})

	It("reports the next revision once its secrets arrive, without the stop", func() {
		app := isolationTestPlacement(stopWorkspace, "stop-next-revision")
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		pod := createReplica(app, "next-revision-replica")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts+1)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		stopped := app.Status.DeepCopy()

		app.Annotations[locov1alpha1.KeyPlacementRevision] = "3"
		app.Spec.DeploymentID = "019a6f3e-8c2b-7d41-9e5f-0000000000aa"
		app.Spec.ServiceSpec.Deployment.EnvSecretRef = &locov1alpha1.EnvSecretRef{
			Name: "env-next-revision", Revision: 3,
		}
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status).To(Equal(*stopped))

		Expect(k8sClient.Create(ctx, &corev1.Secret{
			Name: "env-next-revision", Namespace: testNamespace,
			Labels: map[string]string{
				locov1alpha1.KeyPlacementID: app.Spec.PlacementID, locov1alpha1.KeyPlacementRevision: "3",
			},
			Data: map[string][]byte{"VALUE": []byte("x")},
		})).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.ObservedPlacementRevision).To(Equal(int64(3)))
		Expect(app.Status.ObservedDeploymentID).To(Equal(app.Spec.DeploymentID))
		Expect(app.Status.Rollout.Stopped).To(BeNil())
		Expect(app.Status.Rollout.Problem).To(BeNil())
	})

	It("empties the new revision and keeps the previous one serving during a rollout", func() {
		app := isolationTestPlacement(stopWorkspace, "stop-rollout")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.Resources.Replicas = locov1alpha1.ReplicasSpec{Min: 2, Max: 2}
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		previous := createReplicaSet(app, "stop-rollout-previous", "1", 2)
		current := createReplicaSet(app, "stop-rollout-current", "2", 1)

		pod := createReplica(app, "stop-rollout-replica")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts)
		Expect(app.Status.Rollout.Stopped).To(BeNil())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemRestarting))
		Expect(replicaSetReplicas(current)).To(Equal(int32(1)))

		setRestarted(pod, testRestartPolicy.MaxRestarts+1)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.PlacementRevision).To(Equal(int64(2)))
		Expect(app.Status.Rollout.Stopped.Replica).To(Equal(pod.Name))
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemRestartsExhausted))
		Expect(app.Status.Rollout.Available).To(BeFalse())
		dep := appDeployment(app)
		Expect(dep.Spec.Paused).To(BeTrue())
		Expect(*dep.Spec.Replicas).To(Equal(int32(2)))
		Expect(replicaSetReplicas(current)).To(BeZero())
		Expect(replicaSetReplicas(previous)).To(Equal(int32(2)))

		By("emptying the stopped revision again on every reconcile")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(current), current)).To(Succeed())
		current.Spec.Replicas = new(int32(1))
		Expect(k8sClient.Update(ctx, current)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(replicaSetReplicas(current)).To(BeZero())
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
	})

	It("deletes the autoscaler of a revision it stops before the cache has seen the autoscaler", func() {
		app := isolationTestPlacement(stopWorkspace, "stop-autoscaled")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.Resources.Scalers = locov1alpha1.ScalersSpec{Enabled: true, CPUTarget: 70}
		app.Spec.ServiceSpec.Resources.Replicas = locov1alpha1.ReplicasSpec{Min: 1, Max: 3}
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "1"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		key := client.ObjectKey{Namespace: testEnvironmentNamespace(app), Name: testAppName(app)}
		Expect(k8sClient.Get(ctx, key, &autoscalingv2.HorizontalPodAutoscaler{})).To(Succeed())

		r.Client = hiddenAutoscalers{k8sClient}
		pod := createReplica(app, "stop-autoscaled-replica")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts+1)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		dep := appDeployment(app)
		Expect(dep.Spec.Paused).To(BeTrue())
		Expect(*dep.Spec.Replicas).To(BeZero())
		err := k8sClient.Get(ctx, key, &autoscalingv2.HorizontalPodAutoscaler{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the autoscaler survived the stop: %v", err)
	})

	It("stops the revision on its first exit under never and on the one past the budget under on-failure", func() {
		for _, tt := range []struct {
			name   string
			policy locov1alpha1.RestartPolicySpec
			allows int32
		}{
			{"stop-never", locov1alpha1.RestartPolicySpec{Mode: locov1alpha1.RestartNever}, 0},
			{"stop-on-failure", locov1alpha1.RestartPolicySpec{Mode: locov1alpha1.RestartOnFailure, MaxRestarts: 3}, 3},
		} {
			app := isolationTestPlacement(stopWorkspace, tt.name)
			app.Spec.ServiceSpec.Routing = nil
			app.Spec.ServiceSpec.RestartPolicy = tt.policy
			app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
			Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
			Expect(k8sClient.Create(ctx, app)).To(Succeed())
			reconcileStuckApp(r, app)
			previous := createReplicaSet(app, tt.name+"-previous", "1", 1)
			pod := createReplica(app, tt.name+"-replica")
			restartTo(r, app, pod, tt.allows)
			Expect(app.Status.Rollout.Stopped).To(BeNil(), tt.name)

			setRestarted(pod, tt.allows+1)
			reconcileStuckApp(r, app)
			Expect(app.Status.Rollout.Stopped).NotTo(BeNil(), tt.name)
			Expect(app.Status.Rollout.Stopped.Reason).To(Equal(locov1alpha1.ProblemRestartsExhausted))
			Expect(app.Status.Rollout.Stopped.Restarts).To(Equal(tt.allows + 1))
			Expect(replicaSetReplicas(previous)).To(Equal(int32(1)))
		}
	})

	It("keeps the stop when a reconcile starts from a cached Placement older than the stop", func() {
		app := isolationTestPlacement(stopWorkspace, "stop-stale")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.Resources.Replicas = locov1alpha1.ReplicasSpec{Min: 2, Max: 2}
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		createReplicaSet(app, "stop-stale-previous", "1", 2)
		current := createReplicaSet(app, "stop-stale-current", "2", 1)
		pod := createReplica(app, "stop-stale-replica")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts)
		stale := app.DeepCopy()
		setRestarted(pod, testRestartPolicy.MaxRestarts+1)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(appDeployment(app).Spec.Paused).To(BeTrue())

		By("reconciling once the stopped revision's pod is gone, from a cache that predates the stop")
		Expect(k8sClient.Delete(ctx, pod)).To(Succeed())
		lagging := &PlacementReconciler{
			Gateway: testGateway,

			Client:        stalePlacements{Client: k8sClient, app: stale},
			APIReader:     k8sClient,
			Scheme:        k8sClient.Scheme(),
			LocoNamespace: testNamespace,
			Telemetry:     testTelemetry(),
			HealthyAfter:  testHealthyAfter,
		}
		_, err := lagging.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)})
		Expect(err).NotTo(HaveOccurred())
		Expect(appDeployment(app).Spec.Paused).To(BeTrue())
		Expect(replicaSetReplicas(current)).To(BeZero())
	})

	It("brings the previous revision back when a new one fails after its rollout finished", func() {
		app := isolationTestPlacement(stopWorkspace, "stop-late")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.Resources.Replicas = locov1alpha1.ReplicasSpec{Min: 2, Max: 2}
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		previous := createReplicaSet(app, "stop-late-previous", "1", 0)
		current := createReplicaSet(app, "stop-late-current", "2", 2)
		app.Status.Rollout.ProvenRevision = 1
		Expect(k8sClient.Status().Update(ctx, app)).To(Succeed())

		pod := createReplica(app, "stop-late-replica")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts+1)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.Rollout).To(BeTrue())
		dep := appDeployment(app)
		Expect(dep.Spec.Paused).To(BeTrue())
		Expect(*dep.Spec.Replicas).To(Equal(int32(2)))
		Expect(replicaSetReplicas(current)).To(BeZero())
		Expect(replicaSetReplicas(previous)).To(Equal(int32(2)))
	})

	It("brings back a proven ReplicaSet that a later revision with its template took over", func() {
		app := isolationTestPlacement(stopWorkspace, "stop-taken-over")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.Resources.Replicas = locov1alpha1.ReplicasSpec{Min: 2, Max: 2}
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		proven, _ := templateReplicaSet(app, "proven")
		reconcileStuckApp(r, app)
		app.Status.Rollout.ProvenRevision = 2
		Expect(k8sClient.Status().Update(ctx, app)).To(Succeed())

		app.Annotations[locov1alpha1.KeyPlacementRevision] = "3"
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.ProvenRevision).To(Equal(int64(3)))

		app.Annotations[locov1alpha1.KeyPlacementRevision] = "4"
		app.Spec.ServiceSpec.Deployment.Image = "registry.example.com/app:v4"
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		current := createReplicaSet(app, "stop-taken-over-current", "4", 2)
		Expect(r.scale(ctx, []appsv1.ReplicaSet{*proven}, 0)).To(Succeed())
		pod := createReplica(app, "stop-taken-over-replica")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts+1)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.Rollout).To(BeTrue())
		Expect(replicaSetReplicas(current)).To(BeZero())
		Expect(replicaSetReplicas(proven)).To(Equal(int32(2)))
	})

	It("never brings back an earlier revision that did not prove itself", func() {
		app := isolationTestPlacement(stopWorkspace, "stop-unproven")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.Resources.Replicas = locov1alpha1.ReplicasSpec{Min: 2, Max: 2}
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		previous := createReplicaSet(app, "stop-unproven-previous", "1", 0)
		current := createReplicaSet(app, "stop-unproven-current", "2", 2)

		pod := createReplica(app, "stop-unproven-replica")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts+1)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.Rollout).To(BeFalse())
		Expect(*appDeployment(app).Spec.Replicas).To(BeZero())
		Expect(replicaSetReplicas(current)).To(BeZero())
		Expect(replicaSetReplicas(previous)).To(BeZero())
	})

	It("keeps a healthy first deployment running when a replica uses up its restarts", func() {
		app := isolationTestPlacement(stopWorkspace, "stop-first")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.Resources.Replicas = locov1alpha1.ReplicasSpec{Min: 2, Max: 2}
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		current := createReplicaSet(app, "stop-first-current", "2", 2)
		app.Status.Rollout.DeployedRevision = 2
		Expect(k8sClient.Status().Update(ctx, app)).To(Succeed())

		pod := createReplica(app, "stop-first-replica")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts+2)
		Expect(app.Status.Rollout.Stopped).To(BeNil())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemRestartsExhausted))
		dep := appDeployment(app)
		Expect(dep.Spec.Paused).To(BeFalse())
		Expect(*dep.Spec.Replicas).To(Equal(int32(2)))
		Expect(replicaSetReplicas(current)).To(Equal(int32(2)))
	})

	It("keeps a deployed revision running when a replica uses up its restarts", func() {
		app := isolationTestPlacement(stopWorkspace, "stop-steady")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.Resources.Replicas = locov1alpha1.ReplicasSpec{Min: 2, Max: 2}
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		current := createReplicaSet(app, "stop-steady-current", "2", 2)
		app.Status.Rollout.DeployedRevision = 2
		app.Status.Rollout.ProvenRevision = 2
		Expect(k8sClient.Status().Update(ctx, app)).To(Succeed())

		pod := createReplica(app, "stop-steady-replica")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts+3)
		Expect(app.Status.Rollout.Stopped).To(BeNil())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemRestartsExhausted))
		Expect(app.Status.Rollout.Problem.Replica).To(Equal(pod.Name))
		dep := appDeployment(app)
		Expect(dep.Spec.Paused).To(BeFalse())
		Expect(*dep.Spec.Replicas).To(Equal(int32(2)))
		Expect(replicaSetReplicas(current)).To(Equal(int32(2)))

		By("stopping the next placement revision when it uses up its restarts while it rolls out")
		app.Annotations[locov1alpha1.KeyPlacementRevision] = "3"
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		next := createReplicaSet(app, "stop-steady-next", "3", 1)
		again := createReplica(app, "stop-steady-again")
		restartTo(r, app, again, testRestartPolicy.MaxRestarts+1)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.PlacementRevision).To(Equal(int64(3)))
		Expect(app.Status.Rollout.Stopped.Rollout).To(BeTrue())
		Expect(replicaSetReplicas(next)).To(BeZero())
		Expect(replicaSetReplicas(current)).To(Equal(int32(2)))
	})
})

var _ = Describe("Falling back to a version that mounts a volume", func() {
	// failing is a service without a volume at a revision that is about to use up its restarts. The ReplicaSet
	// of revision 1, which mounted a volume and proved itself, is at 0 replicas.
	type failing struct {
		r     *PlacementReconciler
		app   *locov1alpha1.Placement
		first *appsv1.ReplicaSet
	}
	start := func(name string, mounted bool) *failing {
		GinkgoHelper()
		f := &failing{r: volumeReconciler(), app: volumeApp(name)}
		if !mounted {
			f.app.Spec.ServiceSpec.Volume = nil
		}
		Expect(k8sClient.Create(ctx, f.app)).To(Succeed())
		reconcileStuckApp(f.r, f.app)
		f.first = createReplicaSet(f.app, name+"-first", "1", 0)
		return f
	}
	deploy := func(f *failing, revision string, replicas int32) *appsv1.ReplicaSet {
		GinkgoHelper()
		f.app.Spec.ServiceSpec.Volume = nil
		f.app.Spec.DeploymentID = f.app.Name + "-" + revision
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = revision
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		reconcileStuckApp(f.r, f.app)
		return createReplicaSet(f.app, f.first.Name+"-"+revision, revision, replicas)
	}
	fail := func(f *failing, deployed int64) {
		GinkgoHelper()
		f.app.Status.Rollout.ProvenRevision, f.app.Status.Rollout.DeployedRevision = 1, deployed
		Expect(k8sClient.Status().Update(ctx, f.app)).To(Succeed())
		restartTo(f.r, f.app, createReplica(f.app, f.first.Name+"-replica"), testRestartPolicy.MaxRestarts+1)
	}

	It("leaves it stopped and the failing version running once that version was deployed", func() {
		f := start("fallback-released", true)
		second := deploy(f, "2", 1)
		fail(f, 2)
		Expect(f.app.Status.Rollout.Stopped).To(BeNil())
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemRestartsExhausted))
		Expect(replicaSetReplicas(f.first)).To(BeZero(), "the volume may belong to another service")
		Expect(replicaSetReplicas(second)).To(Equal(int32(1)))
		Expect(appDeployment(f.app).Spec.Paused).To(BeFalse())
	})

	It("starts it again when the failing version was never healthy", func() {
		f := start("fallback-held", true)
		second := deploy(f, "2", 1)
		fail(f, 1)
		Expect(f.app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(f.app.Status.Rollout.Stopped.Rollout).To(BeTrue())
		Expect(replicaSetReplicas(f.first)).To(Equal(int32(1)))
		Expect(replicaSetReplicas(second)).To(BeZero())
	})

	It("starts the version deployed after it", func() {
		f := start("fallback-between", true)
		second := deploy(f, "2", 0)
		third := deploy(f, "3", 1)
		fail(f, 2)
		Expect(f.app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(f.app.Status.Rollout.Stopped.Rollout).To(BeTrue())
		Expect(replicaSetReplicas(f.first)).To(BeZero(), "the volume may belong to another service")
		Expect(replicaSetReplicas(second)).To(Equal(int32(1)))
		Expect(replicaSetReplicas(third)).To(BeZero())
	})

	It("starts a proven version without a volume again", func() {
		f := start("fallback-plain", false)
		second := deploy(f, "2", 1)
		fail(f, 2)
		Expect(f.app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(replicaSetReplicas(f.first)).To(Equal(int32(1)))
		Expect(replicaSetReplicas(second)).To(BeZero())
	})
})
