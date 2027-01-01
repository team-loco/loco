package controller

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testVolumeSize  = "1Gi"
	testGrownSize   = "2Gi"
	testVolumeUser  = int64(999)
	testVolumePath  = "/var/lib/postgresql"
	testProvisioner = "test.loco.io/disks"
)

type volumeFixture struct {
	app *locov1alpha1.Placement
	r   *PlacementReconciler
}

// createStorageClass makes a class named for the test, which stays out of other tests' way.
func createStorageClass(
	name string,
	binding storagev1.VolumeBindingMode,
	reclaim corev1.PersistentVolumeReclaimPolicy,
	expands bool,
) {
	GinkgoHelper()
	class := &storagev1.StorageClass{
		Name: name, Provisioner: testProvisioner,
		VolumeBindingMode: &binding, ReclaimPolicy: &reclaim, AllowVolumeExpansion: &expands,
	}
	Expect(k8sClient.Create(ctx, class)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, class))).To(Succeed()) })
}

// newVolumeFixture is a volume Placement on a cluster whose volumes come from the class called name.
func newVolumeFixture(name string) *volumeFixture {
	GinkgoHelper()
	placementID := "p-volume-" + name
	app := &locov1alpha1.Placement{
		Name: "resource-volume-" + name, Namespace: testWorkspaceNamespacePrefix + "env-volume-" + name,
		Annotations: map[string]string{
			locov1alpha1.KeyPlacementID: placementID, locov1alpha1.KeyPlacementRevision: "1",
		},
		Spec: locov1alpha1.PlacementSpec{
			PlacementID: placementID, Type: locov1alpha1.ResourceTypeVolume, Region: testRegion,
			ResourceID: "disk-" + name, Slug: name, OrganizationID: testOrganizationID, WorkspaceID: "ws-volume",
			EnvironmentID: "env-volume-" + name, EnvironmentName: testEnvironmentName, DeploymentID: "d-" + name,
			VolumeSpec: &locov1alpha1.VolumeSpec{Size: testVolumeSize},
		},
	}
	Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
	Expect(k8sClient.Create(ctx, app)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, app))).To(Succeed()) })
	r := volumeReconciler()
	r.VolumeStorageClass = name
	return &volumeFixture{app: app, r: r}
}

func volumeReconciler() *PlacementReconciler {
	return &PlacementReconciler{
		LocoNamespace: testNamespace, Client: k8sClient, APIReader: k8sClient, Scheme: k8sClient.Scheme(),
		Gateway: testGateway, Telemetry: testTelemetry(), Clock: clock.RealClock{},
		HealthyAfter: testHealthyAfter, DrainSeconds: 5,
	}
}

func (f *volumeFixture) reconcile() ctrl.Result {
	GinkgoHelper()
	result, err := f.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.app)})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app)).To(Succeed())
	return result
}

func (f *volumeFixture) key() client.ObjectKey {
	return client.ObjectKey{Namespace: f.app.Namespace, Name: locov1alpha1.VolumeClaimName(f.app.Spec.ResourceID)}
}

func (f *volumeFixture) claim() *corev1.PersistentVolumeClaim {
	GinkgoHelper()
	claim := &corev1.PersistentVolumeClaim{}
	Expect(k8sClient.Get(ctx, f.key(), claim)).To(Succeed())
	return claim
}

// bind stands in for the storage driver: the claim has a disk of the size.
func (f *volumeFixture) bind(size string) {
	GinkgoHelper()
	claim := f.claim()
	if claim.Spec.VolumeName == "" {
		claim.Spec.VolumeName = "disk-of-" + claim.Name
		Expect(k8sClient.Update(ctx, claim)).To(Succeed())
	}
	claim.Status.Phase = corev1.ClaimBound
	claim.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)}
	Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
}

// removeClaim deletes the claim as Kubernetes does once no replica uses it.
func (f *volumeFixture) removeClaim() {
	GinkgoHelper()
	claim := f.claim()
	claim.Finalizers = nil
	Expect(k8sClient.Update(ctx, claim)).To(Succeed())
	Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, claim))).To(Succeed())
	Expect(apierrors.IsNotFound(k8sClient.Get(ctx, f.key(), claim))).To(BeTrue())
}

// grow asks for testGrownSize in the placement's second revision.
func (f *volumeFixture) grow() {
	GinkgoHelper()
	f.app.Spec.VolumeSpec.Size = testGrownSize
	f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
	Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
}

// recordFailure stands in for the storage driver's sidecars, which report a failure as an event on the claim.
func (f *volumeFixture) recordFailure(reason, message string) {
	GinkgoHelper()
	claim := f.claim()
	Expect(k8sClient.Create(ctx, &eventsv1.Event{
		Name: claim.Name + "-" + strings.ToLower(reason), Namespace: claim.Namespace, EventTime: metav1.NowMicro(),
		Regarding: corev1.ObjectReference{
			Kind: claimKind, Namespace: claim.Namespace, Name: claim.Name, UID: claim.UID,
		},
		Reason: reason, Note: message, Type: corev1.EventTypeWarning,
		Action: "Provision", ReportingController: testProvisioner, ReportingInstance: testProvisioner,
	})).To(Succeed())
}

func (f *volumeFixture) expectReady(ready bool) {
	GinkgoHelper()
	want := int32(0)
	if ready {
		want = 1
	}
	Expect(f.app.Status.Rollout).NotTo(BeNil())
	Expect(f.app.Status.Rollout.Available).To(Equal(ready))
	Expect(f.app.Status.Rollout.DesiredReplicas).To(BeEquivalentTo(1))
	Expect(f.app.Status.ReadyReplicas).To(Equal(want))
}

func (f *volumeFixture) expectProblem(detail string) {
	GinkgoHelper()
	Expect(f.app.Status.Rollout.Problem).NotTo(BeNil())
	Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemVolumeNotReady))
	Expect(f.app.Status.Rollout.Problem.Detail).To(ContainSubstring(detail))
}

var _ = Describe("Volume placements", func() {
	const waits, immediate = storagev1.VolumeBindingWaitForFirstConsumer, storagev1.VolumeBindingImmediate
	const deletes = corev1.PersistentVolumeReclaimDelete

	It("makes one claim the Placement owns and is ready before a replica mounts it", func() {
		createStorageClass("waits", waits, deletes, true)
		f := newVolumeFixture("waits")
		Expect(f.reconcile().RequeueAfter).To(BeZero(), "an idle volume must not poll")
		f.expectReady(true)
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(1))
		Expect(f.app.Status.Rollout.Problem).To(BeNil())

		claim := f.claim()
		Expect(claim.Spec.AccessModes).To(ConsistOf(corev1.ReadWriteOncePod))
		Expect(*claim.Spec.StorageClassName).To(Equal("waits"))
		Expect(claim.Spec.Resources.Requests.Storage().String()).To(Equal(testVolumeSize))
		Expect(claim.OwnerReferences).To(HaveLen(1))
		Expect(claim.OwnerReferences[0].UID).To(Equal(f.app.UID))
	})

	It("waits for the disk of a class that makes it at once", func() {
		createStorageClass("immediate", immediate, deletes, true)
		f := newVolumeFixture("immediate")
		Expect(f.reconcile().RequeueAfter).NotTo(BeZero())
		f.expectReady(false)
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
		f.bind(testVolumeSize)
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(1))
	})

	It("says the region has no room when the disk does not fit", func() {
		createStorageClass("full", waits, deletes, true)
		f := newVolumeFixture("full")
		f.reconcile()
		f.recordFailure(
			reasonProvisioningFailed,
			"rpc error: code = ResourceExhausted desc = not enough free space in volume group vg0",
		)
		f.reconcile()
		f.expectReady(false)
		f.expectProblem("no node in this region has room for a 1Gi disk")
		Expect(f.app.Status.Rollout.Problem.Detail).NotTo(ContainSubstring("vg0"))
	})

	It("says the region's storage is not set up without a class that deletes its disks", func() {
		createStorageClass("keeps", waits, corev1.PersistentVolumeReclaimRetain, true)
		f := newVolumeFixture("keeps")
		for class, detail := range map[string]string{
			"keeps": "needs reclaimPolicy Delete and has Retain", "absent": "which the cluster does not have", "": "is empty",
		} {
			f.r.VolumeStorageClass = class
			f.reconcile()
			f.expectReady(false)
			f.expectProblem(detail)
			err := k8sClient.Get(ctx, f.key(), &corev1.PersistentVolumeClaim{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "a claim was made from class %q", class)
		}
	})

	It("grows a disk that stays usable and refuses to shrink it", func() {
		createStorageClass("grows", waits, deletes, true)
		f := newVolumeFixture("grows")
		f.reconcile()
		f.bind(testVolumeSize)
		f.reconcile()

		f.grow()
		f.reconcile()
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))
		f.expectReady(true)
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(1), "the disk has not grown yet")

		claim := f.claim()
		claim.Status.AllocatedResourceStatuses = map[corev1.ResourceName]corev1.ClaimResourceStatus{
			corev1.ResourceStorage: corev1.PersistentVolumeClaimControllerResizeInfeasible,
		}
		Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
		f.reconcile()
		f.expectReady(true)
		f.expectProblem("could not grow the disk to 2Gi")

		f.bind(testGrownSize)
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(2))

		f.app.Spec.VolumeSpec.Size = testVolumeSize
		Expect(k8sClient.Update(ctx, f.app)).To(MatchError(ContainSubstring("can only grow")))
	})

	It("keeps a disk usable when the cluster cannot grow it", func() {
		createStorageClass("fixed", waits, deletes, false)
		f := newVolumeFixture("fixed")
		f.reconcile()
		f.bind(testVolumeSize)
		f.reconcile()
		f.grow()
		f.reconcile()
		f.expectReady(true)
		f.expectProblem("could not grow the disk to 2Gi")
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(1))
	})

	It("says a full node cannot grow the disk, and grows it once the node has room", func() {
		createStorageClass("full", waits, deletes, true)
		f := newVolumeFixture("full")
		f.reconcile()
		f.bind(testVolumeSize)
		f.reconcile()
		f.grow()
		f.reconcile()
		f.recordFailure(reasonResizeFailed, "rpc error: code = ResourceExhausted desc = volume group is full")

		Expect(f.reconcile().RequeueAfter).To(BeNumerically(">", 0), "no watch reports the next failure")
		f.expectReady(true)
		f.expectProblem("has no room to grow it to 2Gi")
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(1))
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize), "the request stays")

		f.bind(testGrownSize)
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(2))
	})

	It("replaces a claim that has no disk yet to change its size", func() {
		createStorageClass("unused", waits, deletes, true)
		f := newVolumeFixture("unused")
		f.reconcile()
		f.grow()
		f.reconcile()
		Expect(f.claim().DeletionTimestamp).NotTo(BeNil())
		f.removeClaim()
		f.reconcile()
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))
		f.expectReady(true)
	})

	It("reports a lost disk and does not start an empty one in its place", func() {
		createStorageClass("lost", waits, deletes, true)
		f := newVolumeFixture("lost")
		f.reconcile()
		f.bind(testVolumeSize)
		f.reconcile()
		f.removeClaim()
		f.reconcile()
		f.expectReady(false)
		f.expectProblem("gone from the cluster with its data")
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, f.key(), &corev1.PersistentVolumeClaim{}))).To(BeTrue())
	})
})

// volumeApp is a service that mounts a volume, at revision 1.
func volumeApp(name string) *locov1alpha1.Placement {
	GinkgoHelper()
	app := isolationTestPlacement("ws-"+name, name)
	app.Spec.ServiceSpec.Routing = nil
	app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "1"}
	app.Spec.ServiceSpec.Volume = &locov1alpha1.VolumeMount{
		VolumeID: "disk", Path: testVolumePath, User: new(testVolumeUser),
	}
	Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
	return app
}

func expectVolumeMounted(pod *corev1.PodSpec) {
	GinkgoHelper()
	Expect(pod.Volumes).To(HaveLen(1))
	Expect(pod.Volumes[0].PersistentVolumeClaim.ClaimName).To(Equal(locov1alpha1.VolumeClaimName("disk")))
	mounts := pod.Containers[0].VolumeMounts
	Expect(mounts).To(HaveLen(1))
	Expect(mounts[0].MountPath).To(Equal(testVolumePath))
	Expect(mounts[0].SubPath).To(Equal("data"))
	security := pod.SecurityContext
	for _, id := range []*int64{security.RunAsUser, security.RunAsGroup, security.FSGroup} {
		Expect(id).To(HaveValue(Equal(testVolumeUser)))
	}
	Expect(security.FSGroupChangePolicy).To(HaveValue(Equal(corev1.FSGroupChangeOnRootMismatch)))
	Expect(security.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))
	Expect(pod.HostUsers).To(HaveValue(BeFalse()))
	Expect(pod.Containers[0].SecurityContext.AllowPrivilegeEscalation).To(HaveValue(BeFalse()))
	Expect(pod.Containers[0].SecurityContext.Capabilities.Drop).To(ConsistOf(corev1.Capability("ALL")))
}

var _ = Describe("Workloads with a volume", func() {
	It("stops the old replica first and mounts the volume as its user", func() {
		r := volumeReconciler()
		app := volumeApp("mounts")
		mount := app.Spec.ServiceSpec.Volume
		app.Spec.ServiceSpec.Volume = nil
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(appDeployment(app).Spec.Strategy.Type).To(Equal(appsv1.RollingUpdateDeploymentStrategyType))

		app.Spec.ServiceSpec.Volume = mount
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		dep := appDeployment(app)
		Expect(dep.Spec.Strategy).To(Equal(appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}))
		Expect(dep.Spec.Replicas).To(HaveValue(BeEquivalentTo(1)))
		Expect(dep.Spec.Template.Spec.Containers[0].Lifecycle).To(BeNil())
		Expect(dep.Spec.Template.Spec.TerminationGracePeriodSeconds).
			To(HaveValue(BeEquivalentTo(corev1.DefaultTerminationGracePeriodSeconds)), "the process gets all of it")
		expectVolumeMounted(&dep.Spec.Template.Spec)
	})

	It("leaves nothing serving after a failed version and says so", func() {
		r := volumeReconciler()
		app := volumeApp("fails")
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		serveReplica(app, "fails-first")
		setRolloutCounts(app, 1, 1)
		reconcileStuckApp(r, app)
		previous := createReplicaSet(app, "fails-previous", "1", 0)
		app.Status.Rollout.DeployedRevision, app.Status.Rollout.ProvenRevision = 1, 1
		Expect(k8sClient.Status().Update(ctx, app)).To(Succeed())

		app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		app.Spec.DeploymentID = "d-fails-2"
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		current := createReplicaSet(app, "fails-current", "2", 1)
		pod := createReplica(app, "fails-second")
		restartTo(r, app, pod, testRestartPolicy.MaxRestarts+1)

		rollout := app.Status.Rollout
		Expect(rollout.Stopped).NotTo(BeNil())
		Expect(rollout.Stopped.Rollout).To(BeFalse())
		Expect(rollout.Available).To(BeFalse())
		Expect(rollout.Problem.Detail).To(ContainSubstring("nothing is serving"))
		Expect(replicaSetReplicas(current)).To(BeZero())
		Expect(
			replicaSetReplicas(previous),
		).To(BeZero(), "the previous version started on data the failed one may have changed")
		Expect(appDeployment(app).Spec.Replicas).To(HaveValue(BeZero()))

		reconcileStuckApp(r, app)
		Expect(app.Status.Rollout.Problem.Detail).To(ContainSubstring("nothing is serving"))
	})

	It("mounts the volume into a job's runs", func() {
		f := newJobFixture("volume", "*/5 * * * *")
		f.app.Spec.JobSpec.Volume = &locov1alpha1.VolumeMount{
			VolumeID: "disk", Path: testVolumePath, User: new(testVolumeUser),
		}
		job, err := f.r.desiredRunJob(
			f.app,
			locov1alpha1.JobRunRef{JobName: "volume-run", RunID: "run"},
			envSecretMount{},
		)
		Expect(err).NotTo(HaveOccurred())
		expectVolumeMounted(&job.Spec.Template.Spec)
	})
})
