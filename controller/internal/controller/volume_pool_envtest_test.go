package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/k8sapi/volumepool"
)

const testVolumeGroup = "data"

func createThinClass(name string) {
	GinkgoHelper()
	class := &storagev1.StorageClass{
		Name: name, Provisioner: volumepool.Driver,
		Parameters:        map[string]string{"volgroup": testVolumeGroup, "thinProvision": "yes"},
		VolumeBindingMode: new(storagev1.VolumeBindingWaitForFirstConsumer),
		ReclaimPolicy:     new(corev1.PersistentVolumeReclaimDelete), AllowVolumeExpansion: new(true),
	}
	Expect(k8sClient.Create(ctx, class)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, class))).To(Succeed()) })
}

// thinServer is the driver's report of a server whose volume group has one thin pool.
func thinServer(name, size, free string) *unstructured.Unstructured {
	pool := map[string]any{"name": "data_thinpool", "size": size, "free": free}
	server := &unstructured.Unstructured{Object: map[string]any{
		"volumeGroups": []any{map[string]any{"name": testVolumeGroup, "thinPools": []any{pool}}},
	}}
	server.SetGroupVersionKind(volumepool.Nodes.GroupVersion().WithKind("LVMNode"))
	server.SetName(name)
	server.SetNamespace(metav1.NamespaceDefault)
	return server
}

// thinDisk is a disk of the class in the server's pool.
func thinDisk(name, class, server, size string) *corev1.PersistentVolume {
	return &corev1.PersistentVolume{
		Name: name,
		Spec: corev1.PersistentVolumeSpec{
			Capacity:         corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod},
			StorageClassName: class,
			PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{
				Driver: volumepool.Driver, VolumeHandle: name,
				VolumeAttributes: map[string]string{"openebs.io/volgroup": testVolumeGroup},
			}},
			NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{
					{Key: testServerLabel, Operator: corev1.NodeSelectorOpIn, Values: []string{server}},
				}}},
			}},
		},
	}
}

// createServer is a node whose volume group has a thin pool of the size with nothing written to it.
func createServer(name, size string) {
	GinkgoHelper()
	labels := nodeTopology(name)
	labels[testServerLabel] = name
	node := &corev1.Node{Name: name, Labels: labels}
	Expect(k8sClient.Create(ctx, node)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, node))).To(Succeed()) })
	server := thinServer(name, size, size)
	Expect(k8sClient.Create(ctx, server)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, server))).To(Succeed()) })
}

// createThinDisk creates a thinDisk, bound to its owner if it has one.
func createThinDisk(name, class, server, size string, owner ...client.ObjectKey) {
	GinkgoHelper()
	disk := thinDisk(name, class, server, size)
	for _, claim := range owner {
		disk.Spec.ClaimRef = &corev1.ObjectReference{
			APIVersion: "v1", Kind: claimKind, Namespace: claim.Namespace, Name: claim.Name,
		}
	}
	Expect(k8sClient.Create(ctx, disk)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, disk))).To(Succeed()) })
}

// newThinVolume is a volume of testVolumeSize with a disk in the server's pool, in a region that reserves 10 percent.
func newThinVolume(name, class, server string) *volumeFixture {
	GinkgoHelper()
	f := newVolumeFixture(name)
	f.r.VolumeStorageClass, f.r.VolumeReservePercent = class, 10
	f.reconcile()
	f.bind(testVolumeSize)
	createThinDisk(f.claim().Spec.VolumeName, class, server, testVolumeSize, f.key())
	f.reconcile()
	return f
}

// createClaim is a claim of the size whose disk Kubernetes makes on the server.
func createClaim(key client.ObjectKey, class, server, size string, changes ...func(*corev1.PersistentVolumeClaim)) {
	GinkgoHelper()
	claim := newClaim(key, class, resource.MustParse(size))
	claim.Annotations = map[string]string{annotationSelectedNode: server}
	for _, change := range changes {
		change(claim)
	}
	Expect(k8sClient.Create(ctx, claim)).To(Succeed())
	DeferCleanup(func() {
		claim.Finalizers = nil
		Expect(client.IgnoreNotFound(k8sClient.Update(ctx, claim))).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, claim))).To(Succeed())
	})
}

// earlierClaims is a client whose cache still shows the claims as they were.
type earlierClaims struct {
	client.Client
	claims []corev1.PersistentVolumeClaim
}

func (c earlierClaims) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if claims, ok := list.(*corev1.PersistentVolumeClaimList); ok {
		claims.Items = c.claims
		return nil
	}
	return c.Client.List(ctx, list, opts...)
}

var _ = Describe("Volumes that share a storage pool on each server", func() {
	It("grows a volume only within the pool of its own server", func() {
		createThinClass("pool")
		createServer("pool-full", "10Gi")
		createServer("pool-roomy", "100Gi")
		publishCapacity("pool", "pool-full", "10Gi")
		publishCapacity("pool", "pool-roomy", "100Gi")
		f := newThinVolume("pool", "pool", "pool-full")
		createThinDisk("disk-of-another-app", "pool", "pool-full", "7Gi")

		f.resize("3Gi")
		Expect(f.reconcile().RequeueAfter).To(BeNumerically(">", 0), "no watch reports the freed space")
		f.expectReady(true)
		f.expectProblem("the node that holds the disk has no room to grow it to 3Gi")
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testVolumeSize))

		f.resize(testGrownSize)
		f.reconcile()
		Expect(f.app.Status.Rollout.Problem).To(BeNil())
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))
	})

	It("counts the disk a restore fills before its volume has it, and not the one a backup reads", func() {
		createVolumeNamespace(volumeCopyNamespace, "baseline")
		createThinClass("pool-copies")
		createServer("pool-copies", "10Gi")
		f := newThinVolume("pool-copies", "pool-copies", "pool-copies")
		backup := client.ObjectKey{Namespace: volumeCopyNamespace, Name: "pool-copies-backup"}
		createClaim(backup, "pool-copies", "pool-copies", "5Gi", func(claim *corev1.PersistentVolumeClaim) {
			claim.Spec.DataSource = &corev1.TypedLocalObjectReference{
				APIGroup: new("snapshot.storage.k8s.io"), Kind: snapshotKind, Name: "pool-copies",
			}
		})
		createThinDisk("pool-copies-backup", "pool-copies", "pool-copies", "5Gi", backup)
		restore := client.ObjectKey{Namespace: volumeCopyNamespace, Name: "pool-copies-restore"}
		createClaim(restore, "pool-copies", "pool-copies", "6Gi")
		createThinDisk("pool-copies-restore", "pool-copies", "pool-copies", "6Gi", restore)

		f.resize("4Gi")
		f.reconcile()
		f.expectProblem("has no room to grow it to 4Gi")
		f.resize("3Gi")
		f.reconcile()
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal("3Gi"))
	})

	It("counts a claim whose disk the server is about to make", func() {
		createThinClass("pool-waits")
		createServer("pool-waits", "10Gi")
		f := newThinVolume("pool-waits", "pool-waits", "pool-waits")
		key := client.ObjectKey{Namespace: f.app.Namespace, Name: "volume-next"}
		createClaim(key, "pool-waits", "pool-waits", "6Gi")
		key.Name = "volume-else"
		createClaim(key, "pool-waits", "elsewhere", "9Gi")
		key.Name = "volume-full"
		createClaim(key, "standard", "pool-waits", "9Gi")
		f.resize("4Gi")
		f.reconcile()
		f.expectProblem("has no room to grow it to 4Gi")
		f.resize("3Gi")
		f.reconcile()
		Expect(f.claim().Spec.Resources.Requests.Storage().String()).To(Equal("3Gi"))
	})

	It("counts what another claim asks for beyond its disk after a restart", func() {
		createThinClass("pool-restart")
		createServer("pool-restart", "4Gi")
		first := newThinVolume("pool-restart", "pool-restart", "pool-restart")
		second := newThinVolume("pool-restart-second", "pool-restart", "pool-restart")
		first.grow()
		first.reconcile()
		Expect(first.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))
		second.grow()
		second.reconcile()
		second.expectProblem("has no room to grow it to 2Gi")
	})

	It("counts a grow the cache does not show yet", func() {
		createThinClass("pool-race")
		createServer("pool-race", "4Gi")
		first := newThinVolume("pool-race", "pool-race", "pool-race")
		second := newThinVolume("pool-race-second", "pool-race", "pool-race")
		second.r = first.r
		first.r.Client = earlierClaims{Client: k8sClient, claims: []corev1.PersistentVolumeClaim{
			*first.claim(), *second.claim(),
		}}
		first.grow()
		first.reconcile()
		Expect(first.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))

		second.grow()
		second.reconcile()
		second.expectProblem("has no room to grow it to 2Gi")
		Expect(second.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testVolumeSize))
	})

	DescribeTable("counts a grow of a volume that just got its disk",
		func(name string, cached func(claims ...*corev1.PersistentVolumeClaim) []corev1.PersistentVolumeClaim) {
			createThinClass(name)
			createServer(name, "4Gi")
			first := newThinVolume(name, name, name)
			second := newThinVolume(name+"-second", name, name)
			second.r = first.r
			first.r.Client = earlierClaims{Client: k8sClient, claims: cached(first.claim(), second.claim())}
			first.grow()
			first.reconcile()
			Expect(first.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testGrownSize))

			second.grow()
			second.reconcile()
			second.expectProblem("has no room to grow it to 2Gi")
			Expect(second.claim().Spec.Resources.Requests.Storage().String()).To(Equal(testVolumeSize))
		},
		Entry("while the cache shows the claims without a disk", "pool-unbound",
			func(claims ...*corev1.PersistentVolumeClaim) (cached []corev1.PersistentVolumeClaim) {
				for _, claim := range claims {
					claim.Spec.VolumeName, claim.Status.Phase = "", corev1.ClaimPending
					cached = append(cached, *claim)
				}
				return cached
			}),
		Entry("while the cache has no claims", "pool-uncached",
			func(...*corev1.PersistentVolumeClaim) []corev1.PersistentVolumeClaim { return nil }),
	)
})
