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

// createServer is a node whose volume group has a thin pool of the size with nothing written to it.
func createServer(name, size string) {
	GinkgoHelper()
	labels := nodeTopology(name)
	labels["openebs.io/nodename"] = name
	node := &corev1.Node{Name: name, Labels: labels}
	Expect(k8sClient.Create(ctx, node)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, node))).To(Succeed()) })
	server := &unstructured.Unstructured{Object: map[string]any{
		"volumeGroups": []any{map[string]any{
			"name":      testVolumeGroup,
			"thinPools": []any{map[string]any{"name": "data_thinpool", "size": size, "free": size}},
		}},
	}}
	server.SetGroupVersionKind(volumepool.Nodes.GroupVersion().WithKind("LVMNode"))
	server.SetName(name)
	server.SetNamespace(metav1.NamespaceDefault)
	Expect(k8sClient.Create(ctx, server)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, server))).To(Succeed()) })
}

// createThinDisk is a disk of the class in the server's pool.
func createThinDisk(name, class, server, size string) {
	GinkgoHelper()
	disk := &corev1.PersistentVolume{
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
					{Key: "openebs.io/nodename", Operator: corev1.NodeSelectorOpIn, Values: []string{server}},
				}}},
			}},
		},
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
	createThinDisk(f.claim().Spec.VolumeName, class, server, testVolumeSize)
	f.reconcile()
	return f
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
})
