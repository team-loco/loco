package controller

import (
	"context"
	"strconv"
	"strings"
	"time"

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
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testVolumeSize  = "1Gi"
	testGrownSize   = "2Gi"
	testVolumeUser  = int64(999)
	testVolumePath  = "/var/lib/postgresql"
	testProvisioner = "disks.test.loco.io"
	testTopologyKey = "test.loco.io/node"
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
func newVolumeFixture(name string, changes ...func(*locov1alpha1.Placement)) *volumeFixture {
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
	for _, change := range changes {
		change(app)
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

// placeDisk stands in for the storage driver: the claim's disk is on the node.
func (f *volumeFixture) placeDisk(node string) {
	GinkgoHelper()
	claim := f.claim()
	disk := &corev1.PersistentVolume{
		Name: claim.Spec.VolumeName,
		Spec: corev1.PersistentVolumeSpec{
			Capacity:         claim.Status.Capacity,
			AccessModes:      claim.Spec.AccessModes,
			StorageClassName: *claim.Spec.StorageClassName,
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: testProvisioner, VolumeHandle: claim.Name},
			},
			NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{
					Key: testTopologyKey, Operator: corev1.NodeSelectorOpIn, Values: []string{node},
				}}}},
			}},
		},
	}
	Expect(k8sClient.Create(ctx, disk)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, disk))).To(Succeed()) })
}

// nodeTopology is how a driver names a node in the free space it publishes, which can take more labels than
// the affinity of a disk on that node.
func nodeTopology(node string) map[string]string {
	return map[string]string{corev1.LabelHostname: node, testTopologyKey: node}
}

func createNode(name string) {
	GinkgoHelper()
	node := &corev1.Node{Name: name, Labels: nodeTopology(name)}
	Expect(k8sClient.Create(ctx, node)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, node))).To(Succeed()) })
}

// publishCapacity stands in for the storage driver's report of the class's free space on a node.
func publishCapacity(class, node, free string) *storagev1.CSIStorageCapacity {
	GinkgoHelper()
	capacity := &storagev1.CSIStorageCapacity{
		Name: class + "-" + node, Namespace: metav1.NamespaceDefault,
		StorageClassName: class, Capacity: new(resource.MustParse(free)),
		NodeTopology: &metav1.LabelSelector{MatchLabels: nodeTopology(node)},
	}
	Expect(k8sClient.Create(ctx, capacity)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, capacity))).To(Succeed()) })
	return capacity
}

// acceptGrow stands in for a driver that takes a grow to size and leaves the rest to the disk's node.
func (f *volumeFixture) acceptGrow(size string) {
	GinkgoHelper()
	claim := f.claim()
	claim.Status.AllocatedResources = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)}
	claim.Status.AllocatedResourceStatuses = map[corev1.ResourceName]corev1.ClaimResourceStatus{
		corev1.ResourceStorage: corev1.PersistentVolumeClaimNodeResizePending,
	}
	claim.Status.Conditions = []corev1.PersistentVolumeClaimCondition{{
		Type: corev1.PersistentVolumeClaimFileSystemResizePending, Status: corev1.ConditionTrue,
	}}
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
	f.resize(testGrownSize)
}

// resize places the volume again with the size.
func (f *volumeFixture) resize(size string) {
	GinkgoHelper()
	revision, ok := f.app.PlacementRevision()
	Expect(ok).To(BeTrue())
	f.app.Spec.VolumeSpec.Size = size
	f.app.Annotations[locov1alpha1.KeyPlacementRevision] = strconv.FormatInt(revision+1, 10)
	Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
}

// recordFailure stands in for the storage driver's sidecars, which report a failure as an event on the claim.
func (f *volumeFixture) recordFailure(reason, message string) {
	GinkgoHelper()
	recordClaimFailure(f.claim(), reason, message, time.Now())
}

func recordClaimFailure(claim *corev1.PersistentVolumeClaim, reason, message string, at time.Time) {
	GinkgoHelper()
	Expect(k8sClient.Create(ctx, &eventsv1.Event{
		GenerateName: strings.ToLower(reason) + "-", Namespace: claim.Namespace, EventTime: metav1.NewMicroTime(at),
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

	It("reports no size for a claim that lost its disk", func() {
		createStorageClass("loses", waits, deletes, true)
		f := newVolumeFixture("loses")
		f.reconcile()
		f.bind(testVolumeSize)
		f.reconcile()
		Expect(f.app.Status.VolumeSize).To(Equal(testVolumeSize))
		claim := f.claim()
		claim.Status.Phase = corev1.ClaimLost
		Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
		f.reconcile()
		f.expectReady(false)
		f.expectProblem("the volume's disk is gone")
		Expect(f.app.Status.VolumeSize).To(BeEmpty())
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

		f.r.Clock = clocktesting.NewFakeClock(time.Now().Add(volumeFailureAge + time.Minute))
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.Rollout.Problem).To(BeNil(), "the driver has stopped failing")
	})

	It("says the region's storage is not set up without a class that deletes its disks", func() {
		createStorageClass("keeps", waits, corev1.PersistentVolumeReclaimRetain, true)
		f := newVolumeFixture("keeps")
		for class, detail := range map[string]string{
			"keeps": "needs reclaimPolicy Delete and has Retain", "absent": "is missing from the cluster", "": "is empty",
		} {
			f.r.VolumeStorageClass = class
			f.reconcile()
			f.expectReady(false)
			f.expectProblem(detail)
			err := k8sClient.Get(ctx, f.key(), &corev1.PersistentVolumeClaim{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "a claim was made from class %q", class)
		}
	})

	It("keeps a volume that has a claim when the cluster stops offering volumes", func() {
		createStorageClass("stopped", waits, deletes, true)
		f := newVolumeFixture("stopped")
		f.reconcile()
		f.r.VolumeStorageClass = ""
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
	})

	It("grows a disk that stays usable and leaves it alone for a smaller size", func() {
		createStorageClass("grows", waits, deletes, true)
		f := newVolumeFixture("grows")
		f.reconcile()
		f.bind(testVolumeSize)
		f.reconcile()

		f.grow()
		f.reconcile()
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))
		Expect(f.app.Status.VolumeSize).To(Equal(testGrownSize))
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

		grown := f.claim()
		f.resize(testVolumeSize)
		f.reconcile()
		Expect(f.claim()).To(Equal(grown), "a smaller size changed the claim")
		Expect(f.app.Status.VolumeSize).To(Equal(testGrownSize))
		f.expectReady(true)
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
		Expect(f.app.Status.VolumeSize).To(Equal(testVolumeSize))

		f.resize(testVolumeSize)
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
	})

	It("leaves the disk alone while its node has no room to grow it, and grows it once there is", func() {
		createStorageClass("full", waits, deletes, true)
		f := newVolumeFixture("full")
		f.reconcile()
		f.bind(testVolumeSize)
		f.placeDisk("node-full")
		createNode("node-full")
		createNode("node-roomy")
		f.reconcile()
		free := publishCapacity("full", "node-full", "512Mi")
		publishCapacity("full", "node-roomy", "10Gi")
		f.grow()

		Expect(f.reconcile().RequeueAfter).To(BeNumerically(">", 0), "no watch reports the freed space")
		f.expectReady(true)
		f.expectProblem("has no room to grow it to 2Gi")
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(1))
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testVolumeSize))

		free.Capacity = new(resource.MustParse(testVolumeSize))
		Expect(k8sClient.Update(ctx, free)).To(Succeed())
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))
	})

	It("does not grow a disk whose node is gone from the cluster", func() {
		createStorageClass("gone", waits, deletes, true)
		f := newVolumeFixture("gone")
		f.reconcile()
		f.bind(testVolumeSize)
		f.placeDisk("node-gone")
		createNode("node-left")
		publishCapacity("gone", "node-left", "10Gi")
		f.grow()
		Expect(f.reconcile().RequeueAfter).To(BeNumerically(">", 0))
		f.expectProblem("the node that holds the disk is gone")
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testVolumeSize))
	})

	It("counts an accepted grow that its node has not made yet", func() {
		createStorageClass("twice", waits, deletes, true)
		f := newVolumeFixture("twice")
		f.reconcile()
		f.bind(testVolumeSize)
		f.placeDisk("node-twice")
		createNode("node-twice")
		publishCapacity("twice", "node-twice", "1536Mi")
		f.grow()
		f.reconcile()
		f.acceptGrow(testGrownSize)
		disk := &corev1.PersistentVolume{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: f.claim().Spec.VolumeName}, disk)).To(Succeed())
		disk.Spec.Capacity[corev1.ResourceStorage] = resource.MustParse(testGrownSize)
		Expect(k8sClient.Update(ctx, disk)).To(Succeed())

		f.app.Spec.VolumeSpec.Size = "3Gi"
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "3"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		f.reconcile()
		f.expectProblem("has no room to grow it to 3Gi")
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))
	})

	It("counts the space another disk on the node was promised", func() {
		createStorageClass("shared", waits, deletes, true)
		createNode("node-shared")
		publishCapacity("shared", "node-shared", "1536Mi")
		first, second := newVolumeFixture("shared"), newVolumeFixture("shared-second")
		second.r.VolumeStorageClass = "shared"
		for _, f := range []*volumeFixture{first, second} {
			f.reconcile()
			f.bind(testVolumeSize)
			f.placeDisk("node-shared")
			f.grow()
			f.reconcile()
		}
		Expect(first.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))
		second.expectProblem("has no room to grow it to 2Gi")
		Expect(second.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testVolumeSize))
	})

	It("reports a grow its node fails after the driver accepted it", func() {
		createStorageClass("node-fails", waits, deletes, true)
		f := newVolumeFixture("node-fails")
		f.reconcile()
		f.bind(testVolumeSize)
		f.reconcile()
		f.grow()
		f.reconcile()
		f.acceptGrow(testGrownSize)
		f.reconcile()
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(2), "the next replica finishes the grow")

		claim := f.claim()
		claim.Status.Conditions = append(claim.Status.Conditions, corev1.PersistentVolumeClaimCondition{
			Type: corev1.PersistentVolumeClaimNodeResizeError, Status: corev1.ConditionTrue,
			Message: "failed to expand pvc with rpc error: code = Internal desc = " +
				"Insufficient free space: 256 extents needed, but only 0 available",
		})
		Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
		f.reconcile()
		f.expectProblem("has no room to grow it to 2Gi")

		f.bind(testGrownSize)
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
	})

	It("does not take an earlier grow's pending file system for this one", func() {
		createStorageClass("leftover", waits, deletes, true)
		f := newVolumeFixture("leftover")
		f.reconcile()
		f.bind(testVolumeSize)
		f.acceptGrow(testVolumeSize)
		f.reconcile()
		f.grow()
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(1))
	})

	It("reports a grow the driver refuses for now", func() {
		createStorageClass("refuses", waits, deletes, true)
		f := newVolumeFixture("refuses")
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
	})

	It("replaces a claim that has no disk yet to change its size", func() {
		createStorageClass("unused", waits, deletes, true)
		f := newVolumeFixture("unused")
		f.reconcile()
		Expect(f.app.Status.VolumeSize).To(Equal("0"))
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
		Expect(f.app.Status.VolumeSize).To(BeEmpty())
		f.expectReady(false)
		f.expectProblem("gone from the cluster with its data")
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, f.key(), &corev1.PersistentVolumeClaim{}))).To(BeTrue())
	})
	It("makes no empty disk on a cluster that lost the volume with its Placement", func() {
		createStorageClass("rebuilt", waits, deletes, true)
		f := newVolumeFixture("rebuilt")
		f.reconcile()
		claim := f.claim()
		f.removeClaim()
		f.app.Spec.VolumeSpec.HadDisk = true
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		f.reconcile()
		Expect(f.app.Status.VolumeSize).To(BeEmpty())
		f.expectReady(false)
		f.expectProblem("gone from the cluster with its data")
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, f.key(), &corev1.PersistentVolumeClaim{}))).To(BeTrue())

		By("using a claim that the cluster's operator puts back")
		restored := &corev1.PersistentVolumeClaim{Name: claim.Name, Namespace: claim.Namespace, Labels: claim.Labels}
		restored.Spec = claim.Spec
		Expect(k8sClient.Create(ctx, restored)).To(Succeed())
		f.bind(testVolumeSize)
		f.reconcile()
		f.expectReady(true)
		Expect(f.app.Status.VolumeSize).To(Equal(testVolumeSize))
	})
	It("reports a disk lost before the controller ever saw it ready", func() {
		createStorageClass("unseen", waits, deletes, true)
		f := newVolumeFixture("unseen")
		f.reconcile()
		f.bind(testVolumeSize)
		Expect(k8sClient.Delete(ctx, f.claim())).To(Succeed())
		f.reconcile()
		f.expectProblem("gone from the cluster with its data")
		f.removeClaim()
		f.reconcile()
		f.expectProblem("gone from the cluster with its data")
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, f.key(), &corev1.PersistentVolumeClaim{}))).To(BeTrue())
	})
})

// volumeApp is a service that mounts a volume, at revision 1.

// testVolumeID is the volume that volumeApp mounts.
const testVolumeID = "disk"

func volumeApp(name string) *locov1alpha1.Placement {
	GinkgoHelper()
	app := isolationTestPlacement("ws-"+name, name)
	app.Spec.ServiceSpec.Routing = nil
	app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "1"}
	app.Spec.ServiceSpec.Volume = &locov1alpha1.VolumeMount{
		VolumeID: testVolumeID, Path: testVolumePath, User: new(testVolumeUser),
	}
	Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
	volume := &locov1alpha1.Placement{
		Name: locov1alpha1.PlacementName(testVolumeID), Namespace: app.Namespace,
		Spec: locov1alpha1.PlacementSpec{
			PlacementID:     "p-disk-" + name,
			Type:            locov1alpha1.ResourceTypeVolume,
			Region:          testRegion,
			ResourceID:      testVolumeID,
			Slug:            testVolumeID,
			OrganizationID:  testOrganizationID,
			WorkspaceID:     app.Spec.WorkspaceID,
			EnvironmentID:   app.Spec.EnvironmentID,
			EnvironmentName: testEnvironmentName,
			DeploymentID:    "d-disk-" + name,
			VolumeSpec:      &locov1alpha1.VolumeSpec{Size: testVolumeSize},
		},
	}
	Expect(k8sClient.Create(ctx, volume)).To(Succeed())
	return app
}

func expectVolumeMounted(template *corev1.PodTemplateSpec) {
	GinkgoHelper()
	Expect(template.Labels).To(HaveKeyWithValue(locolabels.LabelVolumeID, testVolumeID))
	pod := template.Spec
	Expect(pod.Volumes).To(HaveLen(1))
	Expect(pod.Volumes[0].PersistentVolumeClaim.ClaimName).To(Equal(locov1alpha1.VolumeClaimName(testVolumeID)))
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
			To(HaveValue(BeEquivalentTo(volumeShutdownSeconds)), "the process gets all of it")
		expectVolumeMounted(&dep.Spec.Template)
	})

	It("keeps the end of a failed container's log from the next deploy on", func() {
		r := volumeReconciler()
		app := volumeApp("crash-log")
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		policy := func() corev1.TerminationMessagePolicy {
			return appDeployment(app).Spec.Template.Spec.Containers[0].TerminationMessagePolicy
		}
		Expect(policy()).To(Equal(corev1.TerminationMessageFallbackToLogsOnError))
		reconcileStuckApp(r, app)
		Expect(policy()).To(Equal(corev1.TerminationMessageFallbackToLogsOnError))

		running := appDeployment(app)
		running.Spec.Template.Spec.Containers[0].TerminationMessagePolicy = corev1.TerminationMessageReadFile
		Expect(k8sClient.Update(ctx, running)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(appDeployment(app).Generation).
			To(Equal(running.Generation), "a running version without the policy restarted")

		app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		app.Spec.DeploymentID = "d-crash-log-2"
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		reconcileStuckApp(r, app)
		Expect(policy()).To(Equal(corev1.TerminationMessageFallbackToLogsOnError))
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
			VolumeID: testVolumeID, Path: testVolumePath, User: new(testVolumeUser),
		}
		job, err := f.r.desiredRunJob(
			f.app,
			locov1alpha1.JobRunRef{JobName: "volume-run", RunID: "run"},
			envSecretMount{},
		)
		Expect(err).NotTo(HaveOccurred())
		expectVolumeMounted(&job.Spec.Template)
	})
})

var _ = Describe("Volume queue", func() {
	It("reports a volume's disk as soon as its claim changes", func() {
		createStorageClass("queue", storagev1.VolumeBindingImmediate, corev1.PersistentVolumeReclaimDelete, true)
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme: k8sClient.Scheme(), Cache: CacheOptions(testNamespace, "", false),
			Controller: config.Controller{SkipNameValidation: new(true)},
			Metrics:    metricsserver.Options{BindAddress: disabledListener}, HealthProbeBindAddress: disabledListener,
		})
		Expect(err).NotTo(HaveOccurred())
		r := volumeReconciler()
		r.Client, r.APIReader, r.VolumeStorageClass = mgr.GetClient(), mgr.GetAPIReader(), "queue"
		Expect(r.SetupWithManager(mgr)).To(Succeed())
		managerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- mgr.Start(managerCtx) }()
		DeferCleanup(func() { stop(); Eventually(done, routeManagerWait).Should(Receive(BeNil())) })
		Expect(mgr.GetCache().WaitForCacheSync(managerCtx)).To(BeTrue())

		f := newVolumeFixture("queue")
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app)).To(Succeed())
			g.Expect(f.app.Status.Rollout).NotTo(BeNil())
			g.Expect(f.app.Status.Rollout.Available).To(BeFalse())
		}, routeManagerWait, routeManagerPoll).Should(Succeed())
		f.bind(testVolumeSize)
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app)).To(Succeed())
			g.Expect(f.app.Status.Rollout.Available).To(BeTrue())
		}, routeManagerWait, routeManagerPoll).Should(Succeed())
	})
})
