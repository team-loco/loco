package controller

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus/testutil"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	testingclock "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testRootSecret = "test-object-store-root"
	// testBucketEvents holds the size check's queued buckets in tests; the envtest namespace holds fewer.
	testBucketEvents = 64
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
	return newBucketFixtureFor(name, "bucket-"+name)
}

// newBucketFixtureFor is a bucket Placement named for name that holds the bucket bucket.
func newBucketFixtureFor(name, bucket string) *bucketFixture {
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
				BucketName:   bucket,
				QuotaBytes:   1 << 30,
				ExpiryRules:  []locov1alpha1.BucketExpiryRule{{Prefix: "tmp/", Days: 7}},
				EnvSecretRef: &locov1alpha1.EnvSecretRef{Name: "env-" + placementID, Revision: 1},
			},
		},
	}
	Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
	Expect(k8sClient.Create(ctx, app)).To(Succeed())

	staged := &corev1.Secret{
		Name: "env-" + placementID, Namespace: testNamespace,
		Labels: map[string]string{
			locov1alpha1.KeyPlacementID:       placementID,
			locov1alpha1.KeyPlacementRevision: "1",
		},
		Data: map[string][]byte{
			locov1alpha1.BucketAccessKeyID:             []byte(testCurrentKey + "-" + name),
			locov1alpha1.BucketSecretAccessKey:         []byte("current-secret"),
			locov1alpha1.BucketPreviousAccessKeyID:     []byte("previous-" + name),
			locov1alpha1.BucketPreviousSecretAccessKey: []byte("previous-secret"),
			locov1alpha1.BucketPreviousKeysExpireAt:    []byte(bucketStart.Add(2 * time.Minute).Format(time.RFC3339)),
		},
	}
	Expect(k8sClient.Create(ctx, staged)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, staged))).To(Succeed()) })
	ensureTestRootSecret()

	fake, endpoint := newFakeRustFS(GinkgoTB())
	clock := testingclock.NewFakePassiveClock(bucketStart)
	r := &PlacementReconciler{
		LocoNamespace: testNamespace, Client: k8sClient, APIReader: k8sClient, Scheme: k8sClient.Scheme(),
		Gateway: testGateway, Telemetry: testTelemetry(), Clock: clock, HealthyAfter: time.Minute,
		ObjectStore: ObjectStoreConfig{
			Endpoint: endpoint, RootSecret: testRootSecret, Region: testRegion, HTTP: NewObjectStoreHTTP(),
			UsageInterval: 5 * time.Minute,
		},
		bucketEvents: make(chan event.GenericEvent, testBucketEvents),
	}
	f := &bucketFixture{app: app, r: r, fake: fake, clock: clock}
	DeferCleanup(func() { f.delete() })
	return f
}

// ensureTestRootSecret holds the root keys the fake pool accepts.
func ensureTestRootSecret() {
	GinkgoHelper()
	root := &corev1.Secret{
		Name: testRootSecret, Namespace: testNamespace,
		Data: map[string][]byte{rootAccessKey: []byte(fakeRootAccessKey), rootSecretKey: []byte(fakeRootSecretKey)},
	}
	Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, root))).To(Succeed())
}

func (f *bucketFixture) reconcile() (ctrl.Result, error) {
	result, err := f.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f.app)})
	if getErr := k8sClient.Get(ctx, client.ObjectKeyFromObject(f.app), f.app); !apierrors.IsNotFound(getErr) {
		Expect(getErr).NotTo(HaveOccurred())
	}
	return result, err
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

var _ = Describe("Bucket placements", func() {
	It("sets the bucket up in the shared pool and reports it ready, with no workload of its own", func() {
		f := newBucketFixture("objects")
		result, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(2*time.Minute), "the previous keys expire in two minutes")
		rollout := f.app.Status.Rollout
		Expect(rollout.Available).To(BeTrue())
		Expect(rollout.Healthy).To(BeTrue())
		Expect(rollout.DeployedRevision).To(BeEquivalentTo(1))
		Expect(rollout.Problem).To(BeNil())
		Expect(rollout.DesiredReplicas).To(BeEquivalentTo(1))
		Expect(f.app.Status.ReadyReplicas).To(BeEquivalentTo(1))
		Expect(f.app.Finalizers).To(ContainElement(locov1alpha1.FinalizerBucketCleanup))

		state := f.fake.state()
		bucket := f.app.Spec.BucketSpec.BucketName
		Expect(state.groups[bucketPolicy(bucket)].policy).To(Equal(bucketPolicy(bucket)))
		Expect(state.buckets[bucket].lifecycle).To(ContainSubstring("<Prefix>tmp/</Prefix>"))
		Expect(state.groups[bucketPolicy(bucket)].members).To(ConsistOf("current-objects", "previous-objects"))

		var sets appsv1.StatefulSetList
		Expect(k8sClient.List(ctx, &sets, client.InNamespace(f.app.Namespace))).To(Succeed())
		Expect(sets.Items).To(BeEmpty())
		var services corev1.ServiceList
		Expect(k8sClient.List(ctx, &services, client.InNamespace(f.app.Namespace))).To(Succeed())
		Expect(services.Items).To(BeEmpty())

		f.clock.SetTime(bucketStart.Add(2 * time.Minute))
		result, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(And(BeNumerically(">", 0), BeNumerically("<=", bucketRepairPeriod)))
		Expect(f.fake.state().groups[bucketPolicy(bucket)].members).To(ConsistOf("current-objects"))
		Expect(f.fake.state().users).NotTo(HaveKey("previous-objects"))
	})

	It("leaves the pool alone until the spec changes or a repair falls due", func() {
		f := newBucketFixture("quiet")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		f.fake.takeCalls()

		secretReads := &secretReadCounter{Reader: k8sClient}
		f.r.APIReader = secretReads
		f.clock.SetTime(bucketStart.Add(time.Minute))
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.fake.takeCalls()).To(BeEmpty())
		Expect(secretReads.reads).To(BeZero(), "a bucket with nothing due reads no Secret")
		f.r.APIReader = k8sClient

		f.app.Spec.BucketSpec.ExpiryRules = []locov1alpha1.BucketExpiryRule{{Prefix: "exports/", Days: 30}}
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.fake.state().buckets[f.app.Spec.BucketSpec.BucketName].lifecycle).
			To(ContainSubstring("<Prefix>exports/</Prefix>"))
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(2))
	})

	It("revokes keys that expired while the controller was down, at its first look", func() {
		f := newBucketFixture("restart")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		group := bucketPolicy(f.app.Spec.BucketSpec.BucketName)
		Expect(f.fake.state().groups[group].members).To(ContainElement("previous-restart"))
		// The controller stops before the previous keys expire and starts after the bucket's next repair slot.
		restart := func() {
			f.r.bucketSyncs = bucketSchedule{}
			f.clock.SetTime(f.clock.Now().Add(bucketRepairPeriod + time.Hour))
			result, err := f.reconcile()
			Expect(err).NotTo(HaveOccurred())
			f.clock.SetTime(f.clock.Now().Add(result.RequeueAfter))
			f.fake.takeCalls()
			_, err = f.reconcile()
			Expect(err).NotTo(HaveOccurred())
		}

		restart()
		Expect(f.fake.state().groups[group].members).To(ConsistOf("current-restart"))
		Expect(f.fake.state().users).NotTo(HaveKey("previous-restart"))

		restart()
		Expect(f.fake.takeCalls()).
			To(Equal([]string{"GET group"}), "a first look with nothing to revoke only reads the group")
	})

	It("lets one of two placements that name one new bucket claim it", func() {
		first := newBucketFixtureFor("claima", "bucket-claimed")
		second := newBucketFixtureFor("claimb", "bucket-claimed")
		second.r, second.fake = first.r, first.fake
		reached, release := first.fake.pauseTagWrite()
		DeferCleanup(release)
		reconcileAsync := func(f *bucketFixture) <-chan struct{} {
			done := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				defer close(done)
				_, err := f.reconcile()
				Expect(err).NotTo(HaveOccurred())
			}()
			return done
		}

		firstDone := reconcileAsync(first)
		Eventually(reached).Should(BeClosed())
		secondDone := reconcileAsync(second)
		// Without the name's lock the second claim finishes while the first waits to tag the bucket.
		select {
		case <-secondDone:
		case <-time.After(500 * time.Millisecond):
		}
		release()
		Eventually(firstDone).Should(BeClosed())
		Eventually(secondDone).Should(BeClosed())

		Expect(first.app.Status.Rollout.Available).To(BeTrue())
		Expect(second.app.Status.Rollout.Available).To(BeFalse())
		Expect(second.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemConfigError))
		Expect(first.fake.state().groups[bucketPolicy("bucket-claimed")].members).
			To(ConsistOf("current-claima", "previous-claima"))
	})

	It("keeps a set-up bucket available through a failed repair, and a new one unavailable", func() {
		f := newBucketFixture("repair")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())

		f.fake.setFailing("PUT bucket", true)
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		result, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(bucketRetry))
		rollout := f.app.Status.Rollout
		Expect(rollout.Available).To(BeFalse(), "revision 2 never reached the pool")
		Expect(f.app.Status.ReadyReplicas).To(BeZero())
		Expect(rollout.DesiredReplicas).To(BeEquivalentTo(1))
		Expect(rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemReconcileFailed))
		Expect(rollout.Problem.Detail).To(Equal("failed to set up bucket: create bucket: rustfs answered 503 SlowDown"))

		f.fake.setFailing("PUT bucket", false)
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.app.Status.Rollout.Available).To(BeTrue())
		Expect(f.app.Status.Rollout.Problem).To(BeNil())

		f.fake.setFailing("PUT bucket?lifecycle", true)
		f.clock.SetTime(bucketStart.Add(bucketRepairPeriod))
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		rollout = f.app.Status.Rollout
		Expect(rollout.Available).To(BeTrue(), "the pool still serves revision 2 while its repair fails")
		Expect(f.app.Status.ReadyReplicas).To(BeEquivalentTo(1))
		Expect(rollout.Problem.Detail).
			To(Equal("failed to set up bucket: set expiry rules: rustfs answered 503 SlowDown"))
	})

	It("deletes the bucket's data, keys and policy with the placement and leaves other buckets alone", func() {
		kept := newBucketFixture("kept")
		gone := newBucketFixture("gone")
		gone.r = kept.r
		gone.fake = kept.fake
		for _, f := range []*bucketFixture{kept, gone} {
			_, err := f.reconcile()
			Expect(err).NotTo(HaveOccurred())
		}

		gone.delete()
		state := kept.fake.state()
		Expect(state.buckets).NotTo(HaveKey("bucket-gone"))
		Expect(state.users).NotTo(HaveKey("current-gone"))
		Expect(state.groups).NotTo(HaveKey(bucketPolicy("bucket-gone")))
		Expect(state.policies).NotTo(HaveKey(bucketPolicy("bucket-gone")))
		Expect(state.policies).NotTo(HaveKey(pausedPolicy("bucket-gone")))
		Expect(state.buckets).To(HaveKey("bucket-kept"))
		Expect(state.users).To(HaveKey("current-kept"))
		Expect(state.groups[bucketPolicy("bucket-kept")].members).To(ConsistOf("current-kept", "previous-kept"))
	})

	It("refuses a bucket name that holds another resource's bucket, and leaves that bucket whole", func() {
		owner := newBucketFixture("owner")
		_, err := owner.reconcile()
		Expect(err).NotTo(HaveOccurred())
		intruder := newBucketFixtureFor("intruder", "bucket-owner")
		intruder.r, intruder.fake = owner.r, owner.fake
		owner.fake.takeCalls()

		_, err = intruder.reconcile()
		Expect(err).NotTo(HaveOccurred())
		problem := intruder.app.Status.Rollout.Problem
		Expect(problem.Reason).To(Equal(locov1alpha1.ProblemConfigError))
		Expect(problem.Detail).To(Equal(`bucket name "bucket-owner" holds another resource's bucket`))
		Expect(intruder.app.Status.Rollout.Available).To(BeFalse())
		Expect(owner.fake.state().users).NotTo(HaveKey("current-intruder"))

		intruder.delete()
		state := owner.fake.state()
		Expect(state.buckets).To(HaveKey("bucket-owner"))
		Expect(state.groups[bucketPolicy("bucket-owner")].members).To(ConsistOf("current-owner", "previous-owner"))
	})

	It("keeps a deleted bucket's finalizer while the cluster has no object store", func() {
		f := newBucketFixture("storeoff")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		endpoint := f.r.ObjectStore
		f.r.ObjectStore = ObjectStoreConfig{}
		Expect(k8sClient.Delete(ctx, f.app)).To(Succeed())
		_, err = f.reconcile()
		Expect(errors.Is(err, reconcile.TerminalError(nil))).To(BeTrue())
		Expect(f.app.Finalizers).To(ContainElement(locov1alpha1.FinalizerBucketCleanup))
		Expect(f.app.Status.Rollout.Problem.Detail).
			To(Equal("cannot delete the bucket: " + errNoObjectStore.Error()))
		Expect(f.fake.state().buckets).To(HaveKey("bucket-storeoff"))
		f.r.ObjectStore = endpoint
	})

	It("keeps the finalizer of a bucket whose first sync failed until the object store returns", func() {
		f := newBucketFixture("firstfailed")
		f.fake.setFailing("PUT set-user-or-group-policy", true)
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeZero())
		Expect(f.fake.state().buckets).To(HaveKey("bucket-firstfailed"))
		Expect(f.fake.state().users).To(HaveKey(testCurrentKey + "-firstfailed"))
		endpoint := f.r.ObjectStore
		f.r.ObjectStore = ObjectStoreConfig{}
		Expect(k8sClient.Delete(ctx, f.app)).To(Succeed())
		_, err = f.reconcile()
		Expect(errors.Is(err, reconcile.TerminalError(nil))).To(BeTrue())
		Expect(f.app.Finalizers).To(ContainElement(locov1alpha1.FinalizerBucketCleanup))

		f.r.ObjectStore = endpoint
		f.delete()
		state := f.fake.state()
		Expect(state.buckets).NotTo(HaveKey("bucket-firstfailed"))
		Expect(state.users).NotTo(HaveKey(testCurrentKey + "-firstfailed"))
	})

	It("gives an environment of buckets alone no network policies", func() {
		f := newBucketFixture("policyless")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		_, err = f.r.reconcileEnvironment(ctx, ctrl.Request{Name: f.app.Namespace})
		Expect(err).NotTo(HaveOccurred())
		var policies networkingv1.NetworkPolicyList
		Expect(k8sClient.List(ctx, &policies, client.InNamespace(f.app.Namespace))).To(Succeed())
		Expect(policies.Items).To(BeEmpty())
	})

	It("generates the pool's root keys once", func() {
		r := &PlacementReconciler{
			LocoNamespace: testNamespace, Client: k8sClient, APIReader: k8sClient,
			ObjectStore: ObjectStoreConfig{Endpoint: "http://pool", RootSecret: "generated-root", Region: testRegion},
		}
		Expect(r.ensureObjectStoreRoot(ctx)).To(Succeed())
		root := &corev1.Secret{}
		rootKey := client.ObjectKey{Namespace: testNamespace, Name: "generated-root"}
		Expect(k8sClient.Get(ctx, rootKey, root)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, root)).To(Succeed()) })
		Expect(root.Data[rootAccessKey]).To(HaveLen(20))
		Expect(root.Data[rootSecretKey]).To(HaveLen(40))
		Expect(root.Data[rootMasterKey]).To(HaveLen(64))

		Expect(r.ensureObjectStoreRoot(ctx)).To(Succeed())
		again := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(root), again)).To(Succeed())
		Expect(again.Data).To(Equal(root.Data))
		Expect(again.OwnerReferences).To(BeEmpty(), "the pool's keys belong to no bucket")
	})
})

var _ = Describe("Bucket size limits", func() {
	// checkSizes runs one size check and returns the names of the Placements it queued.
	checkSizes := func(r *PlacementReconciler) []string {
		GinkgoHelper()
		Expect(r.checkBucketSizes(ctx)).To(Succeed())
		var queued []string
		for len(r.bucketEvents) > 0 {
			queued = append(queued, (<-r.bucketEvents).Object.GetName())
		}
		return queued
	}

	It("pauses a bucket's writes at its limit and resumes them under it, changing only that bucket", func() {
		full := newBucketFixture("full")
		under := newBucketFixture("under")
		under.r, under.fake = full.r, full.fake
		for _, f := range []*bucketFixture{full, under} {
			_, err := f.reconcile()
			Expect(err).NotTo(HaveOccurred())
		}
		bucket := full.app.Spec.BucketSpec.BucketName
		full.fake.setSize(bucket, full.app.Spec.BucketSpec.QuotaBytes)
		full.fake.setSize(under.app.Spec.BucketSpec.BucketName, 1)
		full.fake.takeCalls()

		Expect(checkSizes(full.r)).To(ConsistOf(full.app.Name), "only the bucket that crossed its limit")
		Expect(full.fake.takeCalls()).To(Equal([]string{usageCall}))
		full.clock.SetTime(bucketStart.Add(time.Minute))
		_, err := full.reconcile()
		Expect(err).NotTo(HaveOccurred())
		full.fake.takeCalls()
		Expect(full.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(pausedPolicy(bucket)))
		rollout := full.app.Status.Rollout
		Expect(rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemBucketFull))
		Expect(rollout.Problem.Detail).To(Equal("The bucket stores its limit of 1Gi or more."))
		Expect(rollout.Available).To(BeTrue(), "reads and deletes still work")
		Expect(rollout.Healthy).To(BeTrue())
		Expect(rollout.DesiredReplicas).To(BeEquivalentTo(1))
		Expect(full.app.Status.ReadyReplicas).To(BeEquivalentTo(1), "a paused bucket is still served")

		Expect(checkSizes(full.r)).To(BeEmpty(), "a paused bucket still over its limit needs nothing")
		_, err = full.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(full.fake.takeCalls()).To(Equal([]string{usageCall}))

		full.fake.setSize(bucket, full.app.Spec.BucketSpec.QuotaBytes-1)
		Expect(checkSizes(full.r)).To(ConsistOf(full.app.Name))
		_, err = full.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(full.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(bucketPolicy(bucket)))
		Expect(full.app.Status.Rollout.Problem).To(BeNil())
		Expect(full.fake.state().groups[bucketPolicy(under.app.Spec.BucketSpec.BucketName)].policy).
			To(Equal(bucketPolicy(under.app.Spec.BucketSpec.BucketName)))
	})

	It("keeps a paused bucket paused through a sync that runs before the pool counted it again", func() {
		f := newBucketFixture("resync")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		bucket := f.app.Spec.BucketSpec.BucketName
		f.fake.setSize(bucket, f.app.Spec.BucketSpec.QuotaBytes)
		checkSizes(f.r)
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemBucketFull))
		since := f.app.Status.Rollout.Problem.Since

		f.fake.setSize(bucket, -1)
		checkSizes(f.r)
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(2))
		Expect(f.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(pausedPolicy(bucket)))
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemBucketFull))
		Expect(f.app.Status.Rollout.Problem.Since.Equal(since)).To(BeTrue(), "the pause keeps its start")
		Expect(f.app.Status.ReadyReplicas).To(BeEquivalentTo(1), "a synced paused bucket is still served")
	})

	It("pauses a bucket's writes for its organization's limit and resumes them when the limit lifts", func() {
		f := newBucketFixture("org-full")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		bucket := f.app.Spec.BucketSpec.BucketName

		f.app.Spec.BucketSpec.OrgStorageFull = true
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(pausedPolicy(bucket)),
			"no usage read is needed to pause for the organization")
		problem := f.app.Status.Rollout.Problem
		Expect(problem.Reason).To(Equal(locov1alpha1.ProblemOrgStorageFull))
		Expect(problem.Detail).To(Equal("The organization's buckets together store its bucket storage limit or more."))
		Expect(f.app.Status.Rollout.Available).To(BeTrue(), "reads and deletes still work")

		f.app.Spec.BucketSpec.OrgStorageFull = false
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "3"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(bucketPolicy(bucket)),
			"the bucket's own limit pauses it only after a usage read counts it")
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
	})

	It("keeps a bucket over its own limit paused when its organization's pause lifts before a fresh read", func() {
		f := newBucketFixture("org-and-own")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		bucket := f.app.Spec.BucketSpec.BucketName
		f.fake.setSize(bucket, f.app.Spec.BucketSpec.QuotaBytes)
		checkSizes(f.r)

		f.app.Spec.BucketSpec.OrgStorageFull = true
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemOrgStorageFull))

		f.clock.SetTime(bucketStart.Add(bucketUsageMinAge + time.Hour))
		f.app.Spec.BucketSpec.OrgStorageFull = false
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "3"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(pausedPolicy(bucket)),
			"the last size the controller holds is at the bucket's own limit")
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemBucketFull))
	})

	It("never pauses a bucket without a limit of its own, whatever it stores", func() {
		f := newBucketFixture("unlimited")
		f.app.Spec.BucketSpec.QuotaBytes = 0
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		bucket := f.app.Spec.BucketSpec.BucketName
		f.fake.setSize(bucket, 1<<50)
		Expect(checkSizes(f.r)).To(BeEmpty())
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(bucketPolicy(bucket)))
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
	})

	It("keeps a paused bucket paused through an empty usage read and a controller restart", func() {
		f := newBucketFixture("restart")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		bucket := f.app.Spec.BucketSpec.BucketName
		f.fake.setSize(bucket, f.app.Spec.BucketSpec.QuotaBytes)
		checkSizes(f.r)
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(pausedPolicy(bucket)))

		f.fake.setSize(bucket, -1)
		Expect(checkSizes(f.r)).To(BeEmpty(), "an empty usage read changes no bucket")
		f.r = &PlacementReconciler{
			LocoNamespace: f.r.LocoNamespace, Client: k8sClient, APIReader: k8sClient, Scheme: k8sClient.Scheme(),
			Gateway: testGateway, Telemetry: testTelemetry(), Clock: f.clock, HealthyAfter: time.Minute,
			ObjectStore: f.r.ObjectStore, bucketEvents: make(chan event.GenericEvent, testBucketEvents),
		}
		Expect(checkSizes(f.r)).To(BeEmpty())
		f.app.Annotations[locov1alpha1.KeyPlacementRevision] = "2"
		Expect(k8sClient.Update(ctx, f.app)).To(Succeed())
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.app.Status.Rollout.DeployedRevision).To(BeEquivalentTo(2), "the restarted controller synced")
		Expect(f.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(pausedPolicy(bucket)))
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemBucketFull))
	})

	It("changes no bucket on sizes the pool counted longer ago than twice its longest pass", func() {
		f := newBucketFixture("stale")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		bucket := f.app.Spec.BucketSpec.BucketName
		f.fake.setSize(bucket, f.app.Spec.BucketSpec.QuotaBytes)
		f.clock.SetTime(bucketStart.Add(bucketUsageMinAge + time.Minute))
		stale := testutil.ToFloat64(usageReads.WithLabelValues(usageReadStale))
		Expect(f.r.checkBucketSizes(ctx)).To(MatchError(ContainSubstring("the pool last counted bucket sizes at")))
		Expect(f.r.bucketEvents).To(BeEmpty())
		Expect(testutil.ToFloat64(usageReads.WithLabelValues(usageReadStale))).To(Equal(stale + 1))
		Expect(f.r.bucketUsage.writes(f.app.Spec.BucketSpec, f.clock.Now())).To(Equal(writesUnknown))

		f.fake.setCounted(f.clock.Now())
		Expect(checkSizes(f.r)).To(ConsistOf(f.app.Name))
	})

	It("starts a bucket created again under a deleted bucket's name with writes", func() {
		first := newBucketFixtureFor("first", "bucket-reused")
		_, err := first.reconcile()
		Expect(err).NotTo(HaveOccurred())
		first.fake.setSize("bucket-reused", first.app.Spec.BucketSpec.QuotaBytes)
		checkSizes(first.r)
		_, err = first.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(first.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemBucketFull))
		first.delete()

		second := newBucketFixtureFor("second", "bucket-reused")
		second.r, second.fake = first.r, first.fake
		_, err = second.reconcile()
		Expect(err).NotTo(HaveOccurred())
		group := second.fake.state().groups[bucketPolicy("bucket-reused")]
		Expect(group.policy).To(Equal(bucketPolicy("bucket-reused")))
		Expect(second.app.Status.Rollout.Problem).To(BeNil())
	})

	It("never changes the policy of a bucket another resource took over", func() {
		f := newBucketFixture("takenover")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		bucket := f.app.Spec.BucketSpec.BucketName
		f.fake.putBucket(bucket, testOtherOwner, 1)
		f.fake.setSize(bucket, f.app.Spec.BucketSpec.QuotaBytes)
		Expect(checkSizes(f.r)).To(ConsistOf(f.app.Name))
		f.fake.takeCalls()
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.fake.takeCalls()).NotTo(ContainElement("PUT set-user-or-group-policy"))
		Expect(f.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(bucketPolicy(bucket)))
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemConfigError))
	})

	It("pauses writes on a failing bucket once its repair succeeds", func() {
		f := newBucketFixture("failing")
		_, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		bucket := f.app.Spec.BucketSpec.BucketName
		f.fake.setFailing("PUT set-user-or-group-policy", true)
		f.fake.setSize(bucket, f.app.Spec.BucketSpec.QuotaBytes)
		Expect(checkSizes(f.r)).To(ConsistOf(f.app.Name))
		result, err := f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(bucketRetry))
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemReconcileFailed))

		f.fake.setFailing("PUT set-user-or-group-policy", false)
		_, err = f.reconcile()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.fake.state().groups[bucketPolicy(bucket)].policy).To(Equal(pausedPolicy(bucket)))
		Expect(f.app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemBucketFull))
		Expect(f.app.Status.Rollout.Available).To(BeTrue())
	})
})

var _ = Describe("Bucket Placement", func() {
	bucket := func(name string) *locov1alpha1.Placement {
		return &locov1alpha1.Placement{
			Name:      name,
			Namespace: testNamespace,
			Spec: locov1alpha1.PlacementSpec{
				PlacementID: "p-" + name, Type: locov1alpha1.ResourceTypeBucket, Region: testRegion,
				ResourceID: name, WorkspaceID: "ws", EnvironmentID: "env-" + name,
				BucketSpec: &locov1alpha1.BucketSpec{BucketName: name, QuotaBytes: 1 << 30},
			},
		}
	}

	It("records a config error and takes no finalizer on a cluster without an object store", func() {
		app := bucket("bucket-unsupported")
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		r := &PlacementReconciler{
			Client:    k8sClient,
			APIReader: k8sClient,
			Scheme:    k8sClient.Scheme(),
			Telemetry: testTelemetry(),
			Gateway:   testGateway,
		}
		key := client.ObjectKeyFromObject(app)

		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(errors.Is(err, reconcile.TerminalError(nil))).To(BeTrue())
		Expect(k8sClient.Get(ctx, key, app)).To(Succeed())
		Expect(app.Status.Rollout.Problem.Reason).To(Equal(locov1alpha1.ProblemConfigError))
		Expect(app.Status.Rollout.Problem.Detail).To(Equal(errNoObjectStore.Error()))
		Expect(app.Finalizers).To(BeEmpty())
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
	})

	It("keeps a bucket's name", func() {
		app := bucket("bucket-rename")
		Expect(ensureTestNamespace(ctx, k8sClient, app)).To(Succeed())
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		app.Spec.BucketSpec.BucketName = "bucket-renamed"
		Expect(k8sClient.Update(ctx, app)).To(MatchError(ContainSubstring("bucketName is immutable")))
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
	})

	It("refuses a disk on a bucket and a service without one", func() {
		withDisk := bucket("bucket-disk")
		withDisk.Spec.Disk = testDisk
		Expect(ensureTestNamespace(ctx, k8sClient, withDisk)).To(Succeed())
		Expect(k8sClient.Create(ctx, withDisk)).To(MatchError(ContainSubstring("a bucket takes no disk")))

		diskless := isolationTestPlacement("bucket-disk", "service-diskless")
		diskless.Spec.Disk = ""
		Expect(ensureTestNamespace(ctx, k8sClient, diskless)).To(Succeed())
		Expect(k8sClient.Create(ctx, diskless)).To(MatchError(ContainSubstring("every other type needs one")))
	})
})

// secretReadCounter counts the Secrets read through it.
type secretReadCounter struct {
	client.Reader
	reads int
}

func (c *secretReadCounter) Get(
	ctx context.Context,
	key client.ObjectKey,
	obj client.Object,
	opts ...client.GetOption,
) error {
	if _, ok := obj.(*corev1.Secret); ok {
		c.reads++
	}
	return c.Reader.Get(ctx, key, obj, opts...)
}
