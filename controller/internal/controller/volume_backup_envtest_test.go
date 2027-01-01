package controller

import (
	"encoding/json"
	"fmt"
	"time"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	testingclock "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/team-loco/loco/controller/internal/volumecopy"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testBackupSecret   = "volume-backups"
	testBackupBucket   = "volume-copies"
	testBackupEndpoint = "https://s3.backups.example"
	testSnapshotHandle = "handle-of-"
	testBackupNode     = "backup-node"
	// testBackupNamespace enforces Pod Security's baseline level on the copies' pods.
	testBackupNamespace = "loco-backups"
)

var backupSecretData = map[string]string{
	backupAccessKey: "access", backupSecretKey: "secret-key", backupEncryptionKey: "installation",
}

// backupFixture is a volume with a disk on a cluster that has backup storage.
type backupFixture struct {
	*volumeFixture
	clock  *testingclock.FakePassiveClock
	cached client.Client
	config VolumeBackupConfig
}

// newCachedClient reads Placements and nodes the way the controller does, from informers.
func newCachedClient() client.Client {
	GinkgoHelper()
	cached, err := cluster.New(cfg, func(o *cluster.Options) { o.Scheme = k8sClient.Scheme() })
	Expect(err).NotTo(HaveOccurred())
	Expect(indexRunningCopies(ctx, cached.GetFieldIndexer())).To(Succeed())
	go func() {
		defer GinkgoRecover()
		Expect(cached.Start(ctx)).To(Succeed())
	}()
	Expect(cached.GetCache().WaitForCacheSync(ctx)).To(BeTrue())
	return cached.GetClient()
}

func setBackupNode(ready corev1.ConditionStatus, unschedulable bool) {
	GinkgoHelper()
	node := &corev1.Node{}
	Expect(k8sClient.Get(ctx, client.ObjectKey{Name: testBackupNode}, node)).To(Succeed())
	node.Spec.Unschedulable = unschedulable
	Expect(k8sClient.Update(ctx, node)).To(Succeed())
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}}
	Expect(k8sClient.Status().Update(ctx, node)).To(Succeed())
}

func newBackupFixture(cached client.Client, name string) *backupFixture {
	GinkgoHelper()
	name = "backup-" + name
	createStorageClass(name, storagev1.VolumeBindingWaitForFirstConsumer, corev1.PersistentVolumeReclaimDelete, true)
	f := &backupFixture{
		volumeFixture: newVolumeFixture(name), cached: cached,
		// Every slot of the day has passed since the volume was created.
		clock: testingclock.NewFakePassiveClock(time.Now().Add(volumeCopyPeriod + time.Hour)),
		config: VolumeBackupConfig{
			Endpoint: testBackupEndpoint, Bucket: testBackupBucket, Region: "us-east-1", SecretName: testBackupSecret,
			SnapshotClassName: name, MaxConcurrent: 100, Image: "controller:test",
		},
	}
	class := &snapshotv1.VolumeSnapshotClass{}
	class.Name, class.Driver, class.DeletionPolicy = name, testProvisioner, snapshotv1.VolumeSnapshotContentDelete
	Expect(k8sClient.Create(ctx, class)).To(Succeed())
	DeferCleanup(func() {
		f.removeObjects()
		app := &locov1alpha1.Placement{}
		if k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), app) == nil {
			app.Finalizers = nil
			Expect(k8sClient.Update(ctx, app)).To(Succeed())
		}
		Expect(k8sClient.Delete(ctx, class)).To(Succeed())
	})
	f.reconcile()
	f.bind(testVolumeSize)
	f.placeDisk(testBackupNode)
	return f
}

// backUp runs one reconcile of a controller that has just started, so nothing it does can rest on memory.
func (f *backupFixture) backUp() ctrl.Result {
	GinkgoHelper()
	r := &VolumeBackupReconciler{
		Client: f.cached, APIReader: k8sClient, LocoNamespace: testBackupNamespace, Config: f.config, Clock: f.clock,
	}
	result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.app)})
	Expect(err).NotTo(HaveOccurred())
	err = k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app)
	Expect(client.IgnoreNotFound(err)).To(Succeed())
	return result
}

func (f *backupFixture) backups() locov1alpha1.VolumeBackupStatus {
	if f.app.Status.Backups == nil {
		return locov1alpha1.VolumeBackupStatus{}
	}
	return *f.app.Status.Backups
}

func (f *backupFixture) phase() locov1alpha1.VolumeCopyPhase {
	if running := runningCopy(f.app); running != nil {
		return running.Phase
	}
	return ""
}

// reach reconciles while the cluster does its part, until the copy is in the phase.
func (f *backupFixture) reach(phase locov1alpha1.VolumeCopyPhase) {
	GinkgoHelper()
	Eventually(func() locov1alpha1.VolumeCopyPhase {
		f.backUp()
		if f.phase() != phase {
			f.serveStorage()
		}
		return f.phase()
	}).WithTimeout(20 * time.Second).WithPolling(20 * time.Millisecond).Should(Equal(phase))
}

func (f *backupFixture) copyKey() client.ObjectKey {
	return client.ObjectKey{Namespace: testBackupNamespace, Name: volumeCopyName(f.app)}
}

// serveStorage stands in for the snapshot controller, the storage driver and the garbage collector.
func (f *backupFixture) serveStorage() {
	GinkgoHelper()
	for _, object := range f.copyObjects() {
		if k8sClient.Get(ctx, client.ObjectKeyFromObject(object), object) != nil {
			continue
		}
		if !object.GetDeletionTimestamp().IsZero() {
			object.SetFinalizers(nil)
			Expect(client.IgnoreNotFound(k8sClient.Update(ctx, object))).To(Succeed())
			continue
		}
		switch o := object.(type) {
		case *snapshotv1.VolumeSnapshot:
			f.readySnapshot(o)
		case *corev1.PersistentVolumeClaim:
			o.Status.Phase = corev1.ClaimBound
			Expect(k8sClient.Status().Update(ctx, o)).To(Succeed())
		}
	}
}

// readySnapshot gives a snapshot of a claim its content, as the snapshot controller does.
func (f *backupFixture) readySnapshot(snapshot *snapshotv1.VolumeSnapshot) {
	GinkgoHelper()
	name := ""
	if static := snapshot.Spec.Source.VolumeSnapshotContentName; static != nil {
		name = *static
	} else {
		content := &snapshotv1.VolumeSnapshotContent{}
		content.Name = "snapcontent-" + string(snapshot.UID)
		name = content.Name
		content.Spec = snapshotv1.VolumeSnapshotContentSpec{
			VolumeSnapshotRef: corev1.ObjectReference{Namespace: snapshot.Namespace, Name: snapshot.Name},
			DeletionPolicy:    snapshotv1.VolumeSnapshotContentDelete, Driver: testProvisioner,
			Source: snapshotv1.VolumeSnapshotContentSource{VolumeHandle: new("disk")},
		}
		if err := k8sClient.Create(ctx, content); !apierrors.IsAlreadyExists(err) {
			Expect(err).NotTo(HaveOccurred())
			content.Status = &snapshotv1.VolumeSnapshotContentStatus{
				SnapshotHandle: new(testSnapshotHandle + f.app.Name),
			}
			Expect(k8sClient.Status().Update(ctx, content)).To(Succeed())
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, content)).To(Succeed()) })
		}
	}
	snapshot.Status = &snapshotv1.VolumeSnapshotStatus{
		ReadyToUse: new(true), BoundVolumeSnapshotContentName: &name,
		RestoreSize: new(resource.MustParse(testGrownSize)),
	}
	Expect(k8sClient.Status().Update(ctx, snapshot)).To(Succeed())
}

func (f *backupFixture) copyObjects() []client.Object {
	r := &VolumeBackupReconciler{LocoNamespace: testBackupNamespace}
	job, claim := &batchv1.Job{}, &corev1.PersistentVolumeClaim{}
	key := f.copyKey()
	job.Namespace, job.Name = key.Namespace, key.Name
	claim.Namespace, claim.Name = key.Namespace, key.Name
	return append(r.snapshotObjects(f.app), job, claim)
}

func (f *backupFixture) leftovers() []string {
	GinkgoHelper()
	var left []string
	for _, object := range f.copyObjects() {
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(object), object)
		if apierrors.IsNotFound(err) {
			continue
		}
		Expect(err).NotTo(HaveOccurred())
		left = append(left, fmt.Sprintf("%T %s/%s", object, object.GetNamespace(), object.GetName()))
	}
	return left
}

func (f *backupFixture) removeObjects() {
	GinkgoHelper()
	for _, object := range f.copyObjects() {
		if k8sClient.Get(ctx, client.ObjectKeyFromObject(object), object) != nil {
			continue
		}
		object.SetFinalizers(nil)
		Expect(k8sClient.Update(ctx, object)).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, object))).To(Succeed())
	}
}

// finishJob stands in for the Job controller and the kubelet: the copy's container ended with the message.
func (f *backupFixture) finishJob(message string) {
	GinkgoHelper()
	job := &batchv1.Job{}
	Eventually(func() error {
		f.backUp()
		return k8sClient.Get(ctx, f.copyKey(), job)
	}).Should(Succeed())
	pod := &corev1.Pod{
		Name: job.Name, Namespace: job.Namespace, Labels: map[string]string{batchv1.JobNameLabel: job.Name},
		Spec: job.Spec.Template.Spec,
	}
	Expect(k8sClient.Create(ctx, pod)).To(Succeed())
	DeferCleanup(func() { Expect(k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0))).To(Succeed()) })
	pod.Status.Phase = corev1.PodFailed
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:  componentVolumeCopy,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: message, ExitCode: 1}},
	}}
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
	started := metav1.Now()
	job.Status.StartTime = &started
	job.Status.Failed = 1
	job.Status.Conditions = []batchv1.JobCondition{
		{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, LastTransitionTime: started},
		{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: started},
	}
	Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())
}

func jobMessage(result volumecopy.Result) string {
	GinkgoHelper()
	message, err := json.Marshal(result)
	Expect(err).NotTo(HaveOccurred())
	return string(message)
}

var _ = Describe("Volume backups", Ordered, func() {
	var cached client.Client

	BeforeAll(func() {
		cached = newCachedClient()
		namespace := &corev1.Namespace{
			Name: testBackupNamespace, Labels: map[string]string{"pod-security.kubernetes.io/enforce": "baseline"},
		}
		Expect(k8sClient.Create(ctx, namespace)).To(Succeed())
		secret := &corev1.Secret{Name: testBackupSecret, Namespace: testBackupNamespace, StringData: backupSecretData}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, secret))).To(Succeed()) })
	})

	BeforeEach(func() {
		createNode(testBackupNode)
		setBackupNode(corev1.ConditionTrue, false)
		awaitNode(cached, takesWork)
	})

	It("copies a disk, lists the copies and leaves nothing behind", func() {
		f := newBackupFixture(cached, "copied")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		Expect(runningCopy(f.app).Node).To(Equal(testBackupNode))
		Expect(controllerutil.ContainsFinalizer(f.app, locov1alpha1.FinalizerVolumeBackups)).To(BeTrue())
		started := runningCopy(f.app).StartedAt

		claim := &corev1.PersistentVolumeClaim{}
		Eventually(func() error {
			f.backUp()
			f.serveStorage()
			return k8sClient.Get(ctx, f.copyKey(), claim)
		}).Should(Succeed())
		Expect(claim.Annotations).To(HaveKeyWithValue(annotationSelectedNode, testBackupNode))
		Expect(claim.Labels).NotTo(HaveKey("app.kubernetes.io/managed-by"))
		Expect(claim.Spec.DataSource.Name).To(Equal(claim.Name))
		Expect(claim.Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize), "the snapshot's own size")
		content := &snapshotv1.VolumeSnapshotContent{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: claim.Name}, content)).To(Succeed())
		Expect(content.Spec.DeletionPolicy).To(Equal(snapshotv1.VolumeSnapshotContentRetain))
		Expect(content.Spec.Source.SnapshotHandle).To(HaveValue(Equal(testSnapshotHandle + f.app.Name)))

		f.reach(locov1alpha1.VolumeCopyUpload)
		Expect(f.leftovers()).To(HaveLen(1), "only the temporary claim outlives the snapshots")

		copies := []volumecopy.Copy{
			{ID: "older", Time: started.Add(-volumeCopyPeriod), SizeBytes: 1},
			{ID: "newest", Time: started.Time, SizeBytes: 2},
		}
		f.finishJob(jobMessage(volumecopy.Result{Copies: copies}))
		job := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, f.copyKey(), job)).To(Succeed())
		pod := job.Spec.Template.Spec
		Expect(pod.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(pod.HostUsers).To(HaveValue(BeFalse()))
		Expect(pod.Containers[0].VolumeMounts[0].ReadOnly).To(BeTrue())
		Expect(pod.Containers[0].Env).To(ContainElements(
			corev1.EnvVar{Name: volumecopy.EnvStore, Value: "s3:" + testBackupEndpoint + "/" + testBackupBucket},
			corev1.EnvVar{
				Name: volumecopy.EnvRepository, Value: f.app.Spec.EnvironmentID + "/" + f.app.Spec.ResourceID,
			},
		))
		var secrets corev1.SecretList
		Expect(k8sClient.List(ctx, &secrets, client.InNamespace(f.app.Namespace))).To(Succeed())
		Expect(secrets.Items).To(BeEmpty(), "the storage keys stay out of the customer's namespace")

		f.reach(locov1alpha1.VolumeCopyCleanup)
		f.reach("")
		Expect(f.leftovers()).To(BeEmpty())
		Expect(f.backups().Failure).To(BeNil())
		Expect(f.backups().Copies).To(HaveLen(2))
		Expect(f.backups().Copies[1].ID).To(Equal("newest"))
		Expect(f.backups().Copies[1].SizeBytes).To(BeEquivalentTo(2))

		f.clock.SetTime(f.clock.Now().Add(time.Hour))
		Expect(f.backUp().RequeueAfter).To(BeNumerically(">", volumeCopyWait), "the next copy waits for its slot")
		Expect(f.phase()).To(BeEmpty())
	})

	It("does nothing for a volume without a disk until its next slot", func() {
		f := newBackupFixture(cached, "diskless")
		claim := f.claim()
		claim.Status.Phase = corev1.ClaimPending
		Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
		Eventually(f.backUp).Should(HaveField("RequeueAfter", BeNumerically(">", volumeCopyWait)))
		Expect(f.app.Status.Backups).To(BeNil())
		Expect(f.app.Finalizers).To(BeEmpty())
	})

	DescribeTable(
		"says what a user can know when a copy cannot start, and tries again in an hour",
		func(name, reason string, breakIt func(f *backupFixture)) {
			f := newBackupFixture(cached, name)
			working := f.config
			breakIt(f)
			Eventually(func() *locov1alpha1.VolumeBackupFailure {
				f.backUp()
				return f.backups().Failure
			}).Should(HaveValue(HaveField("Reason", reason)))
			Expect(f.phase()).To(BeEmpty())
			Expect(f.leftovers()).To(BeEmpty())
			Eventually(f.backUp).Should(HaveField("RequeueAfter", BeNumerically("~", volumeCopyRetry, time.Minute)))
			f.clock.SetTime(f.clock.Now().Add(volumeCopyRetry + time.Minute))
			setBackupNode(corev1.ConditionTrue, false)
			f.config = working
			f.reach(locov1alpha1.VolumeCopySnapshot)
		},
		Entry("the only server is down", "server-down", reasonBackupServerDown, func(f *backupFixture) {
			setBackupNode(corev1.ConditionUnknown, false)
			awaitNode(f.cached, func(n *corev1.Node) bool { return !takesWork(n) })
		}),
		Entry("the only server is closed", "server-closed", reasonBackupServerDown, func(f *backupFixture) {
			setBackupNode(corev1.ConditionTrue, true)
			awaitNode(f.cached, func(n *corev1.Node) bool { return !takesWork(n) })
		}),
		Entry("no snapshot class", "no-class", reasonBackupSetup, func(f *backupFixture) {
			f.config.SnapshotClassName = "not-there"
		}),
		Entry(
			"no secret",
			"no-secret",
			reasonBackupSetup,
			func(f *backupFixture) { f.config.SecretName = "not-there" },
		),
	)

	It("refuses a Secret without the installation's encryption key", func() {
		f := newBackupFixture(cached, "no-key")
		partial := &corev1.Secret{Name: "partial", Namespace: testBackupNamespace, StringData: map[string]string{
			backupAccessKey: "access", backupSecretKey: "secret-key", backupEncryptionKey: "",
		}}
		Expect(k8sClient.Create(ctx, partial)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, partial)).To(Succeed()) })
		f.config.SecretName = partial.Name
		Eventually(func() *locov1alpha1.VolumeBackupFailure {
			f.backUp()
			return f.backups().Failure
		}).Should(HaveValue(HaveField("Reason", reasonBackupSetup)))
	})

	DescribeTable("gives a failed upload a reason without the operator's detail and keeps the earlier copies",
		func(name, message, reason string) {
			f := newBackupFixture(cached, name)
			f.reach(locov1alpha1.VolumeCopyUpload)
			earlier := []locov1alpha1.VolumeCopy{{
				ID: "earlier", Time: metav1.NewTime(time.Now().Truncate(time.Second)), SizeBytes: 5,
			}}
			f.app.Status.Backups.Copies = earlier
			Expect(k8sClient.Status().Update(ctx, f.app)).To(Succeed())
			f.finishJob(message)
			f.reach("")
			Expect(f.backups().Failure.Reason).To(Equal(reason))
			Expect(f.backups().Copies).To(HaveLen(1))
			Expect(f.leftovers()).To(BeEmpty())
		},
		Entry("refused keys", "refused", jobMessage(volumecopy.Result{
			Failure: volumecopy.FailureRefused, Detail: testBackupEndpoint + " said AccessDenied",
		}), reasonBackupRefused),
		Entry("a full store", "full", jobMessage(volumecopy.Result{Failure: volumecopy.FailureFull}), reasonBackupFull),
		Entry("an unreachable store", "unreachable",
			jobMessage(volumecopy.Result{Failure: volumecopy.FailureUnreachable}), reasonBackupUnreachable),
		Entry("a container that was killed", "killed", "", reasonBackupUnfinished),
	)

	It("gives up on storage that makes no snapshot, and cleans up", func() {
		f := newBackupFixture(cached, "stuck")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		f.backUp()
		Expect(f.leftovers()).To(HaveLen(1))
		f.clock.SetTime(f.clock.Now().Add(volumeSnapshotTimeout + time.Second))
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupSnapshot))
		f.reach("")
		Expect(f.leftovers()).To(BeEmpty())
	})

	It("ends a copy whose server goes down", func() {
		f := newBackupFixture(cached, "lost-server")
		f.reach(locov1alpha1.VolumeCopyUpload)
		setBackupNode(corev1.ConditionUnknown, false)
		f.reach(locov1alpha1.VolumeCopyCleanup)
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupServerDown))
	})

	It("holds a resize only while the disk has a snapshot", func() {
		f := newBackupFixture(cached, "resized")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		f.grow()
		Expect(f.reconcile().RequeueAfter).To(Equal(volumeCopyWait))
		f.expectReady(true)
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testVolumeSize))
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.reconcile()
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))
	})

	It("holds a deleted volume until its copy is cleaned up", func() {
		f := newBackupFixture(cached, "deleted")
		f.reach(locov1alpha1.VolumeCopyUpload)
		Expect(k8sClient.Delete(ctx, f.app)).To(Succeed())
		Eventually(func() []string {
			f.backUp()
			return f.app.Finalizers
		}).ShouldNot(BeEmpty())
		Expect(f.leftovers()).NotTo(BeEmpty())
		Eventually(func() bool {
			f.serveStorage()
			f.backUp()
			err := k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), &locov1alpha1.Placement{})
			return apierrors.IsNotFound(err)
		}).WithTimeout(10 * time.Second).Should(BeTrue())
		Expect(f.leftovers()).To(BeEmpty())
	})

	It("cleans up a running copy after backups are turned off", func() {
		f := newBackupFixture(cached, "turned-off")
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.config = VolumeBackupConfig{}
		f.reach("")
		Expect(f.leftovers()).To(BeEmpty())
	})
})

func awaitNode(cached client.Client, holds func(*corev1.Node) bool) {
	GinkgoHelper()
	Eventually(func() bool {
		node := &corev1.Node{}
		return cached.Get(ctx, client.ObjectKey{Name: testBackupNode}, node) == nil && holds(node)
	}).Should(BeTrue())
}
