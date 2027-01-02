package cluster

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	lvmDriver      = "local.csi.openebs.io"
	lvmServerKey   = "openebs.io/nodename"
	lvmGroupKey    = "openebs.io/volgroup"
	thinPoolSuffix = "_thinpool"
	wholePercent   = 100
)

var lvmNodes = schema.GroupVersionResource{Group: "local.openebs.io", Version: "v1alpha1", Resource: "lvmnodes"}

var errNoStorageClass = errors.New("the storage class does not exist")

// lvmNode is the part of an OpenEBS LVMNode that says what one server's thin pools hold.
type lvmNode struct {
	VolumeGroups []struct {
		Name      string `json:"name"`
		ThinPools []struct {
			Name string            `json:"name"`
			Size resource.Quantity `json:"size"`
			Free resource.Quantity `json:"free"`
		} `json:"thinPools"`
	} `json:"volumeGroups"`
}

// thinClass is a storage class whose volumes take space from a pool as files are written.
type thinClass struct{ groups *regexp.Regexp }

// readThinClass is nil for a class that reserves a volume's full size. The driver ignores the case of parameter
// names.
func readThinClass(class *storagev1.StorageClass) (*thinClass, error) {
	parameters := make(map[string]string, len(class.Parameters))
	for name, value := range class.Parameters {
		parameters[strings.ToLower(name)] = value
	}
	if class.Provisioner != lvmDriver || parameters["thinprovision"] != "yes" {
		return nil, nil //nolint:nilnil // Most classes have no pool.
	}
	pattern := parameters["vgpattern"]
	if group, named := parameters["volgroup"]; named {
		pattern = "^" + group + "$"
	}
	groups, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("read the volume groups of storage class %s: %w", class.Name, err)
	}
	return &thinClass{groups: groups}, nil
}

// poolName names the one pool the driver uses in a volume group. Versions up to 1.10.1 ignore thinPoolName.
func poolName(group string) string {
	return group + "/" + group + thinPoolSuffix
}

// serverPool names one pool on one server.
type serverPool struct{ server, pool string }

// volumePools reads the pools of the class and what their volumes were promised.
func (i *Inspector) volumePools(
	ctx context.Context, class *storagev1.StorageClass, thin *thinClass, classes []storagev1.StorageClass,
) (*agentv1.VolumePools, error) {
	nodes, err := i.volumes.nodes.Resource(lvmNodes).List(ctx, metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		return nil, fmt.Errorf("list LVM nodes: %w", err)
	}
	promised, placed, err := i.promises(ctx, classes)
	if err != nil {
		return nil, err
	}
	open := i.capacity.nodes.openPlaces()
	report := &agentv1.VolumePools{PlacedBytes: placed}
	for idx := range nodes.Items {
		server := nodes.Items[idx].GetName()
		pools, err := readPools(&nodes.Items[idx], thin)
		if err != nil {
			return nil, err
		}
		place, takesVolumes := open[server]
		takesVolumes = takesVolumes && allowsPlace(class.AllowedTopologies, place)
		for _, pool := range pools {
			pool.PromisedBytes = promised[serverPool{server, pool.GetName()}]
			pool.ReserveBytes = pool.GetSizeBytes() * i.volumes.cfg.ReservePercent / wholePercent
			if takesVolumes {
				unpromised := pool.GetSizeBytes() - pool.GetReserveBytes() - pool.GetPromisedBytes()
				pool.RoomBytes = max(0, min(pool.GetSizeBytes()-pool.GetUsedBytes(), unpromised))
			}
			i.volumes.logMissing(ctx, serverPool{server, pool.GetName()}, pool.GetSizeBytes() == 0)
		}
		report.Pools = append(report.Pools, pools...)
	}
	i.volumes.logMissing(ctx, serverPool{}, len(report.GetPools()) == 0)
	slices.SortFunc(report.GetPools(), func(a, b *clusterv1.VolumePool) int {
		return cmp.Or(strings.Compare(a.GetServer(), b.GetServer()), strings.Compare(a.GetName(), b.GetName()))
	})
	return report, nil
}

// readPools is the class's pool in each volume group the class uses on the server, with no size where it is missing.
func readPools(object *unstructured.Unstructured, thin *thinClass) ([]*clusterv1.VolumePool, error) {
	var node lvmNode
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &node); err != nil {
		return nil, fmt.Errorf("read LVM node %s: %w", object.GetName(), err)
	}
	var pools []*clusterv1.VolumePool
	for _, group := range node.VolumeGroups {
		if !thin.groups.MatchString(group.Name) {
			continue
		}
		pool := &clusterv1.VolumePool{Server: object.GetName(), Name: poolName(group.Name)}
		for _, found := range group.ThinPools {
			if group.Name+"/"+found.Name == pool.GetName() {
				pool.SizeBytes = found.Size.Value()
				pool.UsedBytes = max(0, found.Size.Value()-found.Free.Value())
			}
		}
		pools = append(pools, pool)
	}
	return pools, nil
}

// promises adds up the sizes of the disks in each pool, and of the volumes with a Placement that have a disk on any
// storage. The temporary disks of backups and restores count in neither.
func (i *Inspector) promises(
	ctx context.Context, classes []storagev1.StorageClass,
) (map[serverPool]int64, int64, error) {
	disks, err := i.volumes.disks.List(labels.Everything())
	if err != nil {
		return nil, 0, fmt.Errorf("list disks: %w", err)
	}
	// The API counts a volume as long as it has a Placement.
	placements := &locoControllerV1.PlacementList{}
	if err = i.volumes.cfg.Placements.List(ctx, placements, client.UnsafeDisableDeepCopy); err != nil {
		return nil, 0, fmt.Errorf("list Placements: %w", err)
	}
	volumes := make(map[client.ObjectKey]bool)
	for idx := range placements.Items {
		if placements.Items[idx].Spec.Type == locoControllerV1.ResourceTypeVolume {
			volumes[client.ObjectKeyFromObject(&placements.Items[idx])] = true
		}
	}
	thin := make(map[string]*thinClass, len(classes))
	for idx := range classes {
		if thin[classes[idx].Name], err = readThinClass(&classes[idx]); err != nil {
			return nil, 0, err
		}
	}
	promised, placed := map[serverPool]int64{}, int64(0)
	for _, disk := range disks {
		owner := ptr.Deref(disk.Spec.ClaimRef, corev1.ObjectReference{})
		if owner.Namespace == locoControllerV1.VolumeCopyNamespace {
			continue
		}
		size := disk.Spec.Capacity.Storage().Value()
		volume := client.ObjectKey{
			Namespace: owner.Namespace, Name: locoControllerV1.VolumePlacementName(owner.Name),
		}
		if disk.Status.Phase == corev1.VolumeBound && volumes[volume] {
			placed += size
		}
		if disk.Spec.CSI == nil || disk.Spec.CSI.Driver != lvmDriver {
			continue
		}
		// The disk of a deleted class can be in the pool.
		if class, known := thin[disk.Spec.StorageClassName]; class != nil || !known {
			promised[serverPool{lvmServer(disk), poolName(disk.Spec.CSI.VolumeAttributes[lvmGroupKey])}] += size
		}
	}
	return promised, placed, nil
}

// lvmServer is the server the driver made the disk on.
func lvmServer(disk *corev1.PersistentVolume) string {
	if disk.Spec.NodeAffinity == nil || disk.Spec.NodeAffinity.Required == nil {
		return ""
	}
	for _, term := range disk.Spec.NodeAffinity.Required.NodeSelectorTerms {
		for _, expression := range term.MatchExpressions {
			if expression.Key == lvmServerKey && len(expression.Values) > 0 {
				return expression.Values[0]
			}
		}
	}
	return ""
}

// allowsPlace is whether a class that is limited to some nodes makes disks on this one.
func allowsPlace(allowed []corev1.TopologySelectorTerm, place labels.Set) bool {
	return len(allowed) == 0 || slices.ContainsFunc(allowed, func(term corev1.TopologySelectorTerm) bool {
		return !slices.ContainsFunc(term.MatchLabelExpressions, func(e corev1.TopologySelectorLabelRequirement) bool {
			return !slices.Contains(e.Values, place.Get(e.Key))
		})
	})
}

// logMissing says once that a pool is missing, and again after it was there. The zero pool stands for the volume
// groups of the class on every server.
func (w *volumeWatch) logMissing(ctx context.Context, pool serverPool, missing bool) {
	if !missing {
		w.missing.Delete(pool)
		return
	}
	if _, logged := w.missing.LoadOrStore(pool, true); logged {
		return
	}
	if pool == (serverPool{}) {
		slog.WarnContext(ctx, "no server has a volume group that the storage class names, so no volume fits; "+
			"check the class's volgroup or vgpattern", "storageClass", w.cfg.StorageClass)
		return
	}
	slog.WarnContext(ctx, "OpenEBS LVM reports no storage pool for volumes on a server, so no volume fits there; "+
		"create the pool, or update OpenEBS LVM to 1.8.0 or later, the first version that reports pools",
		"server", pool.server, "pool", pool.pool)
}
