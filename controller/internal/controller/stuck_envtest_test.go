package controller

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	stuckWorkspace       = "ws-stuck"
	kubeletConfigMessage = "failed to sync secret cache: timed out waiting for the condition"
	kubeletPullMessage   = "Back-off pulling image \"registry.example.com/app:v1\""
	kubeletCrashMessage  = "back-off 5m0s restarting failed container"
)

func reconcileStuckApp(r *PlacementReconciler, app *locov1alpha1.Placement) {
	key := client.ObjectKeyFromObject(app)
	req := reconcile.Request{NamespacedName: key}
	_, err := r.Reconcile(ctx, req)
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient.Get(ctx, key, app)).To(Succeed())
}

// createReplica creates a pod of the Placement's placement revision.
func createReplica(app *locov1alpha1.Placement, name string) *corev1.Pod {
	GinkgoHelper()
	return createReplicaAt(app, name, testImage, app.Annotations[locov1alpha1.KeyPlacementRevision])
}

// createReplicaAt creates a pod under a ReplicaSet recorded at the revision, creating that ReplicaSet
// when none exists.
func createReplicaAt(app *locov1alpha1.Placement, name, image, revision string) *corev1.Pod {
	GinkgoHelper()
	dep := appDeployment(app)
	var sets appsv1.ReplicaSetList
	Expect(k8sClient.List(ctx, &sets, client.InNamespace(dep.Namespace),
		client.MatchingLabels{labelApp: testAppName(app)})).To(Succeed())
	var owner *appsv1.ReplicaSet
	for i := range sets.Items {
		if sets.Items[i].Annotations[locov1alpha1.KeyPlacementRevision] == revision {
			owner = &sets.Items[i]
		}
	}
	if owner == nil {
		owner = createReplicaSet(app, testAppName(app)+"-"+revision, revision, 1)
	}
	template := dep.Spec.Template
	ownerRef := metav1.NewControllerRef(owner, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))
	pod := &corev1.Pod{
		Name:            name,
		Namespace:       dep.Namespace,
		Labels:          template.Labels,
		Annotations:     template.Annotations,
		OwnerReferences: []metav1.OwnerReference{*ownerRef},
		Spec:            template.Spec,
	}
	pod.Spec.Containers[0].Image = image
	Expect(k8sClient.Create(ctx, pod)).To(Succeed())
	return pod
}

func setContainerState(pod *corev1.Pod, phase corev1.PodPhase, state corev1.ContainerState) {
	container := pod.Spec.Containers[0]
	pod.Status.Phase = phase
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:  container.Name,
		Image: container.Image,
		State: state,
	}}
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
}

func setWaiting(pod *corev1.Pod, reason, message string) {
	waiting := &corev1.ContainerStateWaiting{Reason: reason, Message: message}
	state := corev1.ContainerState{Waiting: waiting}
	setContainerState(pod, corev1.PodPending, state)
}

var _ = Describe("Placement with replicas that cannot start", func() {
	var r *PlacementReconciler

	BeforeEach(func() {
		r = &PlacementReconciler{
			Gateway: testGateway,

			Client:        k8sClient,
			APIReader:     k8sClient,
			Scheme:        k8sClient.Scheme(),
			LocoNamespace: testNamespace,
			Telemetry:     testTelemetry(),
		}
	})

	It("keeps a config error retryable before the deploy deadline", func() {
		app := deadlineApp("config-recovery", 1)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		pod := createReplica(app, "config-recovery-replica")
		setWaiting(pod, reasonCreateContainerConfigError, kubeletConfigMessage)
		reconcileStuckApp(r, app)

		Expect(app.Status.Rollout.Stopped).To(BeNil())
		Expect(app.Status.Rollout.Problem).NotTo(BeNil())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemConfigError))
		Expect(app.Status.Rollout.Problem.Detail).To(ContainSubstring(kubeletConfigMessage))
		Expect(app.Status.Rollout.Deadline.At.After(time.Now())).To(BeTrue())
		Expect(*appDeployment(app).Spec.Replicas).To(Equal(int32(1)))

		setContainerState(pod, corev1.PodRunning, corev1.ContainerState{
			Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()},
		})
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).To(BeNil())
		Expect(app.Status.Rollout.Problem).To(BeNil())
	})

	It("stops invalid image names while preserving the previous version", func() {
		app := isolationTestPlacement(stuckWorkspace, "invalid-image")
		app.Spec.ServiceSpec.Routing = nil
		app.Spec.ServiceSpec.RestartPolicy = locov1alpha1.RestartPolicySpec{Mode: locov1alpha1.RestartAlways}
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		previous := createReplicaSet(app, "invalid-image-previous", "1", 1)
		stale := createReplicaAt(app, "invalid-image-stale", testImage, "1")
		setWaiting(stale, reasonInvalidImageName, "stale failure")
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).To(BeNil())
		current := createReplicaSet(app, "invalid-image-current", "2", 1)
		pod := createReplica(app, "invalid-image-replica")
		setWaiting(pod, reasonInvalidImageName, "invalid startup configuration")
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.Reason).To(Equal(locov1alpha1.ProblemImagePullFailed))
		Expect(app.Status.Rollout.Stopped.Rollout).To(BeTrue())
		Expect(appDeployment(app).Spec.Paused).To(BeTrue())
		Expect(replicaSetReplicas(current)).To(BeZero())
		Expect(replicaSetReplicas(previous)).To(Equal(int32(1)))
		Expect(k8sClient.Delete(ctx, pod)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem.Detail).To(ContainSubstring("invalid startup configuration"))
		Expect(replicaSetReplicas(current)).To(BeZero())
	})

	It("reports image pull problems for the current revision", func() {
		app := isolationTestPlacement(stuckWorkspace, "pull")
		app.Spec.ServiceSpec.Routing = nil
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)

		stale := createReplicaAt(app, "pull-stale", "registry.example.com/app:old", "1")
		setWaiting(stale, reasonCrashLoopBackOff, kubeletCrashMessage)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeFalse())

		current := createReplica(app, "pull-current")
		for _, reason := range []string{reasonErrImagePull, reasonImagePullBackOff} {
			setWaiting(current, reason, kubeletPullMessage)
			reconcileStuckApp(r, app)
			Expect(app.Status.Rollout.Available).To(BeFalse())
			Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemImagePullFailed))
		}
		setContainerState(current, corev1.PodRunning, corev1.ContainerState{
			Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()},
		})
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeFalse())
		Expect(app.Status.Rollout.Problem).To(BeNil())

	})
	It("reports another replica's startup failure while an image pull retries", func() {
		app := isolationTestPlacement(stuckWorkspace, "mixed-pull")
		app.Spec.ServiceSpec.Routing = nil
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)

		pulling := createReplica(app, "mixed-a-pulling")
		setWaiting(pulling, reasonErrImagePull, kubeletPullMessage)
		broken := createReplica(app, "mixed-z-broken")
		setWaiting(broken, reasonCreateContainerConfigError, kubeletConfigMessage)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem).NotTo(BeNil())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemConfigError))

		Expect(k8sClient.Delete(ctx, broken)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeFalse())
	})

	It("fails an unschedulable replica and resumes when scheduling succeeds", func() {
		app := isolationTestPlacement(stuckWorkspace, "schedule")
		app.Spec.ServiceSpec.Routing = nil
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		pod := createReplica(app, "schedule-current")
		pod.Status.Conditions = []corev1.PodCondition{{
			Type:    corev1.PodScheduled,
			Status:  corev1.ConditionFalse,
			Reason:  corev1.PodReasonUnschedulable,
			Message: "0/1 nodes are available: insufficient memory",
		}}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem).NotTo(BeNil())
		Expect(app.Status.Rollout.Problem.Detail).To(ContainSubstring("insufficient memory"))
		pod.Status.Conditions[0].Status = corev1.ConditionTrue
		pod.Status.Conditions[0].Reason = "Scheduled"
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeFalse())
		Expect(app.Status.Rollout.Problem).To(BeNil())
	})

	It("persists public runtime conditions and clears them on recovery", func() {
		app := isolationTestPlacement(stuckWorkspace, "runtime")
		app.Spec.ServiceSpec.Routing = nil
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		pod := createReplica(app, "runtime-current")
		for _, tc := range []struct {
			reason string
			want   locov1alpha1.ProblemReason
		}{
			{reasonCrashLoopBackOff, locov1alpha1.ProblemRestarting},
			{reasonImagePullBackOff, locov1alpha1.ProblemImagePullFailed},
		} {
			setWaiting(pod, tc.reason, "private replica diagnostics")
			reconcileStuckApp(r, app)
			Expect(app.Status.Rollout.Problem.Reason).To(Equal(tc.want))
			Expect(app.Status.Rollout.Problem.Detail).To(ContainSubstring("private replica diagnostics"))
		}
		pod.Status.ContainerStatuses[0].State = corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{Reason: reasonOOMKilled, ExitCode: 137},
		}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemOutOfMemory))

		pod.Status.ContainerStatuses = nil
		pod.Status.Conditions = []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable},
		}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemUnschedulable))

		// A running container with a completed startup and a failing readiness check.
		pod.Spec.Containers[0].ReadinessProbe = &corev1.Probe{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/runtime-health",
				Port: intstr.FromInt32(*app.Spec.ServiceSpec.Deployment.Port),
			},
		}
		// Pod probes are immutable: create another current replica with the probe.
		Expect(k8sClient.Delete(ctx, pod)).To(Succeed())
		pod.Name = "runtime-health"
		pod.ResourceVersion = ""
		pod.UID = ""
		pod.Status = corev1.PodStatus{}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		started := true
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{
			{
				Name:    pod.Spec.Containers[0].Name,
				Started: &started,
				State: corev1.ContainerState{
					Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(time.Now().Add(-time.Hour))},
				},
			},
		}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemHealthCheckFailing))
		pod.Status.ContainerStatuses[0].Ready = true
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem).To(BeNil())
	})

})
