package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/k8sapi/volumepool"
)

const testServerLabel = "openebs.io/nodename"

var errClaimRead = errors.New("the claim cannot be read")

// poolObjects answers the reads of one growth check from memory. It takes every apply and reads back no claim.
// forbidden fails the read of LVM nodes.
type poolObjects struct {
	client.Client
	class     storagev1.StorageClass
	node      corev1.Node
	server    unstructured.Unstructured
	claims    []corev1.PersistentVolumeClaim
	disks     []corev1.PersistentVolume
	forbidden bool
}

func (o *poolObjects) Get(_ context.Context, _ client.ObjectKey, object client.Object, _ ...client.GetOption) error {
	switch object := object.(type) {
	case *corev1.PersistentVolume:
		*object = o.disks[0]
	case *corev1.PersistentVolumeClaim:
		return errClaimRead
	}
	return nil
}

func (*poolObjects) Apply(context.Context, runtime.ApplyConfiguration, ...client.ApplyOption) error {
	return nil
}

func (o *poolObjects) List(_ context.Context, list client.ObjectList, options ...client.ListOption) error {
	var applied client.ListOptions
	applied.ApplyOptions(options)
	switch list := list.(type) {
	case *storagev1.StorageClassList:
		list.Items = []storagev1.StorageClass{o.class}
	case *corev1.NodeList:
		list.Items = []corev1.Node{o.node}
	case *unstructured.UnstructuredList:
		if o.forbidden {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "lvmnodes"}, "", nil)
		}
		list.Items = []unstructured.Unstructured{o.server}
	case *corev1.PersistentVolumeList:
		list.Items = append(list.Items, o.disks...)
	case *corev1.PersistentVolumeClaimList:
		if applied.Namespace == "" {
			list.Items = append(list.Items, o.claims...)
		}
	}
	return nil
}

// newPoolObjects has a full pool on one server and count volumes of 1 GiB on ten servers.
func newPoolObjects(count int) *poolObjects {
	o := &poolObjects{
		class: storagev1.StorageClass{
			Name: "thin", Provisioner: volumepool.Driver,
			Parameters: map[string]string{"volgroup": testVolumeGroup, "thinProvision": "yes"},
		},
		node:   corev1.Node{Name: "server-0", Labels: map[string]string{testServerLabel: "server-0"}},
		server: *thinServer("server-0", testVolumeSize, testVolumeSize),
	}
	size := corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(testVolumeSize)}
	for i := range count {
		id := fmt.Sprintf("01a2d484-2bc4-7e91-a0fa-%012d", i)
		claim := newClaim(client.ObjectKey{
			Namespace: "loco-ws-" + id, Name: locov1alpha1.VolumeClaimName(id),
		}, "thin", size[corev1.ResourceStorage])
		claim.UID, claim.Spec.VolumeName = types.UID(id), "pvc-"+id
		claim.Status.Phase, claim.Status.Capacity = corev1.ClaimBound, size
		o.claims = append(o.claims, *claim)
		disk := thinDisk(claim.Spec.VolumeName, "thin", fmt.Sprintf("server-%d", i%10), testVolumeSize)
		disk.Spec.ClaimRef = &corev1.ObjectReference{Namespace: claim.Namespace, Name: claim.Name}
		o.disks = append(o.disks, *disk)
	}
	return o
}

func TestAReadThatFailsIsNoRefusalToGrow(t *testing.T) {
	objects := newPoolObjects(1)
	objects.forbidden = true
	r := &PlacementReconciler{Client: objects, APIReader: objects}
	_, refusal, err := r.requestGrow(
		t.Context(), &locov1alpha1.Placement{}, &objects.claims[0], resource.MustParse("2Gi"),
	)
	if refusal != "" || !apierrors.IsForbidden(err) {
		t.Errorf("refusal = %q, error = %v; want the read's error alone", refusal, err)
	}
}

func TestAGrowIsRememberedWhenItsClaimCannotBeReadBack(t *testing.T) {
	objects := newPoolObjects(1)
	objects.server = *thinServer("server-0", "10Gi", "10Gi")
	r := &PlacementReconciler{Client: objects, APIReader: objects}
	app := &locov1alpha1.Placement{
		Spec: locov1alpha1.PlacementSpec{VolumeSpec: &locov1alpha1.VolumeSpec{Size: testGrownSize}},
	}
	claim := &objects.claims[0]
	_, _, err := r.requestGrow(t.Context(), app, claim, resource.MustParse(testGrownSize))
	if !errors.Is(err, errClaimRead) {
		t.Fatalf("error = %v, want %v", err, errClaimRead)
	}
	if granted := r.volumeGrows.granted[claim.Spec.VolumeName]; granted != 2<<30 {
		t.Errorf("granted = %d, want 2 GiB", granted)
	}
}

func TestAGrantIsKeptUntilTheCacheShowsIt(t *testing.T) {
	objects := newPoolObjects(2)
	r := &PlacementReconciler{Client: objects, APIReader: objects}
	behind, shown := objects.disks[0].Name, objects.disks[1].Name
	r.volumeGrows.record(behind, 2<<30)
	r.volumeGrows.record(shown, 1<<30)
	r.volumeGrows.record("deleted", 2<<30)
	if _, err := r.countDisks(t.Context(), []storagev1.StorageClass{objects.class}); err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{behind: 2 << 30}; !maps.Equal(r.volumeGrows.granted, want) {
		t.Errorf("granted = %v, want %v", r.volumeGrows.granted, want)
	}
}

// BenchmarkRefusedGrow is one growth check that finds no room, without the time of its reads from the API server.
func BenchmarkRefusedGrow(b *testing.B) {
	for _, disks := range []int{1000, 10000, 100000} {
		b.Run(fmt.Sprintf("disks=%d", disks), func(b *testing.B) {
			objects := newPoolObjects(disks)
			r := &PlacementReconciler{Client: objects, APIReader: objects}
			b.ReportAllocs()
			for b.Loop() {
				_, refusal, err := r.requestGrow(
					b.Context(), &locov1alpha1.Placement{}, &objects.claims[0], resource.MustParse("2Gi"),
				)
				if err != nil || refusal != detailVolumeGrowNoRoom {
					b.Fatalf("refusal = %q, error = %v", refusal, err)
				}
			}
		})
	}
}
