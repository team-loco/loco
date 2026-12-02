package controller

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const deadlineWorkspace = "ws-deadline"

func setUnschedulable(pod *corev1.Pod) {
	pod.Status.Conditions = []corev1.PodCondition{{
		Type:    corev1.PodScheduled,
		Status:  corev1.ConditionFalse,
		Reason:  corev1.PodReasonUnschedulable,
		Message: "0/1 nodes are available: insufficient memory",
	}}
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
}

// passDeadline moves the current revision's deploy deadline into the past.
func passDeadline(app *locov1alpha1.Placement) {
	GinkgoHelper()
	Expect(app.Status.Rollout.Deadline).NotTo(BeNil())
	app.Status.Rollout.Deadline.At = metav1.NewTime(time.Now().Add(-time.Second))
	Expect(k8sClient.Status().Update(ctx, app)).To(Succeed())
}

func deadlineApp(name string, replicas int32) *locov1alpha1.Placement {
	app := isolationTestPlacement(deadlineWorkspace, name)
	app.Spec.ServiceSpec.Routing = nil
	app.Spec.ServiceSpec.Resources.Replicas = locov1alpha1.ReplicasSpec{Min: replicas, Max: replicas}
	app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "2"}
	return app
}

var _ = Describe("Placement whose new revision misses its deploy timeout", func() {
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

	It("stops a config error at the deploy deadline with its detail", func() {
		app := deadlineApp("deadline-config", 1)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		pod := createReplica(app, "deadline-config-replica")
		setWaiting(pod, reasonCreateContainerConfigError, kubeletConfigMessage)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).To(BeNil())
		problem := app.Status.Rollout.Problem.Detail

		passDeadline(app)
		reconcileStuckApp(r, app)
		stopped := app.Status.Rollout.Stopped
		Expect(stopped).NotTo(BeNil())
		Expect(stopped.Reason).To(Equal(locov1alpha1.ProblemDeployTimeout))
		Expect(stopped.Detail).To(Equal("not healthy within 10 min · " + problem))
		Expect(stopped.Detail).To(ContainSubstring(kubeletConfigMessage))
		Expect(app.Status.Rollout.Problem.Detail).To(Equal(stopped.Detail))
		Expect(*appDeployment(app).Spec.Replicas).To(BeZero())
	})

	It("stops an unschedulable revision at its deadline and keeps the previous one serving", func() {
		app := deadlineApp("deadline-unschedulable", 2)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		previous := createReplicaSet(app, "deadline-unschedulable-previous", "1", 2)
		current := createReplicaSet(app, "deadline-unschedulable-current", "2", 1)
		pod := createReplica(app, "deadline-unschedulable-replica")
		setUnschedulable(pod)

		started := time.Now()
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).To(BeNil())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemUnschedulable))
		deadline := app.Status.Rollout.Deadline
		Expect(deadline).NotTo(BeNil())
		Expect(deadline.PlacementRevision).To(Equal(int64(2)))
		Expect(deadline.At.Time).To(BeTemporally("~", started.Add(testDeployTimeout*time.Second), 5*time.Second))

		By("keeping the deadline the first observation set")
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Deadline.At.Equal(&deadline.At)).To(BeTrue())
		Expect(replicaSetReplicas(current)).To(Equal(int32(1)))

		passDeadline(app)
		reconcileStuckApp(r, app)
		stopped := app.Status.Rollout.Stopped
		Expect(stopped).NotTo(BeNil())
		Expect(stopped.Reason).To(Equal(locov1alpha1.ProblemDeployTimeout))
		Expect(stopped.PlacementRevision).To(Equal(int64(2)))
		Expect(stopped.Rollout).To(BeTrue())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemDeployTimeout))
		Expect(app.Status.Rollout.Problem.Detail).To(Equal("not healthy within 10 min · " +
			"0/1 nodes are available: insufficient memory"))
		dep := appDeployment(app)
		Expect(dep.Spec.Paused).To(BeTrue())
		Expect(replicaSetReplicas(current)).To(BeZero())
		Expect(replicaSetReplicas(previous)).To(Equal(int32(2)))
	})

	It("empties a revision whose image cannot be pulled at its deadline when nothing ran before it", func() {
		app := deadlineApp("deadline-pull", 1)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		current := createReplicaSet(app, "deadline-pull-current", "2", 1)
		pod := createReplica(app, "deadline-pull-replica")
		setWaiting(pod, reasonImagePullBackOff, kubeletPullMessage)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemImagePullFailed))

		passDeadline(app)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.Reason).To(Equal(locov1alpha1.ProblemDeployTimeout))
		Expect(app.Status.Rollout.Stopped.Rollout).To(BeFalse())
		Expect(app.Status.Rollout.Problem.Detail).To(ContainSubstring(kubeletPullMessage))
		Expect(*appDeployment(app).Spec.Replicas).To(BeZero())
		Expect(replicaSetReplicas(current)).To(BeZero())
	})

	It("lets a crash loop run under always until the deadline stops it", func() {
		app := deadlineApp("deadline-always", 1)
		app.Spec.ServiceSpec.RestartPolicy = locov1alpha1.RestartPolicySpec{Mode: locov1alpha1.RestartAlways}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		previous := createReplicaSet(app, "deadline-always-previous", "1", 1)
		pod := createReplica(app, "deadline-always-replica")
		restartTo(r, app, pod, locov1alpha1.MaxRestarts+2)
		Expect(app.Status.Rollout.Stopped).To(BeNil())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemRestarting))

		passDeadline(app)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.Reason).To(Equal(locov1alpha1.ProblemDeployTimeout))
		Expect(replicaSetReplicas(previous)).To(Equal(int32(1)))
	})

	It("stops a revision that restarted within its budget as a deploy timeout", func() {
		app := deadlineApp("deadline-restarted", 1)
		app.Spec.ServiceSpec.RestartPolicy = locov1alpha1.RestartPolicySpec{
			Mode: locov1alpha1.RestartOnFailure, MaxRestarts: 2,
		}
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		createReplicaSet(app, "deadline-restarted-previous", "1", 1)
		pod := createReplica(app, "deadline-restarted-replica")
		restartTo(r, app, pod, 1)
		Expect(app.Status.Rollout.Stopped).To(BeNil())

		passDeadline(app)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.Reason).To(Equal(locov1alpha1.ProblemDeployTimeout))
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemDeployTimeout))
	})

	It("holds a revision that became healthy to no deadline", func() {
		app := deadlineApp("deadline-healthy", 1)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Deadline).NotTo(BeNil())
		serveReplica(app, "deadline-healthy-replica")
		setRolloutCounts(app, 1, 1)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Healthy).To(BeTrue())
		Expect(app.Status.Rollout.DeployedRevision).To(Equal(int64(2)))
		Expect(app.Status.Rollout.Deadline).To(BeNil())

		By("leaving a replica added later to wait for a node without stopping the revision")
		added := createReplica(app, "deadline-healthy-added")
		setUnschedulable(added)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemUnschedulable))
		Expect(app.Status.Rollout.Deadline).To(BeNil())
		Expect(app.Status.Rollout.Stopped).To(BeNil())

		By("setting a new deadline for the next placement revision")
		app.Annotations[locov1alpha1.KeyPlacementRevision] = "3"
		app.Spec.ServiceSpec.Deployment.Image = "registry.example.com/app:v3"
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Deadline).NotTo(BeNil())
		Expect(app.Status.Rollout.Deadline.PlacementRevision).To(Equal(int64(3)))
	})

	It("keeps a deployed revision healthy while the autoscaler adds a replica", func() {
		app, serving := scaledUpApp(r, "scale-up")
		Expect(app.Status.Rollout.DesiredReplicas).To(Equal(int32(2)))
		Expect(app.Status.Rollout.Available).To(BeTrue())
		Expect(app.Status.Rollout.Healthy).To(BeTrue())

		By("degrading it once the replica that served stops being ready")
		setUnready(serving)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeFalse())
		Expect(app.Status.Rollout.Healthy).To(BeFalse())

		By("staying degraded on the next observation")
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Healthy).To(BeFalse())
	})

	It("degrades a deployed revision whose serving replica goes away while the autoscaler adds one", func() {
		app, serving := scaledUpApp(r, "scale-up-gone")
		Expect(app.Status.Rollout.Healthy).To(BeTrue())

		Expect(k8sClient.Delete(ctx, serving, client.GracePeriodSeconds(0))).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeFalse())
		Expect(app.Status.Rollout.Healthy).To(BeFalse())
	})

	It("keeps a deployed revision healthy while the autoscaler removes a replica", func() {
		app, _ := scaledDownApp(r, "scale-down", 2)
		Expect(app.Status.Rollout.DesiredReplicas).To(Equal(int32(1)))
		Expect(app.Status.Rollout.Available).To(BeTrue())
		Expect(app.Status.Rollout.Healthy).To(BeTrue())

		By("staying healthy on the next observation")
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Healthy).To(BeTrue())
	})

	It("degrades a deployed revision whose kept replica stops being ready while the autoscaler removes one", func() {
		app, serving := scaledDownApp(r, "scale-down-unready", 2)
		setUnready(serving[0])
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeFalse())
		Expect(app.Status.Rollout.Healthy).To(BeFalse())
	})

	It("degrades a deployed revision whose replica stops being ready while the autoscaler lowers its count", func() {
		app, serving := servingApp(r, "scale-down-still-running", 3)
		scaleAsAutoscaler(appDeployment(app), 2)
		setUnready(serving[2])
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeFalse())
		Expect(app.Status.Rollout.Healthy).To(BeFalse())
	})

	It("degrades a deployed revision that loses a serving replica without scaling down", func() {
		app, serving := servingApp(r, "serving-gone", 2)
		Expect(k8sClient.Delete(ctx, serving[1], client.GracePeriodSeconds(0))).To(Succeed())
		setDeploymentCounts(app, 2, 1)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeFalse())
		Expect(app.Status.Rollout.Healthy).To(BeFalse())
	})

	It("reports a service healthy once its replicas are ready and deployed once they are available", func() {
		app := deadlineApp("first-deploy-ready", 1)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		serveReplica(app, "first-deploy-ready-replica")
		setRolloutCounts(app, 1, 0)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Available).To(BeTrue())
		Expect(app.Status.Rollout.Healthy).To(BeTrue())
		Expect(app.Status.Rollout.DeployedRevision).To(BeZero())
		Expect(app.Status.Rollout.Deadline).NotTo(BeNil())

		setRolloutCounts(app, 1, 1)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Healthy).To(BeTrue())
		Expect(app.Status.Rollout.DeployedRevision).To(Equal(int64(2)))
		Expect(app.Status.Rollout.Deadline).To(BeNil())
	})

	It("stops a service that crashes after its replicas became ready but before they were available", func() {
		app := deadlineApp("first-deploy-crash", 1)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		pod := serveReplica(app, "first-deploy-crash-replica")
		setRolloutCounts(app, 1, 0)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Healthy).To(BeTrue())

		setRolloutCounts(app, 0, 0)
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts+1)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.Reason).To(Equal(locov1alpha1.ProblemRestartsExhausted))
		Expect(app.Status.Rollout.Healthy).To(BeFalse())
		dep := appDeployment(app)
		Expect(dep.Spec.Paused).To(BeTrue())
		Expect(*dep.Spec.Replicas).To(BeZero())
	})
})

// serveReplica creates a ready replica of the revision.
func serveReplica(app *locov1alpha1.Placement, name string) *corev1.Pod {
	GinkgoHelper()
	pod := createReplica(app, name)
	setContainerState(pod, corev1.PodRunning, corev1.ContainerState{
		Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()},
	})
	pod.Status.ContainerStatuses[0].Ready = true
	pod.Status.Conditions = []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
		{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.Now()},
	}
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
	return pod
}

// setRolloutCounts stands in for the Deployment controller once every desired replica is updated.
func setRolloutCounts(app *locov1alpha1.Placement, ready, available int32) {
	GinkgoHelper()
	dep := appDeployment(app)
	replicas := app.Spec.ServiceSpec.Resources.Replicas.Min
	dep.Status.ObservedGeneration = dep.Generation
	dep.Status.Replicas, dep.Status.UpdatedReplicas = replicas, replicas
	dep.Status.ReadyReplicas, dep.Status.AvailableReplicas = ready, available
	Expect(k8sClient.Status().Update(ctx, dep)).To(Succeed())
}

// scaledUpApp deploys a one-replica service, then has the autoscaler add a replica that is not ready yet.
func scaledUpApp(r *PlacementReconciler, name string) (*locov1alpha1.Placement, *corev1.Pod) {
	GinkgoHelper()
	app := deadlineApp(name, 1)
	app.Spec.ServiceSpec.Resources.Replicas.Max = 3
	app.Spec.ServiceSpec.Resources.Scalers = locov1alpha1.ScalersSpec{Enabled: true, CPUTarget: 70}
	Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
	Expect(k8sClient.Create(ctx, app)).To(Succeed())
	reconcileStuckApp(r, app)
	serving := serveReplica(app, name+"-serving")
	setRolloutCounts(app, 1, 1)
	reconcileStuckApp(r, app)
	Expect(app.Status.Rollout.DeployedRevision).To(Equal(int64(2)))

	dep := appDeployment(app)
	scaleAsAutoscaler(dep, 2)
	createReplica(app, name+"-added")
	setDeploymentCounts(app, 2, 1)
	reconcileStuckApp(r, app)
	return app, serving
}

// servingApp deploys an autoscaled service that the autoscaler runs at count serving replicas.
func servingApp(r *PlacementReconciler, name string, count int32) (*locov1alpha1.Placement, []*corev1.Pod) {
	GinkgoHelper()
	app := deadlineApp(name, 1)
	app.Spec.ServiceSpec.Resources.Replicas.Max = 3
	app.Spec.ServiceSpec.Resources.Scalers = locov1alpha1.ScalersSpec{Enabled: true, CPUTarget: 70}
	Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
	Expect(k8sClient.Create(ctx, app)).To(Succeed())
	reconcileStuckApp(r, app)
	scaleAsAutoscaler(appDeployment(app), count)
	serving := make([]*corev1.Pod, 0, count)
	for i := range count {
		serving = append(serving, serveReplica(app, fmt.Sprintf("%s-%d", name, i)))
	}
	setDeploymentCounts(app, count, count)
	reconcileStuckApp(r, app)
	Expect(app.Status.Rollout.DeployedRevision).To(Equal(int64(2)))
	Expect(app.Status.Rollout.Healthy).To(BeTrue())
	return app, serving
}

// scaledDownApp runs servingApp, then has the autoscaler remove its last replica and observes it before
// the Deployment's counts catch up.
func scaledDownApp(r *PlacementReconciler, name string, count int32) (*locov1alpha1.Placement, []*corev1.Pod) {
	GinkgoHelper()
	app, serving := servingApp(r, name, count)
	scaleAsAutoscaler(appDeployment(app), count-1)
	Expect(k8sClient.Delete(ctx, serving[count-1], client.GracePeriodSeconds(0))).To(Succeed())
	reconcileStuckApp(r, app)
	return app, serving
}

// setDeploymentCounts stands in for the Deployment controller once it observes the current generation.
func setDeploymentCounts(app *locov1alpha1.Placement, replicas, ready int32) {
	GinkgoHelper()
	dep := appDeployment(app)
	dep.Status.ObservedGeneration = dep.Generation
	dep.Status.Replicas, dep.Status.UpdatedReplicas = replicas, replicas
	dep.Status.ReadyReplicas, dep.Status.AvailableReplicas = ready, ready
	Expect(k8sClient.Status().Update(ctx, dep)).To(Succeed())
}

func setUnready(pod *corev1.Pod) {
	GinkgoHelper()
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pod), pod)).To(Succeed())
	for i := range pod.Status.Conditions {
		if pod.Status.Conditions[i].Type == corev1.PodReady {
			pod.Status.Conditions[i].Status = corev1.ConditionFalse
		}
	}
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
}
