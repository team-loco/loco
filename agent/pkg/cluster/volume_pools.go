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
type thinClass struct {
	groups *regexp.Regexp
	pool   string
}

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
	return &thinClass{groups: groups, pool: parameters["thinpoolname"]}, nil
}

// poolName names the pool that the class's volumes in the volume group use.
func (c *thinClass) poolName(group string) string {
	return group + "/" + cmp.Or(c.pool, group+thinPoolSuffix)
}

// serverPool names one pool on one server.
type serverPool struct{ server, pool string }

// serverGroup names one volume group on one server.
type serverGroup struct{ server, group string }

// diskSizes adds up the sizes of the cluster's disks.
type diskSizes struct {
	pools map[serverPool]int64
	// unknown holds the disks of deleted classes, which could be in any pool of their volume group.
	unknown map[serverGroup]int64
	// placed is the sizes of Loco's volumes that have a disk, on any storage.
	placed int64
}

// promised is the most that the pool's disks can take.
func (d diskSizes) promised(server, pool string) int64 {
	group, _, _ := strings.Cut(pool, "/")
	return d.pools[serverPool{server, pool}] + d.unknown[serverGroup{server, group}]
}

// volumePools reads the pools of the class and what their volumes were promised.
func (i *Inspector) volumePools(
	ctx context.Context, class *storagev1.StorageClass, thin *thinClass, classes []storagev1.StorageClass,
) (*agentv1.VolumePools, error) {
	nodes, err := i.volumes.nodes.Resource(lvmNodes).List(ctx, metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		return nil, fmt.Errorf("list LVM nodes: %w", err)
	}
	disks, err := i.diskSizes(classes)
	if err != nil {
		return nil, err
	}
	open := i.capacity.nodes.openPlaces()
	report := &agentv1.VolumePools{PlacedBytes: disks.placed}
	for idx := range nodes.Items {
		server := nodes.Items[idx].GetName()
		pools, err := readPools(&nodes.Items[idx], thin)
		if err != nil {
			return nil, err
		}
		place, takesVolumes := open[server]
		takesVolumes = takesVolumes && allowsPlace(class.AllowedTopologies, place)
		for _, pool := range pools {
			pool.PromisedBytes = disks.promised(server, pool.GetName())
			pool.ReserveBytes = pool.GetSizeBytes() * i.volumes.cfg.ReservePercent / wholePercent
			if takesVolumes {
				unpromised := pool.GetSizeBytes() - pool.GetReserveBytes() - pool.GetPromisedBytes()
				pool.RoomBytes = max(0, min(pool.GetSizeBytes()-pool.GetUsedBytes(), unpromised))
			}
			i.volumes.logMissingPool(ctx, pool)
		}
		report.Pools = append(report.Pools, pools...)
	}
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
		pool := &clusterv1.VolumePool{Server: object.GetName(), Name: thin.poolName(group.Name)}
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

// diskSizes leaves out the temporary disks of backups and restores.
func (i *Inspector) diskSizes(classes []storagev1.StorageClass) (diskSizes, error) {
	sizes := diskSizes{pools: map[serverPool]int64{}, unknown: map[serverGroup]int64{}}
	disks, err := i.volumes.disks.List(labels.Everything())
	if err != nil {
		return sizes, fmt.Errorf("list disks: %w", err)
	}
	thin := make(map[string]*thinClass, len(classes))
	for idx := range classes {
		if thin[classes[idx].Name], err = readThinClass(&classes[idx]); err != nil {
			return sizes, err
		}
	}
	for _, disk := range disks {
		owner := corev1.ObjectReference{}
		if disk.Spec.ClaimRef != nil {
			owner = *disk.Spec.ClaimRef
		}
		if owner.Namespace == locoControllerV1.VolumeCopyNamespace {
			continue
		}
		size := disk.Spec.Capacity.Storage().Value()
		if disk.Status.Phase == corev1.VolumeBound &&
			locoControllerV1.IsVolumeClaim(i.volumes.cfg.NamespacePrefix, owner.Namespace, owner.Name) {
			sizes.placed += size
		}
		if disk.Spec.CSI == nil || disk.Spec.CSI.Driver != lvmDriver {
			continue
		}
		server, group := lvmServer(disk), disk.Spec.CSI.VolumeAttributes[lvmGroupKey]
		if class, known := thin[disk.Spec.StorageClassName]; !known {
			sizes.unknown[serverGroup{server, group}] += size
		} else if class != nil {
			sizes.pools[serverPool{server, class.poolName(group)}] += size
		}
	}
	return sizes, nil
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

// logMissingPool says once that a server lacks its pool, and again after the pool was there.
func (w *volumeWatch) logMissingPool(ctx context.Context, pool *clusterv1.VolumePool) {
	key := serverPool{pool.GetServer(), pool.GetName()}
	if pool.GetSizeBytes() > 0 {
		w.missing.Delete(key)
		return
	}
	if _, logged := w.missing.LoadOrStore(key, true); !logged {
		slog.WarnContext(ctx, "a server has no storage pool for volumes, so no volume fits there; create the pool",
			"server", pool.GetServer(), "pool", pool.GetName())
	}
}
