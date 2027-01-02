package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	testingclock "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/volumecopy"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testBackupSecret   = "volume-backups"
	testBackupBucket   = "volume-copies"
	testBackupEndpoint = "https://s3.backups.example"
	testSnapshotHandle = "handle-of-"
	testBackupNode     = "backup-node"
	testNewestCopy     = "newest"
	testMissing        = "not-there"
	// testBackupNamespace stands in for Loco's namespace, with the operator's Secret.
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
	// live is the client the controller reads past its cache with.
	live   client.Reader
	config VolumeBackupConfig
	// began and admissions are what the controller keeps in memory, nothing for one that has just started.
	began      time.Time
	admissions map[types.NamespacedName]copyRequest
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

// withoutSnapshotAPI is a cluster that lacks the CRDs of the snapshot controller.
type withoutSnapshotAPI struct{ client.Reader }

func (r withoutSnapshotAPI) Get(
	ctx context.Context, key client.ObjectKey, object client.Object, opts ...client.GetOption,
) error {
	if _, isClass := object.(*snapshotv1.VolumeSnapshotClass); isClass {
		return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Kind: "VolumeSnapshotClass"}}
	}
	return r.Reader.Get(ctx, key, object, opts...) //nolint:wrapcheck // The client's own answer.
}

func createSnapshotClass(name, driver string, policy snapshotv1.DeletionPolicy) string {
	GinkgoHelper()
	class := &snapshotv1.VolumeSnapshotClass{Driver: driver, DeletionPolicy: policy}
	class.Name = name
	Expect(k8sClient.Create(ctx, class)).To(Succeed())
	DeferCleanup(func() { Expect(k8sClient.Delete(ctx, class)).To(Succeed()) })
	return name
}

func newBackupFixture(
	cached client.Client, name string, changes ...func(*locov1alpha1.Placement),
) *backupFixture {
	GinkgoHelper()
	f := newDisklessFixture(cached, name, changes...)
	f.reconcile()
	f.bind(testVolumeSize)
	f.placeDisk(testBackupNode)
	// The volume's ID picks its slot: this one is an hour old, and the next one is 23 hours away.
	f.clock.SetTime(nextDailyCopy(f.app).Add(time.Hour))
	return f
}

// newRequestFixture is a volume whose daily copy was made an hour ago.
func newRequestFixture(cached client.Client, name string) *backupFixture {
	GinkgoHelper()
	f := newBackupFixture(cached, name)
	f.app.Status.Backups = &locov1alpha1.VolumeBackupStatus{Copies: []locov1alpha1.VolumeCopy{{
		ID: "daily", Time: metav1.NewTime(volumeCopySlot(f.app, f.clock.Now())), SizeBytes: 1,
	}}}
	Expect(k8sClient.Status().Update(ctx, f.app)).To(Succeed())
	return f
}

// requestBackup asks for a copy the way the agent delivers it, and returns when.
func (f *backupFixture) requestBackup() time.Time {
	GinkgoHelper()
	f.clock.SetTime(f.clock.Now().Add(time.Second))
	requested := metav1.NewMicroTime(f.clock.Now().Add(-time.Microsecond))
	f.app.Spec.VolumeSpec.BackupRequestedAt = &requested
	Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
	return requested.Time
}

// newDisklessFixture is a volume that has just been created.
func newDisklessFixture(
	cached client.Client, name string, changes ...func(*locov1alpha1.Placement),
) *backupFixture {
	GinkgoHelper()
	name = "backup-" + name
	createStorageClass(name, storagev1.VolumeBindingWaitForFirstConsumer, corev1.PersistentVolumeReclaimDelete, true)
	f := &backupFixture{
		volumeFixture: newVolumeFixture(name, changes...), cached: cached, live: k8sClient,
		// Every slot of the day has passed since the volume was created. Events keep no nanoseconds.
		clock: testingclock.NewFakePassiveClock(time.Now().Truncate(time.Second).Add(volumeCopyPeriod + time.Hour)),
		config: VolumeBackupConfig{
			Endpoint: testBackupEndpoint, Bucket: testBackupBucket, Region: "us-east-1", SecretName: testBackupSecret,
			SnapshotClassName: name, MaxConcurrent: 100, Image: "controller:test",
		},
	}
	createSnapshotClass(name, testProvisioner, snapshotv1.VolumeSnapshotContentDelete)
	DeferCleanup(func() {
		f.removeObjects()
		app := &locov1alpha1.Placement{}
		if k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), app) == nil {
			app.Finalizers = nil
			Expect(k8sClient.Update(ctx, app)).To(Succeed())
		}
	})
	return f
}

// backUp runs one reconcile of a controller that has just started, so nothing it does can rest on memory.
func (f *backupFixture) backUp() ctrl.Result {
	GinkgoHelper()
	r := &VolumeBackupReconciler{
		Client: f.cached, APIReader: f.live, LocoNamespace: testBackupNamespace, Config: f.config, Clock: f.clock,
		VolumeStorageClass: f.r.VolumeStorageClass,
		began:              f.began,
	}
	r.admissions.waiting = f.admissions
	f.awaitCache()
	result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.app)})
	Expect(err).NotTo(HaveOccurred())
	err = k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app)
	Expect(client.IgnoreNotFound(err)).To(Succeed())
	return result
}

// awaitCache waits until the cache holds the volume as the test left it. A controller whose cache is behind does
// nothing and gets the change as an event later.
func (f *backupFixture) awaitCache() {
	GinkgoHelper()
	Eventually(func() bool {
		live, seen := &locov1alpha1.Placement{}, &locov1alpha1.Placement{}
		key := client.ObjectKeyFromObject(f.app)
		Expect(client.IgnoreNotFound(k8sClient.Get(ctx, key, live))).To(Succeed())
		Expect(client.IgnoreNotFound(f.cached.Get(ctx, key, seen))).To(Succeed())
		return live.ResourceVersion == seen.ResourceVersion
	}).Should(BeTrue())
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
	return client.ObjectKey{Namespace: volumeCopyNamespace, Name: volumeCopyName(f.app)}
}

// serveStorage stands in for the snapshot controller, the storage driver and the garbage collector.
func (f *backupFixture) serveStorage() {
	GinkgoHelper()
	for _, object := range copyObjects(f.app) {
		if k8sClient.Get(ctx, client.ObjectKeyFromObject(object), object) != nil {
			continue
		}
		if !object.GetDeletionTimestamp().IsZero() {
			object.SetFinalizers(nil)
			Expect(client.IgnoreNotFound(k8sClient.Update(ctx, object))).To(Succeed())
			if job, isJob := object.(*batchv1.Job); isJob {
				Expect(k8sClient.DeleteAllOf(ctx, &corev1.Pod{}, client.InNamespace(job.Namespace),
					client.MatchingLabels{batchv1.JobNameLabel: job.Name}, client.GracePeriodSeconds(0))).To(Succeed())
			}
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

// failSnapshot stands in for the snapshot controller, which puts the driver's answer on the customer's snapshot.
func (f *backupFixture) failSnapshot(message string) {
	GinkgoHelper()
	snapshot := &snapshotv1.VolumeSnapshot{}
	key := client.ObjectKey{Namespace: f.app.Namespace, Name: volumeCopyName(f.app)}
	Expect(k8sClient.Get(ctx, key, snapshot)).To(Succeed())
	snapshot.Status = &snapshotv1.VolumeSnapshotStatus{Error: &snapshotv1.VolumeSnapshotError{
		Time: new(metav1.NewTime(f.clock.Now())), Message: &message,
	}}
	Expect(k8sClient.Status().Update(ctx, snapshot)).To(Succeed())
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

func (f *backupFixture) leftovers() []string {
	GinkgoHelper()
	var left []string
	for _, object := range copyObjects(f.app) {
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
	for _, object := range copyObjects(f.app) {
		if k8sClient.Get(ctx, client.ObjectKeyFromObject(object), object) != nil {
			continue
		}
		object.SetFinalizers(nil)
		Expect(k8sClient.Update(ctx, object)).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, object))).To(Succeed())
	}
}

// finishJob stands in for the Job controller and the kubelet: the copy's container ended with the message.
func (f *backupFixture) finishJob(result volumecopy.Result) {
	GinkgoHelper()
	message, err := json.Marshal(result)
	Expect(err).NotTo(HaveOccurred())
	f.endJob(string(message), result.Failure == "")
}

func (f *backupFixture) awaitJob() *batchv1.Job {
	GinkgoHelper()
	job := &batchv1.Job{}
	Eventually(func() error {
		f.backUp()
		return k8sClient.Get(ctx, f.copyKey(), job)
	}).Should(Succeed())
	return job
}

// startPod stands in for the Job controller and the kubelet: the job's container runs.
func startPod(job *batchv1.Job) *corev1.Pod {
	GinkgoHelper()
	pod := &corev1.Pod{
		GenerateName: job.Name + "-", Namespace: job.Namespace,
		Labels: map[string]string{batchv1.JobNameLabel: job.Name},
		Spec:   job.Spec.Template.Spec,
	}
	Expect(k8sClient.Create(ctx, pod)).To(Succeed())
	DeferCleanup(func() {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0)))).To(Succeed())
	})
	pod.Status.Phase = corev1.PodRunning
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
	return pod
}

// endJob is finishJob for any message, such as the empty one of a container that was killed.
func (f *backupFixture) endJob(message string, succeeded bool) {
	GinkgoHelper()
	job := f.awaitJob()
	pod := startPod(job)
	pod.Status.Phase = corev1.PodFailed
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:  componentVolumeCopy,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: message, ExitCode: 1}},
	}}
	Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
	now := metav1.Now()
	job.Status.StartTime = &now
	target, ended := batchv1.JobFailureTarget, batchv1.JobFailed
	if succeeded {
		target, ended = batchv1.JobSuccessCriteriaMet, batchv1.JobComplete
		job.Status.CompletionTime, job.Status.Succeeded = &now, 1
	} else {
		job.Status.Failed = 1
	}
	job.Status.Conditions = []batchv1.JobCondition{
		{Type: target, Status: corev1.ConditionTrue, LastTransitionTime: now},
		{Type: ended, Status: corev1.ConditionTrue, LastTransitionTime: now},
	}
	Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())
}

func (f *backupFixture) expectRetryAtNextSlot() {
	GinkgoHelper()
	next := volumeCopySlot(f.app, f.clock.Now()).Add(volumeCopyPeriod)
	Expect(f.backups().RetryAt.Time).To(BeTemporally("==", next))
}

// deleteForGood deletes the volume the way the agent does when the API says so.
func (f *backupFixture) deleteForGood() {
	GinkgoHelper()
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app)).To(Succeed())
	f.app.Annotations[locov1alpha1.KeyDeletedRevision] = f.app.Annotations[locov1alpha1.KeyPlacementRevision]
	Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
	Expect(k8sClient.Delete(ctx, f.app)).To(Succeed())
}

func (f *backupFixture) expectGone() {
	GinkgoHelper()
	Eventually(func() bool {
		f.backUp()
		f.serveStorage()
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), &locov1alpha1.Placement{})
		return apierrors.IsNotFound(err)
	}).WithTimeout(10 * time.Second).Should(BeTrue())
	f.serveStorage()
	Expect(f.leftovers()).To(BeEmpty())
}

func jobEnv(job *batchv1.Job, name string) string {
	for _, variable := range job.Spec.Template.Spec.Containers[0].Env {
		if variable.Name == name {
			return variable.Value
		}
	}
	return ""
}

// createVolumeNamespace creates one of the worker chart's namespaces with its Pod Security level, unless it exists.
func createVolumeNamespace(name, level string) {
	GinkgoHelper()
	err := k8sClient.Create(ctx, &corev1.Namespace{
		Name: name, Labels: map[string]string{"pod-security.kubernetes.io/enforce": level},
	})
	Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
}

var _ = Describe("Volume backups", Ordered, func() {
	var cached client.Client

	BeforeAll(func() {
		cached = newCachedClient()
		createVolumeNamespace(testBackupNamespace, "restricted")
		createVolumeNamespace(volumeCopyNamespace, "baseline")
		secret := &corev1.Secret{Name: testBackupSecret, Namespace: testBackupNamespace, StringData: backupSecretData}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, secret))).To(Succeed()) })
	})

	BeforeEach(func() {
		createNode(testBackupNode)
		setBackupNode(corev1.ConditionTrue, false)
		awaitNode(cached, takesPods)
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

		f.finishJob(volumecopy.Result{Copies: []locov1alpha1.VolumeCopy{
			{ID: "older", Time: metav1.NewTime(started.Add(-volumeCopyPeriod)), SizeBytes: 1},
			{ID: testNewestCopy, Time: started, SizeBytes: 2},
		}})
		job := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, f.copyKey(), job)).To(Succeed())
		pod := job.Spec.Template.Spec
		Expect(pod.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(pod.HostUsers).To(HaveValue(BeFalse()))
		Expect(pod.Containers[0].VolumeMounts).To(ContainElement(
			corev1.VolumeMount{Name: volumeName, MountPath: volumeCopySource, ReadOnly: true},
		))
		Expect(pod.Containers[0].Env).To(ContainElements(
			corev1.EnvVar{Name: volumecopy.EnvStore, Value: "s3:" + testBackupEndpoint + "/" + testBackupBucket},
			corev1.EnvVar{
				Name: volumecopy.EnvRepository, Value: f.app.Spec.EnvironmentID + "/" + f.app.Spec.ResourceID,
			},
		))
		keys := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, f.copyKey(), keys)).To(Succeed())
		want, err := volumecopy.Password(
			backupSecretData[backupEncryptionKey],
			volumeRepository(f.app, volumecopy.TaskCopy),
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys.Data).To(Equal(map[string][]byte{
			backupAccessKey: []byte("access"), backupSecretKey: []byte("secret-key"), volumeCopyPassword: []byte(want),
		}))
		spec, err := json.Marshal(pod)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(spec)).NotTo(ContainSubstring(backupEncryptionKey), "it opens every volume's copies")
		var secrets corev1.SecretList
		Expect(k8sClient.List(ctx, &secrets, client.InNamespace(f.app.Namespace))).To(Succeed())
		Expect(secrets.Items).To(BeEmpty(), "the storage keys stay out of the customer's namespace")

		f.reach(locov1alpha1.VolumeCopyCleanup)
		f.reach("")
		Expect(f.leftovers()).To(BeEmpty())
		Expect(f.backups().Failure).To(BeNil())
		Expect(f.backups().Copies).To(HaveLen(2))
		Expect(f.backups().Copies[1].ID).To(Equal(testNewestCopy))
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
			f.config, f.live = working, k8sClient
			f.reach(locov1alpha1.VolumeCopySnapshot)
		},
		Entry("the only server is down", "server-down", reasonBackupServerDown, func(f *backupFixture) {
			setBackupNode(corev1.ConditionUnknown, false)
			awaitNode(f.cached, func(n *corev1.Node) bool { return !nodeReady(n) })
		}),
		Entry("the only server is closed", "server-closed", reasonBackupServerDown, func(f *backupFixture) {
			setBackupNode(corev1.ConditionTrue, true)
			awaitNode(f.cached, func(n *corev1.Node) bool { return n.Spec.Unschedulable })
		}),
		Entry("no snapshot API", "no-api", reasonBackupSetup, func(f *backupFixture) {
			f.live = withoutSnapshotAPI{k8sClient}
		}),
		Entry("a class that keeps deleted snapshots", "retain", reasonBackupSetup, func(f *backupFixture) {
			f.config.SnapshotClassName = createSnapshotClass(
				"backup-keeps", testProvisioner, snapshotv1.VolumeSnapshotContentRetain)
		}),
		Entry("a class of another driver", "driver", reasonBackupSetup, func(f *backupFixture) {
			f.config.SnapshotClassName = createSnapshotClass(
				"backup-other-driver", "other.example", snapshotv1.VolumeSnapshotContentDelete)
		}),
		Entry("no snapshot class", "no-class", reasonBackupSetup, func(f *backupFixture) {
			f.config.SnapshotClassName = testMissing
		}),
		Entry(
			"no secret",
			"no-secret",
			reasonBackupSetup,
			func(f *backupFixture) { f.config.SecretName = testMissing },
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
		func(name string, result volumecopy.Result, reason string) {
			f := newBackupFixture(cached, name)
			f.reach(locov1alpha1.VolumeCopyUpload)
			earlier := []locov1alpha1.VolumeCopy{{
				ID: "earlier", Time: metav1.NewTime(time.Now().Truncate(time.Second)), SizeBytes: 5,
			}}
			f.app.Status.Backups.Copies = earlier
			Expect(k8sClient.Status().Update(ctx, f.app)).To(Succeed())
			f.finishJob(result)
			f.reach("")
			Expect(f.backups().Failure.Reason).To(Equal(reason))
			Expect(f.backups().Copies).To(HaveLen(1))
			Expect(f.leftovers()).To(BeEmpty())
		},
		Entry("refused keys", "refused", volumecopy.Result{
			Failure: volumecopy.FailureRefused, Detail: testBackupEndpoint + " said AccessDenied",
		}, reasonBackupRefused),
		Entry("a full store", "full", volumecopy.Result{Failure: volumecopy.FailureFull}, reasonBackupFull),
		Entry("an unreachable store", "unreachable",
			volumecopy.Result{Failure: volumecopy.FailureUnreachable}, reasonBackupUnreachable),
	)

	It("says that a copy whose container was killed stopped early", func() {
		f := newBackupFixture(cached, "killed")
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.endJob("", false)
		f.reach("")
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupUnfinished))
	})

	It("copies a disk that several nodes reach where the scheduler puts it, one on a node", func() {
		f := newBackupFixture(cached, "shared")
		second := &corev1.Node{Name: testBackupNode + "-2", Labels: nodeTopology(testBackupNode)}
		Expect(k8sClient.Create(ctx, second)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, second)).To(Succeed()) })
		Eventually(func() error {
			return f.cached.Get(ctx, client.ObjectKeyFromObject(second), &corev1.Node{})
		}).Should(Succeed())
		f.reach(locov1alpha1.VolumeCopySnapshot)
		Expect(runningCopy(f.app).Node).To(BeEmpty())
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.backUp()
		job := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, f.copyKey(), job)).To(Succeed())
		affinity := job.Spec.Template.Spec.Affinity
		Expect(affinity.NodeAffinity).NotTo(BeNil())
		apart := affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution
		Expect(apart).To(HaveLen(1))
		Expect(apart[0].TopologyKey).To(Equal(corev1.LabelHostname))
		Expect(apart[0].LabelSelector.MatchLabels).To(Equal(taskLabels(volumecopy.TaskCopy)))
		Expect(job.Spec.Template.Labels).To(HaveKeyWithValue(managed.LabelComponent, componentVolumeCopy))
	})

	It("stops an upload at its own time limit and waits for the next daily slot", func() {
		f := newBackupFixture(cached, "slow")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		f.clock.SetTime(f.clock.Now().Add(30 * time.Minute))
		f.reach(locov1alpha1.VolumeCopyUpload)
		startPod(f.awaitJob())
		f.clock.SetTime(runningCopy(f.app).StartedAt.Add(volumeTimeout(f.app, volumeSlowCopy) + time.Second))
		f.backUp()
		Expect(f.backups().Failure).To(BeNil(), "the snapshot's time does not count")
		f.clock.SetTime(runningCopy(f.app).PhaseAt.Add(volumeTimeout(f.app, volumeSlowCopy) + time.Second))
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupTooLong))
		next := volumeCopySlot(f.app, f.clock.Now()).Add(volumeCopyPeriod)
		Expect(f.backups().RetryAt.Time).To(BeTemporally("==", next))
		f.reach("")
		Eventually(f.backUp).Should(HaveField("RequeueAfter",
			BeNumerically("~", next.Sub(f.clock.Now()), time.Second)))
	})

	It("gives up on an upload that finds no room to run", func() {
		f := newBackupFixture(cached, "no-room")
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.backUp()
		f.clock.SetTime(f.clock.Now().Add(volumeCopyStartTimeout + time.Second))
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupNotStarted))
	})

	It("removes old copies after the disk is free again, without a word when that fails", func() {
		f := newBackupFixture(cached, "pruned")
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.finishJob(volumecopy.Result{
			Copies: []locov1alpha1.VolumeCopy{{ID: testNewestCopy, Time: runningCopy(f.app).StartedAt, SizeBytes: 1}},
			Remove: []string{"oldest", "incomplete"},
		})
		f.reach(locov1alpha1.VolumeCopyCleanup)
		Expect(f.backups().Copies).To(HaveLen(1), "the list is recorded before anything is removed")
		f.reach(locov1alpha1.VolumeCopyPrune)
		Expect(f.leftovers()).To(BeEmpty(), "the temporary disk is gone")
		Expect(runningCopy(f.app).Node).To(BeEmpty())
		f.grow()
		f.reconcile()
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))

		f.endJob("", false)
		job := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, f.copyKey(), job)).To(Succeed())
		container := job.Spec.Template.Spec.Containers[0]
		Expect(container.Command).To(HaveExactElements("/manager", volumecopy.Command, string(volumecopy.TaskPrune)))
		Expect(container.Env).To(ContainElements(
			corev1.EnvVar{Name: volumecopy.EnvRemove, Value: "oldest,incomplete"},
			corev1.EnvVar{Name: volumecopy.EnvKeep, Value: testNewestCopy},
		))
		Expect(container.SecurityContext.Capabilities.Add).To(BeEmpty())
		Expect(job.Spec.Template.Spec.Volumes).To(HaveEach(HaveField("PersistentVolumeClaim", BeNil())))
		f.reach("")
		Expect(f.leftovers()).To(BeEmpty())
		Expect(f.backups().Failure).To(BeNil())
		Expect(f.backups().Copies).To(HaveLen(1))
		Expect(f.backUp().RequeueAfter).To(BeNumerically(">", volumeCopyRetry), "the next copy waits for its slot")
	})

	It("stops removing old copies at its time limit", func() {
		f := newBackupFixture(cached, "prune-slow")
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.finishJob(volumecopy.Result{
			Copies: []locov1alpha1.VolumeCopy{{ID: testNewestCopy, Time: runningCopy(f.app).StartedAt, SizeBytes: 1}},
			Remove: []string{"oldest"},
		})
		f.reach(locov1alpha1.VolumeCopyPrune)
		f.backUp()
		Expect(f.phase()).To(Equal(locov1alpha1.VolumeCopyPrune))
		f.config.SecretName = testMissing
		f.clock.SetTime(f.clock.Now().Add(volumePruneTimeout + time.Second))
		f.backUp()
		Expect(f.phase()).To(Equal(locov1alpha1.VolumeCopyCleanup))
		f.reach("")
		Expect(f.backups().Failure).To(BeNil())
	})

	It("ends a snapshot that keeps failing until the next daily slot", func() {
		f := newBackupFixture(cached, "snapshot-fails")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		f.backUp()
		f.failSnapshot("rpc error: code = DeadlineExceeded desc = still working")
		f.clock.SetTime(f.clock.Now().Add(volumeSnapshotFailing + time.Minute))
		f.backUp()
		Expect(f.phase()).To(Equal(locov1alpha1.VolumeCopySnapshot), "the driver goes on")
		f.failSnapshot("rpc error: code = Internal desc = no")
		f.backUp()
		Expect(f.phase()).To(Equal(locov1alpha1.VolumeCopySnapshot), "the failure is new")
		f.clock.SetTime(f.clock.Now().Add(volumeSnapshotFailing + time.Minute))
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupSnapshot))
		Expect(f.backups().RetryAt.Time).To(
			BeTemporally("==", volumeCopySlot(f.app, f.clock.Now()).Add(volumeCopyPeriod)))
	})

	It("ends a snapshot that fails in other words at every try", func() {
		f := newBackupFixture(cached, "snapshot-words")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		f.backUp()
		for try := range 4 {
			f.failSnapshot(fmt.Sprintf("rpc error: code = Internal desc = ./base/%d: file changed as we read it", try))
			f.backUp()
			f.clock.SetTime(f.clock.Now().Add(volumeSnapshotFailing / 2))
		}
		f.backUp()
		Expect(f.backups().Failure).NotTo(BeNil())
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupSnapshot))
		f.reach("")
		Expect(f.leftovers()).To(BeEmpty())
		f.clock.SetTime(f.backups().RetryAt.Add(time.Second))
		f.reach(locov1alpha1.VolumeCopyUpload)
	})

	It("names the node again on a temporary disk that lost it, and ends one that keeps failing", func() {
		f := newBackupFixture(cached, "clone-fails")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		claim := &corev1.PersistentVolumeClaim{}
		Eventually(func() error {
			err := k8sClient.Get(ctx, f.copyKey(), claim)
			if err != nil {
				f.backUp()
				if k8sClient.Get(ctx, f.copyKey(), claim) != nil {
					f.serveStorage()
				}
			}
			return err
		}).Should(Succeed())
		delete(claim.Annotations, annotationSelectedNode)
		Expect(k8sClient.Update(ctx, claim)).To(Succeed())
		f.backUp()
		Expect(k8sClient.Get(ctx, f.copyKey(), claim)).To(Succeed())
		Expect(claim.Annotations).To(HaveKeyWithValue(annotationSelectedNode, testBackupNode))

		recordClaimFailure(claim, reasonProvisioningFailed, "code = ResourceExhausted", f.clock.Now())
		f.clock.SetTime(f.clock.Now().Add(volumeSnapshotFailing))
		f.backUp()
		Expect(f.phase()).To(Equal(locov1alpha1.VolumeCopySnapshot))
		f.clock.SetTime(f.clock.Now().Add(time.Second))
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupSnapshot))
	})

	It("makes no copy on a server without room for it", func() {
		f := newBackupFixture(cached, "no-space")
		publishCapacity(*f.claim().Spec.StorageClassName, testBackupNode, "1Mi")
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupNoSpace))
		Expect(f.phase()).To(BeEmpty())
	})

	It("makes one manual copy for a request and leaves the daily schedule as it is", func() {
		f := newRequestFixture(cached, "manual")
		daily, slot := f.backups().Copies, nextDailyCopy(f.app)
		requested := f.requestBackup()
		f.reach(locov1alpha1.VolumeCopyUpload)
		started := runningCopy(f.app).StartedAt
		Expect(jobEnv(f.awaitJob(), volumecopy.EnvManual)).NotTo(BeEmpty())
		Expect(f.backups().AnsweredAt).To(BeNil())
		f.finishJob(volumecopy.Result{Copies: append(daily, locov1alpha1.VolumeCopy{
			ID: testNewestCopy, Time: started, SizeBytes: 2, Manual: true,
		})})
		f.reach("")
		Expect(f.backups().AnsweredAt.Time).To(BeTemporally("==", requested))
		Expect(f.backups().Copies).To(HaveLen(2))
		Expect(f.leftovers()).To(BeEmpty())

		// A control plane that came back sends the same request again.
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "99"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		Expect(f.backUp().RequeueAfter).To(Equal(slot.Sub(f.clock.Now())))
		Expect(f.phase()).To(BeEmpty())

		f.requestBackup()
		f.reach(locov1alpha1.VolumeCopySnapshot)
	})

	It("keeps the volume in use while it takes a request", func() {
		f := newRequestFixture(cached, "manual-status")
		f.requestBackup()
		f.reach(locov1alpha1.VolumeCopySnapshot)
		f.reconcile()
		Expect(f.app.Status.Rollout.Available).To(BeTrue())
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
		Expect(f.app.Status.Rollout.DeployedRevision).To(Equal(f.app.Status.ObservedPlacementRevision))
	})

	It("makes the daily copy first when both are due, and the manual one after it", func() {
		f := newRequestFixture(cached, "manual-after-daily")
		daily := f.backups().Copies
		f.requestBackup()
		f.clock.SetTime(nextDailyCopy(f.app).Add(time.Hour))
		f.reach(locov1alpha1.VolumeCopyUpload)
		Expect(runningCopy(f.app).RequestedAt).To(BeNil())
		Expect(jobEnv(f.awaitJob(), volumecopy.EnvManual)).To(BeEmpty())
		f.finishJob(volumecopy.Result{Copies: append(daily, locov1alpha1.VolumeCopy{
			ID: testNewestCopy, Time: runningCopy(f.app).StartedAt, SizeBytes: 2,
		})})
		f.reach(locov1alpha1.VolumeCopyCleanup)
		f.reach(locov1alpha1.VolumeCopySnapshot)
		Expect(runningCopy(f.app).RequestedAt).NotTo(BeNil())
	})

	It("answers a request with a failure once and leaves the daily schedule as it is", func() {
		f := newRequestFixture(cached, "manual-refused")
		slot := nextDailyCopy(f.app)
		requested := f.requestBackup()
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.finishJob(volumecopy.Result{Failure: volumecopy.FailureFull})
		f.reach("")
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupFull))
		Expect(f.backups().AnsweredAt.Time).To(BeTemporally("==", requested))
		Expect(nextDailyCopy(f.app)).To(Equal(slot))
		Expect(f.backUp().RequeueAfter).To(Equal(slot.Sub(f.clock.Now())))
	})

	It("keeps the daily copy's wait until tomorrow when a manual one is made", func() {
		f := newBackupFixture(cached, "manual-made")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		f.clock.SetTime(f.clock.Now().Add(volumeTimeout(f.app, volumeSlowSnapshot) + time.Second))
		f.backUp()
		f.reach("")
		tomorrow := nextDailyCopy(f.app)
		f.expectRetryAtNextSlot()
		f.requestBackup()
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.finishJob(volumecopy.Result{Copies: []locov1alpha1.VolumeCopy{
			{ID: testNewestCopy, Time: runningCopy(f.app).StartedAt, SizeBytes: 1, Manual: true},
		}})
		f.reach("")
		Expect(f.backups().Failure).To(BeNil())
		Expect(f.backUp().RequeueAfter).To(Equal(tomorrow.Sub(f.clock.Now())))
	})

	It("keeps the time of a daily copy that came due while a manual one ran and failed", func() {
		f := newRequestFixture(cached, "manual-over-slot")
		slot := nextDailyCopy(f.app)
		f.clock.SetTime(slot.Add(-time.Minute))
		f.requestBackup()
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.clock.SetTime(slot.Add(time.Minute))
		f.finishJob(volumecopy.Result{Failure: volumecopy.FailureFull})
		f.reach(locov1alpha1.VolumeCopyCleanup)
		Expect(f.backups().AnsweredAt).NotTo(BeNil())
		Expect(nextDailyCopy(f.app)).To(Equal(slot))
		f.reach(locov1alpha1.VolumeCopySnapshot)
		Expect(runningCopy(f.app).RequestedAt).To(BeNil())
	})

	It("fails a request that found no place within a day, and takes the next one", func() {
		f := newRequestFixture(cached, "manual-expired")
		f.config.MaxConcurrent = 0
		requested := f.requestBackup()
		f.clock.SetTime(requested.Add(locov1alpha1.VolumeBackupRequestLife))
		Expect(f.backUp().RequeueAfter).To(Equal(volumeCopyWait))
		Expect(f.backups().AnsweredAt).To(BeNil())
		f.clock.SetTime(f.clock.Now().Add(time.Second))
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupExpired))
		Expect(f.backups().AnsweredAt.Time).To(BeTemporally("==", requested))
		Expect(f.phase()).To(BeEmpty())
		f.requestBackup()
		Expect(pendingRequest(f.app)).NotTo(BeNil())
	})

	It("fails a request that reaches a region after a day away, and makes the daily copy", func() {
		f := newRequestFixture(cached, "manual-late")
		f.clock.SetTime(f.clock.Now().Add(2 * volumeCopyPeriod))
		requested := metav1.NewMicroTime(f.clock.Now().Add(-locov1alpha1.VolumeBackupRequestLife - time.Minute))
		f.app.Spec.VolumeSpec.BackupRequestedAt = &requested
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupExpired))
		Expect(f.phase()).To(BeEmpty())
		f.reach(locov1alpha1.VolumeCopySnapshot)
		Expect(runningCopy(f.app).RequestedAt).To(BeNil())
	})

	It("keeps the retry of a failed daily copy when a requested one fails", func() {
		f := newBackupFixture(cached, "manual-retry")
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.finishJob(volumecopy.Result{Failure: volumecopy.FailureFull})
		f.reach("")
		retryAt := f.backups().RetryAt
		f.clock.SetTime(f.clock.Now().Add(time.Minute))
		f.requestBackup()
		setBackupNode(corev1.ConditionFalse, false)
		awaitNode(cached, func(node *corev1.Node) bool { return !takesPods(node) })
		result := f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupServerDown))
		Expect(f.backups().AnsweredAt).NotTo(BeNil())
		Expect(f.backups().RetryAt).To(Equal(retryAt))
		Expect(result.RequeueAfter).To(Equal(retryAt.Sub(f.clock.Now())))
	})

	It("keeps a request that waits half a day for a free place", func() {
		f := newRequestFixture(cached, "manual-waiting")
		f.config.MaxConcurrent = 0
		f.requestBackup()
		f.clock.SetTime(f.clock.Now().Add(volumeOverdue + time.Minute))
		Expect(f.backUp().RequeueAfter).To(Equal(volumeCopyWait))
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupWaited))
		Expect(f.backups().AnsweredAt).To(BeNil())
		f.config.MaxConcurrent = 1
		f.reach(locov1alpha1.VolumeCopySnapshot)
		Expect(runningCopy(f.app).RequestedAt).NotTo(BeNil())
	})

	It("fails a request for a volume without a disk", func() {
		f := newDisklessFixture(cached, "manual-diskless")
		f.requestBackup()
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupNoDisk))
		Expect(pendingRequest(f.app)).To(BeNil())
	})

	It("waits for a running resize", func() {
		f := newBackupFixture(cached, "growing")
		slot := nextDailyCopy(f.app)
		f.clock.SetTime(slot.Add(time.Hour))
		f.grow()
		f.reconcile()
		Eventually(f.backUp).Should(HaveField("RequeueAfter", volumeCopyWait))
		Expect(f.app.Status.Backups).To(BeNil())
		f.acceptGrow(testGrownSize)
		f.reach(locov1alpha1.VolumeCopySnapshot)

	})

	It("copies a disk whose resize lasts half a day", func() {
		f := newBackupFixture(cached, "growing-long")
		f.grow()
		f.reconcile()
		f.clock.SetTime(nextDailyCopy(f.app).Add(volumeOverdue + time.Minute))
		f.reach(locov1alpha1.VolumeCopySnapshot)
	})

	It("says so when a copy waits half a day for a free place, and keeps its turn", func() {
		f := newBackupFixture(cached, "waiting")
		f.config.MaxConcurrent = 0
		slot := nextDailyCopy(f.app)
		f.clock.SetTime(slot.Add(time.Hour))
		Eventually(f.backUp).Should(HaveField("RequeueAfter", volumeCopyWait))
		Expect(f.backups().Failure).To(BeNil())
		f.clock.SetTime(slot.Add(volumeOverdue + time.Minute))
		Expect(f.backUp().RequeueAfter).To(Equal(volumeCopyWait))
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupWaited))
		Expect(nextDailyCopy(f.app)).To(Equal(slot))
		failed := f.backups().Failure.Time
		f.clock.SetTime(slot.Add(3 * volumeCopyPeriod))
		Expect(f.backUp().RequeueAfter).To(Equal(volumeCopyWait))
		Expect(f.backups().Failure.Time).To(Equal(failed))
		f.config.MaxConcurrent = 1
		f.reach(locov1alpha1.VolumeCopySnapshot)
	})

	It("counts the wait for a place from the controller's start", func() {
		f := newBackupFixture(cached, "new-controller")
		f.config.MaxConcurrent = 0
		f.clock.SetTime(f.clock.Now().Add(30 * volumeCopyPeriod))
		f.began = f.clock.Now().Add(-time.Hour)
		Expect(f.backUp().RequeueAfter).To(Equal(volumeCopyWait))
		Expect(f.backups().Failure).To(BeNil())
		f.clock.SetTime(f.began.Add(volumeOverdue + time.Minute))
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupWaited))
	})

	It("gives up the turn of a volume that cannot be copied", func() {
		f := newBackupFixture(cached, "lost-turn")
		publishCapacity(*f.claim().Spec.StorageClassName, testBackupNode, "1Mi")
		key := client.ObjectKeyFromObject(f.app)
		f.admissions = map[types.NamespacedName]copyRequest{
			key: requestCopy(f.app, testBackupNode, f.clock.Now()),
		}
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupNoSpace))
		Expect(f.admissions).NotTo(HaveKey(key))
	})

	It("says once that a volume waits for a busy server", func() {
		holder := newBackupFixture(cached, "holder")
		holder.reach(locov1alpha1.VolumeCopySnapshot)
		Eventually(func() error {
			app := &locov1alpha1.Placement{}
			if err := cached.Get(
				ctx,
				client.ObjectKeyFromObject(holder.app),
				app,
			); err != nil ||
				runningCopy(app) == nil {
				return errors.New("the cache lacks the running copy")
			}
			return nil
		}).Should(Succeed())
		f := newBackupFixture(cached, "busy-server")
		f.clock.SetTime(nextDailyCopy(f.app).Add(volumeOverdue + time.Minute))
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupNodeBusy))
		told := f.backups().Failure.Time
		f.clock.SetTime(f.clock.Now().Add(time.Hour))
		Expect(f.backUp().RequeueAfter).To(Equal(volumeCopyWait))
		Expect(f.backups().Failure.Time).To(Equal(told))
	})

	It("reports a cleanup that gets stuck, keeps trying and forgets it once it works", func() {
		f := newBackupFixture(cached, "stuck-cleanup")
		f.r.Clock = f.clock
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.finishJob(volumecopy.Result{Copies: []locov1alpha1.VolumeCopy{
			{ID: testNewestCopy, Time: runningCopy(f.app).StartedAt, SizeBytes: 1},
		}})
		f.reach(locov1alpha1.VolumeCopyCleanup)
		Expect(f.backUp().RequeueAfter).To(Equal(volumeCopyPoll))
		Expect(f.backups().Failure).To(BeNil())

		f.clock.SetTime(f.clock.Now().Add(volumeHoldTimeout + time.Minute))
		Expect(f.backUp().RequeueAfter).To(Equal(volumeCleanupRetry))
		Expect(f.backups().Failure.Reason).To(Equal(reasonBackupLeftovers))
		Expect(f.leftovers()).NotTo(BeEmpty())
		f.grow()
		f.reconcile()
		f.expectProblem("after the region finishes the disk's backup")
		f.expectReady(true)

		f.reach("")
		Expect(f.leftovers()).To(BeEmpty())
		Expect(f.backups().Failure).To(BeNil())
		Expect(f.backups().Copies).To(HaveLen(1))
	})

	It("gives up on storage that makes no snapshot, and cleans up", func() {
		f := newBackupFixture(cached, "stuck")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		f.backUp()
		Expect(f.leftovers()).To(HaveLen(1))
		f.clock.SetTime(f.clock.Now().Add(volumeTimeout(f.app, volumeSlowSnapshot) + time.Second))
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

	It("holds a deleted volume until its copy is cleaned up and every copy is deleted", func() {
		f := newBackupFixture(cached, "deleted")
		f.reach(locov1alpha1.VolumeCopyUpload)
		// Its own copy is all that runs in a region that allows one.
		f.config.MaxConcurrent = placesInUse(cached)
		generation := f.app.Generation
		f.deleteForGood()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app)).To(Succeed())
		Expect(f.app.Generation).To(BeNumerically(">", generation), "the deletion has to reach the controller")
		Eventually(func() []string {
			f.backUp()
			return f.app.Finalizers
		}).ShouldNot(BeEmpty())
		Expect(f.leftovers()).NotTo(BeEmpty())
		f.reach(locov1alpha1.VolumeCopyPurge)
		Expect(f.leftovers()).To(BeEmpty())
		job := f.awaitJob()
		Expect(job.Spec.Template.Spec.Containers[0].Command).To(ContainElement(string(volumecopy.TaskPurge)))
		Expect(jobEnv(job, volumecopy.EnvRepository)).To(Equal(volumeRepository(f.app, volumecopy.TaskCopy)))

		f.finishJob(volumecopy.Result{Failure: volumecopy.FailureUnreachable})
		f.backUp()
		Expect(f.app.Finalizers).NotTo(BeEmpty())
		f.reach("")
		Eventually(func() time.Duration {
			f.serveStorage()
			return f.backUp().RequeueAfter
		}).Should(BeNumerically("~", volumeCopyRetry, time.Minute), "a failed deletion is tried again")
		f.clock.SetTime(f.clock.Now().Add(volumeCopyRetry))
		f.finishJob(volumecopy.Result{})
		f.expectGone()
	})

	DescribeTable("leaves the backups of a volume that the API still has",
		func(name string, annotations map[string]string) {
			f := newBackupFixture(cached, name)
			f.reach(locov1alpha1.VolumeCopyUpload)
			maps.Copy(f.app.Annotations, annotations)
			Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
			Expect(k8sClient.Delete(ctx, f.app)).To(Succeed())
			f.expectGone()
		},
		Entry("when it is deleted by hand", "by-hand", nil),
		Entry("when the API wanted it again after a deletion", "wanted-again", map[string]string{
			locov1alpha1.KeyDeletedRevision: "2", locov1alpha1.KeyPlacementRevision: "3",
		}),
	)

	It("tells the backup Job when the volume's disk was new", func() {
		f := newBackupFixture(cached, "since")
		f.reach(locov1alpha1.VolumeCopyUpload)
		Expect(jobEnv(f.awaitJob(), "LOCO_BACKUP_SINCE")).
			To(Equal(f.app.CreationTimestamp.UTC().Format(time.RFC3339)))
	})

	It("lets a deleted volume go without its copies once backups are turned off", func() {
		f := newBackupFixture(cached, "deleted-off")
		f.reach(locov1alpha1.VolumeCopySnapshot)
		f.config = VolumeBackupConfig{}
		f.deleteForGood()
		f.expectGone()
	})

	It("deletes the copies of a lost volume with it", func() {
		f := newDisklessFixture(cached, "lost-purge", func(app *locov1alpha1.Placement) {
			app.Spec.VolumeSpec.HadDisk = true
		})
		f.reconcile()
		f.expectProblem("gone from the cluster with its data")
		f.clock.SetTime(nextDailyCopy(f.app).Add(time.Hour))
		f.backUp()
		f.deleteForGood()
		f.reach(locov1alpha1.VolumeCopyPurge)
		f.awaitJob()
		f.finishJob(volumecopy.Result{})
		f.expectGone()
	})

	It("cleans up a running copy after backups are turned off", func() {
		f := newBackupFixture(cached, "turned-off")
		f.reach(locov1alpha1.VolumeCopyUpload)
		f.config = VolumeBackupConfig{}
		f.reach("")
		Expect(f.leftovers()).To(BeEmpty())
	})

	It("fills a new volume with the chosen copy before anything can mount it", func() {
		f := newRestoreFixture(cached, "restored")
		f.reach(locov1alpha1.VolumeCopyRestore)
		f.reconcile()
		f.expectReady(false)
		Expect(f.app.Status.Rollout.Problem).To(BeNil(), "a running restore is no problem")
		job := f.awaitJob()
		Expect(jobEnv(job, volumecopy.EnvRepository)).To(Equal(f.app.Spec.EnvironmentID + "/" + testSourceVolume))
		Expect(jobEnv(job, volumecopy.EnvCopy)).To(Equal(testChosenCopy))
		container := job.Spec.Template.Spec.Containers[0]
		Expect(container.Command).To(ContainElement(string(volumecopy.TaskRestore)))
		Expect(job.Spec.Template.Spec.NodeSelector).To(Equal(map[string]string{
			corev1.LabelOSStable: "linux", corev1.LabelArchStable: "arm64",
		}), "the disk can stay on the Job's node for good, so the volume's apps have to run there")
		Expect(container.VolumeMounts).To(ContainElement(
			corev1.VolumeMount{Name: volumeName, MountPath: volumeCopySource},
		))
		keys := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, f.copyKey(), keys)).To(Succeed())
		want, err := volumecopy.Password(
			backupSecretData[backupEncryptionKey], volumeRepository(f.app, volumecopy.TaskRestore),
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(keys.Data[volumeCopyPassword])).To(Equal(want))

		disk := f.restoreDisk()
		f.finishJob(volumecopy.Result{})
		f.backUp()
		Expect(f.phase()).To(Equal(locov1alpha1.VolumeCopyMove))
		Expect(f.hasClaim()).To(BeFalse())
		f.backUp()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(disk), disk)).To(Succeed())
		Expect(disk.Spec.PersistentVolumeReclaimPolicy).To(Equal(corev1.PersistentVolumeReclaimRetain),
			"the disk has to outlive its first claim")

		Eventually(func() bool {
			f.serveStorage()
			f.backUp()
			return f.hasClaim()
		}).Should(BeTrue())
		Expect(f.leftovers()).To(BeEmpty())
		claim := f.claim()
		Expect(claim.Spec.VolumeName).To(Equal(disk.Name))
		Expect(metav1.IsControlledBy(claim, f.app)).To(BeTrue())
		f.backUp()
		Expect(f.app.Restoring()).To(BeTrue(), "the claim does not have the disk yet")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(disk), disk)).To(Succeed())
		Expect(disk.Spec.ClaimRef.UID).To(Equal(claim.UID))

		f.bind(testGrownSize)
		f.reach("")
		Expect(f.app.Restoring()).To(BeFalse())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(disk), disk)).To(Succeed())
		Expect(disk.Spec.PersistentVolumeReclaimPolicy).To(Equal(corev1.PersistentVolumeReclaimDelete))
		f.reconcile()
		f.expectReady(true)
		// It gets daily copies of its own.
		f.reach(locov1alpha1.VolumeCopySnapshot)
	})

	It("says so when the chosen copy is gone, and when the region has no backups", func() {
		f := newRestoreFixture(cached, "missing-copy")
		f.finishJob(volumecopy.Result{Failure: volumecopy.FailureMissing})
		f.reach("")
		f.reconcile()
		f.expectReady(false)
		f.expectProblem(reasonRestoreMissing)
		Expect(f.leftovers()).To(BeEmpty())
		f.expectRetryAtNextSlot()

		small := newRestoreFixture(cached, "small-disk")
		small.finishJob(volumecopy.Result{Failure: volumecopy.FailureDiskFull})
		small.reach("")
		small.reconcile()
		small.expectProblem(reasonRestoreDiskFull)
		small.expectRetryAtNextSlot()

		off := newRestoreFixture(cached, "restore-off")
		off.config = VolumeBackupConfig{}
		off.clock.SetTime(off.app.CreationTimestamp.Add(time.Minute))
		off.backUp()
		off.reconcile()
		off.expectProblem(reasonBackupSetup)
	})

	It("starts a restore again when its disk is lost on the way to the volume", func() {
		f := newRestoreFixture(cached, "lost-disk")
		disk := f.fillDisk()
		Expect(k8sClient.Delete(ctx, disk)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(disk), disk)).To(Succeed())
		disk.Finalizers = nil
		Expect(k8sClient.Update(ctx, disk)).To(Succeed())
		f.backUp()
		Expect(f.backups().Failure.Reason).To(Equal(reasonRestoreUnfinished))
		f.reach("")
		f.removeClaim()
		f.clock.SetTime(f.clock.Now().Add(volumeCopyRetry))
		f.reach(locov1alpha1.VolumeCopyRestore)
	})

	It("says so when a restored disk cannot be attached, and ends once it can", func() {
		f := newRestoreFixture(cached, "stuck-move")
		f.fillDisk()
		f.clock.SetTime(f.clock.Now().Add(volumeHoldTimeout + time.Minute))
		f.backUp()
		f.reconcile()
		f.expectProblem(reasonRestoreMove)
		f.bind(testVolumeSize)
		f.reach("")
		f.reconcile()
		f.expectReady(true)
	})

	It("does not take another disk for the restored one", func() {
		f := newRestoreFixture(cached, "other-disk")
		f.reach(locov1alpha1.VolumeCopyRestore)
		f.awaitJob()
		disk := f.restoreDisk()
		f.finishJob(volumecopy.Result{})
		f.addClaim("another-disk")
		Eventually(func() []string {
			f.backUp()
			f.serveStorage()
			return f.leftovers()
		}).Should(BeEmpty())
		f.backUp()
		Expect(f.app.Restoring()).To(BeTrue())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(disk), disk)).To(Succeed())
		Expect(disk.Spec.PersistentVolumeReclaimPolicy).To(Equal(corev1.PersistentVolumeReclaimRetain))
		f.clock.SetTime(f.clock.Now().Add(volumeHoldTimeout + time.Minute))
		f.backUp()
		f.reconcile()
		f.expectProblem(reasonRestoreMove)
	})

	It("drops the disk of a volume deleted during its restore, and none of the source's copies", func() {
		f := newRestoreFixture(cached, "restore-deleted")
		f.reach(locov1alpha1.VolumeCopyRestore)
		f.awaitJob()
		disk := f.restoreDisk()
		f.finishJob(volumecopy.Result{})
		f.backUp()
		f.backUp()
		f.deleteForGood()
		f.reach(locov1alpha1.VolumeCopyPurge)
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(disk), disk)).To(Succeed())
		Expect(disk.Spec.PersistentVolumeReclaimPolicy).To(Equal(corev1.PersistentVolumeReclaimDelete))
		Expect(jobEnv(f.awaitJob(), volumecopy.EnvRepository)).
			To(Equal(f.app.Spec.EnvironmentID + "/" + f.app.Spec.ResourceID))
		f.finishJob(volumecopy.Result{})
		f.expectGone()
	})

	It("keeps a volume's copies while another volume is restored from them", func() {
		source := newBackupFixture(cached, "restore-source", func(app *locov1alpha1.Placement) {
			app.Spec.ResourceID = testSourceVolume
		})
		restored := newRestoreFixture(cached, "restore-reader", func(app *locov1alpha1.Placement) {
			app.Namespace, app.Spec.EnvironmentID = source.app.Namespace, source.app.Spec.EnvironmentID
		})
		restored.awaitCache()
		source.reach(locov1alpha1.VolumeCopyUpload)
		source.finishJob(volumecopy.Result{
			Copies: []locov1alpha1.VolumeCopy{{ID: testNewestCopy, Time: runningCopy(source.app).StartedAt}},
			Remove: []string{testChosenCopy},
		})
		source.reach(locov1alpha1.VolumeCopyCleanup)
		source.reach("")

		source.deleteForGood()
		Consistently(func() locov1alpha1.VolumeCopyPhase {
			source.backUp()
			return source.phase()
		}).WithTimeout(300 * time.Millisecond).Should(BeEmpty())
		restored.finishJob(volumecopy.Result{Failure: volumecopy.FailureMissing})
		restored.reach("")
		source.reach(locov1alpha1.VolumeCopyPurge)
	})

	It("starts no service on a volume until its files are restored", func() {
		f := newRestoreFixture(cached, "attached", func(app *locov1alpha1.Placement) {
			app.Name = locov1alpha1.PlacementName(app.Spec.ResourceID)
		})
		service := volumeApp("restore-user")
		service.Namespace, service.Spec.EnvironmentID = f.app.Namespace, f.app.Spec.EnvironmentID
		service.Spec.ServiceSpec.Volume.VolumeID = f.app.Spec.ResourceID
		Expect(k8sClient.Create(ctx, service)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, service))).To(Succeed()) })
		reconcile := func() error {
			_, err := f.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(service)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(service), service)).To(Succeed())
			return k8sClient.Get(ctx, client.ObjectKeyFromObject(service), &appsv1.Deployment{})
		}
		Expect(apierrors.IsNotFound(reconcile())).To(BeTrue())
		Expect(service.Status.ObservedPlacementRevision).To(BeZero(), "the deploy timeout has not begun")
		waiting := f.app.DeepCopy()
		f.finishRestore()
		Expect(restoreMoved(event.UpdateEvent{ObjectOld: waiting, ObjectNew: f.app})).To(BeTrue())
		Expect(restoreMoved(event.UpdateEvent{ObjectOld: f.app, ObjectNew: f.app})).To(BeFalse())
		Expect(f.r.placementsForVolume(ctx, f.app)).To(ConsistOf(
			ctrl.Request{NamespacedName: client.ObjectKeyFromObject(service)},
		))
		Expect(reconcile()).To(Succeed())
	})

	It("waits a moment for a volume that is not on the cluster yet", func() {
		createStorageClass(
			"late-volume", storagev1.VolumeBindingWaitForFirstConsumer, corev1.PersistentVolumeReclaimDelete, true,
		)
		f := newVolumeFixture("late-volume")
		f.reconcile()
		service := volumeApp("early-service")
		service.Namespace, service.Spec.EnvironmentID = f.app.Namespace, f.app.Spec.EnvironmentID
		service.Spec.ServiceSpec.Volume.VolumeID = "01a2d08e-9ca5-7bfc-a4ce-0d2cbc39cdb5"
		Expect(k8sClient.Create(ctx, service)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, service))).To(Succeed()) })
		Expect(f.r.awaitVolume(ctx, service)).To(MatchError(errVolumeExpected))
		clock := f.r.Clock
		f.r.Clock = testingclock.NewFakePassiveClock(time.Now().Add(volumeArrival + time.Second))
		Expect(f.r.awaitVolume(ctx, service)).To(Succeed())
		f.r.Clock = clock

		claim := &corev1.PersistentVolumeClaim{
			Name: locov1alpha1.VolumeClaimName(service.Spec.ServiceSpec.Volume.VolumeID), Namespace: service.Namespace,
			Spec: f.claim().Spec,
		}
		Expect(k8sClient.Create(ctx, claim)).To(Succeed())
		Expect(f.r.awaitVolume(ctx, service)).To(Succeed(), "the volume's disk is there")
	})

	It("reports the size it asked for when the storage driver makes a larger disk", func() {
		f := newRestoreFixture(cached, "rounded-restore")
		f.reach(locov1alpha1.VolumeCopyRestore)
		f.reconcile()
		Expect(f.app.Status.VolumeSize).To(BeEmpty(), "the volume has no disk yet")
		f.awaitJob()
		disk := f.restoreDisk()
		disk.Spec.Capacity[corev1.ResourceStorage] = resource.MustParse("10Gi")
		Expect(k8sClient.Update(ctx, disk)).To(Succeed())
		f.moveDisk()
		f.bind("10Gi")
		f.reach("")
		f.reconcile()
		Expect(f.app.Status.VolumeSize).To(Equal(testVolumeSize))
	})

	It("grows a volume after its restore when its size changed meanwhile", func() {
		f := newRestoreFixture(cached, "grown-restore")
		f.reach(locov1alpha1.VolumeCopyRestore)
		f.awaitJob()
		f.grow()
		f.finishRestore()
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testVolumeSize))
		f.reconcile()
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))

		f.removeClaim()
		f.reconcile()
		f.expectProblem("gone from the cluster with its data")
		Expect(f.hasClaim()).To(BeFalse(), "a restored disk that is lost is not replaced")
	})

	It("does not replace a restored disk that is lost before the volume was ever ready", func() {
		f := newRestoreFixture(cached, "lost-unseen")
		f.finishRestore()
		f.removeClaim()
		f.reconcile()
		f.expectProblem("gone from the cluster with its data")
		Expect(f.hasClaim()).To(BeFalse())
	})

	It("keeps the copy a volume started with", func() {
		f := newRestoreFixture(cached, "fixed-copy")
		f.app.Spec.VolumeSpec.RestoreFrom.BackupID = strings.Repeat("b", 64)
		Expect(k8sClient.Update(ctx, f.app)).To(MatchError(ContainSubstring("cannot change")))
		f.app.Spec.VolumeSpec.RestoreFrom = nil
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed(), "the API drops it once the volume has its files")
		f.app.Spec.VolumeSpec.RestoreFrom = &locov1alpha1.VolumeRestoreSource{
			VolumeID: testSourceVolume, BackupID: testChosenCopy, Platform: "linux/arm64",
		}
		Expect(k8sClient.Update(ctx, f.app)).To(MatchError(ContainSubstring("cannot change")))
	})
})

func awaitNode(cached client.Client, holds func(*corev1.Node) bool) {
	GinkgoHelper()
	Eventually(func() bool {
		node := &corev1.Node{}
		return cached.Get(ctx, client.ObjectKey{Name: testBackupNode}, node) == nil && holds(node)
	}).Should(BeTrue())
}

const testSourceVolume = "0e8f3a52-6a0f-4b8e-9d57-3f1f0c7f2a11"

var testChosenCopy = strings.Repeat("a", 64)

// newRestoreFixture is a new volume that starts with a copy of testSourceVolume.
func newRestoreFixture(
	cached client.Client, name string, changes ...func(*locov1alpha1.Placement),
) *backupFixture {
	GinkgoHelper()
	return newDisklessFixture(cached, name, append(changes, func(app *locov1alpha1.Placement) {
		app.Spec.VolumeSpec.RestoreFrom = &locov1alpha1.VolumeRestoreSource{
			VolumeID: testSourceVolume, BackupID: testChosenCopy, Platform: "linux/arm64",
		}
	})...)
}

// restoreDisk stands in for the storage driver: the restore's claim gets its disk.
func (f *backupFixture) restoreDisk() *corev1.PersistentVolume {
	GinkgoHelper()
	claim := &corev1.PersistentVolumeClaim{}
	Expect(k8sClient.Get(ctx, f.copyKey(), claim)).To(Succeed())
	disk := &corev1.PersistentVolume{
		Name: "restored-" + f.app.Name,
		Spec: corev1.PersistentVolumeSpec{
			Capacity:    corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(testVolumeSize)},
			AccessModes: claim.Spec.AccessModes, StorageClassName: *claim.Spec.StorageClassName,
			PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: testProvisioner, VolumeHandle: claim.Name},
			},
			ClaimRef: &corev1.ObjectReference{Namespace: claim.Namespace, Name: claim.Name, UID: claim.UID},
		},
	}
	Expect(k8sClient.Create(ctx, disk)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, disk))).To(Succeed()) })
	claim.Spec.VolumeName = disk.Name
	Expect(k8sClient.Update(ctx, claim)).To(Succeed())
	return disk
}

// fillDisk runs a restore until the volume's claim names the filled disk.
func (f *backupFixture) fillDisk() *corev1.PersistentVolume {
	GinkgoHelper()
	f.reach(locov1alpha1.VolumeCopyRestore)
	f.awaitJob()
	disk := f.restoreDisk()
	f.moveDisk()
	return disk
}

// moveDisk ends the restore's Job and waits for the volume's claim.
func (f *backupFixture) moveDisk() {
	GinkgoHelper()
	f.finishJob(volumecopy.Result{})
	Eventually(func() bool {
		f.backUp()
		f.serveStorage()
		return f.hasClaim()
	}).Should(BeTrue())
}

// finishRestore runs a restore to its end.
func (f *backupFixture) finishRestore() {
	GinkgoHelper()
	f.fillDisk()
	f.bind(testVolumeSize)
	f.reach("")
	Expect(f.app.Restoring()).To(BeFalse())
}

// addClaim gives the volume a claim that has the disk.
func (f *backupFixture) addClaim(disk string) {
	GinkgoHelper()
	claim := newClaim(volumeClaimKey(f.app), f.r.VolumeStorageClass, resource.MustParse(testVolumeSize))
	claim.Spec.VolumeName = disk
	Expect(k8sClient.Create(ctx, claim)).To(Succeed())
	f.bind(testVolumeSize)
}

// placesInUse waits until the cache has every running copy and counts the ones that hold a place.
func placesInUse(cached client.Client) int {
	GinkgoHelper()
	var used int
	Eventually(func() bool {
		var live, seen locov1alpha1.PlacementList
		Expect(k8sClient.List(ctx, &live)).To(Succeed())
		Expect(cached.List(ctx, &seen, client.MatchingFields{runningCopiesIndex: runningCopiesValue})).To(Succeed())
		running := 0
		used = 0
		for i := range live.Items {
			held := runningCopy(&live.Items[i])
			if held == nil {
				continue
			}
			running++
			if held.Phase != locov1alpha1.VolumeCopyCleanup {
				used++
			}
		}
		return running == len(seen.Items)
	}).Should(BeTrue())
	return used
}

func (f *backupFixture) hasClaim() bool {
	GinkgoHelper()
	err := k8sClient.Get(ctx, volumeClaimKey(f.app), &corev1.PersistentVolumeClaim{})
	Expect(client.IgnoreNotFound(err)).To(Succeed())
	return err == nil
}
