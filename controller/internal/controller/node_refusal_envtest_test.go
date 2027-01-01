package controller

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// setSandbox stands in for a kubelet that has scheduled the pod and does or does not run its sandbox.
func setSandbox(pod *corev1.Pod, running corev1.ConditionStatus, at time.Time) {
	GinkgoHelper()
	pod.Status.Conditions = []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
		{Type: corev1.PodReadyToStartContainers, Status: running, LastTransitionTime: metav1.NewTime(at)},
	}
	setWaiting(pod, reasonContainerCreating, "")
}

// refuseSandbox delivers the event the kubelet records for a sandbox it could not start, as the cache holds it.
func refuseSandbox(r *PlacementReconciler, pod *corev1.Pod, at time.Time) {
	GinkgoHelper()
	recordStartFailure(r, pod, reasonSandboxFailed, at)
}

func recordStartFailure(r *PlacementReconciler, pod *corev1.Pod, reason string, at time.Time) {
	GinkgoHelper()
	event, err := trimPodEvent(&eventsv1.Event{
		Name: pod.Name, Namespace: pod.Namespace, Reason: reason,
		Note: "Failed to create pod sandbox: rpc error: code = Unknown desc = " +
			"failed to start noop process for unshare: fork/exec /proc/self/exe: no space left on device",
		DeprecatedLastTimestamp: metav1.NewTime(at),
		Regarding: corev1.ObjectReference{
			Kind: podKind, Name: pod.Name, Namespace: pod.Namespace, UID: pod.UID,
		},
	})
	Expect(err).NotTo(HaveOccurred())
	recorded, ok := event.(*eventsv1.Event)
	Expect(ok).To(BeTrue())
	r.placementForPodEvent(ctx, recorded)
}

func startPull(r *PlacementReconciler, pod *corev1.Pod, at time.Time) {
	r.placementForPodEvent(ctx, &eventsv1.Event{
		Namespace: pod.Namespace, Reason: pullReasonPulling, DeprecatedLastTimestamp: metav1.NewTime(at),
		Regarding: corev1.ObjectReference{Kind: podKind, Name: pod.Name, UID: pod.UID},
	})
}

func replicaNamed(app *locov1alpha1.Placement, name string) locov1alpha1.ReplicaStatus {
	GinkgoHelper()
	for _, replica := range app.Status.Rollout.Replicas {
		if replica.Name == name {
			return replica
		}
	}
	Fail("no replica " + name)
	return locov1alpha1.ReplicaStatus{}
}

var _ = Describe("Replica whose node cannot start it", func() {
	var r *PlacementReconciler

	BeforeEach(func() {
		r = &PlacementReconciler{
			Gateway:       testGateway,
			Client:        k8sClient,
			APIReader:     k8sClient,
			Scheme:        k8sClient.Scheme(),
			LocoNamespace: testNamespace,
			Telemetry:     testTelemetry(),
			HealthyAfter:  testHealthyAfter,
		}
	})

	It("explains the replica and the deploy that times out", func() {
		app := deadlineApp("refused-deploy", 1)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		pod := createReplica(app, "refused-deploy-replica")
		now := time.Now()
		setSandbox(pod, corev1.ConditionFalse, now.Add(-time.Minute))
		refuseSandbox(r, pod, now)
		reconcileStuckApp(r, app)

		replica := replicaNamed(app, pod.Name)
		Expect(replica.State).To(Equal(locov1alpha1.ReplicaStarting))
		Expect(replica.Detail).To(Equal(detailNodeCannotStart))
		Expect(app.Status.Rollout.Problem).To(BeNil())
		Expect(app.Status.Rollout.Stopped).To(BeNil())

		passDeadline(app)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Stopped).NotTo(BeNil())
		Expect(app.Status.Rollout.Stopped.Reason).To(Equal(locov1alpha1.ProblemDeployTimeout))
		Expect(app.Status.Rollout.Problem.Detail).To(Equal("not healthy within 10 min: " + detailNodeCannotStart))
	})

	It("says that the volume did not reach the node", func() {
		app := deadlineApp("refused-volume", 2)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		now := time.Now()
		for name, reason := range map[string]string{
			"refused-volume-attach": reasonAttachFailed, "refused-volume-mount": reasonMountFailed,
		} {
			pod := createReplica(app, name)
			setSandbox(pod, corev1.ConditionFalse, now.Add(-time.Minute))
			recordStartFailure(r, pod, reason, now)
		}
		reconcileStuckApp(r, app)
		for _, name := range []string{"refused-volume-attach", "refused-volume-mount"} {
			Expect(replicaNamed(app, name).Detail).To(Equal(detailVolumeNotOnNode))
		}
	})

	It("reports the image pull of a replica whose sandbox started after a failure", func() {
		app := deadlineApp("refused-recovered", 1)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		pod := createReplica(app, "refused-recovered-replica")
		now := time.Now()
		setSandbox(pod, corev1.ConditionFalse, now.Add(-time.Minute))
		refuseSandbox(r, pod, now.Add(-30*time.Second))
		startPull(r, pod, now)
		reconcileStuckApp(r, app)
		Expect(replicaNamed(app, pod.Name).State).To(Equal(locov1alpha1.ReplicaPulling))
		Expect(replicaNamed(app, pod.Name).Detail).To(BeEmpty())
	})

	It("keeps a problem with its own cause when the deploy times out", func() {
		app := deadlineApp("refused-problem", 2)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		refused := createReplica(app, "refused-problem-refused")
		now := time.Now()
		setSandbox(refused, corev1.ConditionFalse, now.Add(-time.Minute))
		refuseSandbox(r, refused, now)
		misconfigured := createReplica(app, "refused-problem-config")
		setWaiting(misconfigured, reasonCreateContainerConfigError, kubeletConfigMessage)
		reconcileStuckApp(r, app)
		Expect(replicaNamed(app, refused.Name).Detail).To(Equal(detailNodeCannotStart))

		passDeadline(app)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemDeployTimeout))
		Expect(app.Status.Rollout.Problem.Detail).To(ContainSubstring(kubeletConfigMessage))
		Expect(app.Status.Rollout.Problem.Detail).NotTo(ContainSubstring(detailNodeCannotStart))
	})

	It("explains a replica added to a running service until its sandbox starts", func() {
		app := deadlineApp("refused-added", 1)
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		serveReplica(app, "refused-added-serving")
		setRolloutCounts(app, 1, 1)
		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.DeployedRevision).To(Equal(int64(2)))

		added := createReplica(app, "refused-added-replica")
		now := time.Now()
		setSandbox(added, corev1.ConditionFalse, now.Add(-time.Minute))
		refuseSandbox(r, added, now)
		reconcileStuckApp(r, app)
		Expect(replicaNamed(app, added.Name).State).To(Equal(locov1alpha1.ReplicaStarting))
		Expect(replicaNamed(app, added.Name).Detail).To(Equal(detailNodeCannotStart))
		Expect(app.Status.Rollout.Healthy).To(BeTrue())
		Expect(app.Status.Rollout.Problem).To(BeNil())
		Expect(app.Status.Rollout.Stopped).To(BeNil())

		setSandbox(added, corev1.ConditionTrue, now)
		reconcileStuckApp(r, app)
		Expect(replicaNamed(app, added.Name).Detail).To(BeEmpty())

		By("not repeating the old refusal when the sandbox is replaced")
		setSandbox(added, corev1.ConditionFalse, now.Add(time.Minute))
		reconcileStuckApp(r, app)
		Expect(replicaNamed(app, added.Name).Detail).To(BeEmpty())
	})
})
