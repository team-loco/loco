// Package volumepool counts what the disks on each server were promised from the storage pool they share.
package volumepool

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// Driver is OpenEBS LVM, whose thin disks share a pool on each server.
	Driver = "local.csi.openebs.io"

	serverKey      = "openebs.io/nodename"
	groupKey       = "openebs.io/volgroup"
	thinPoolSuffix = "_thinpool"
	wholePercent   = 100
	// maxReservePercent leaves a pool some room for volumes.
	maxReservePercent = 90
)

// Nodes is the resource that says what each server's pools hold.
var Nodes = schema.GroupVersionResource{Group: "local.openebs.io", Version: "v1alpha1", Resource: "lvmnodes"}

// ErrInvalidReserve is a share that ParseReserve does not take.
var ErrInvalidReserve = fmt.Errorf("must be a whole number from 0 to %d", maxReservePercent)

// ParseReserve reads the share of each pool that volumes are never promised, in percent.
func ParseReserve(raw string) (int64, error) {
	percent, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrInvalidReserve, err)
	}
	if percent < 0 || percent > maxReservePercent {
		return 0, fmt.Errorf("%d %w", percent, ErrInvalidReserve)
	}
	return percent, nil
}

// node is the part of an OpenEBS LVMNode that says what one server's thin pools hold.
type node struct {
	VolumeGroups []struct {
		Name      string `json:"name"`
		ThinPools []struct {
			Name string            `json:"name"`
			Size resource.Quantity `json:"size"`
			Free resource.Quantity `json:"free"`
		} `json:"thinPools"`
	} `json:"volumeGroups"`
}

// Pool is the pool of a class on one server, in bytes. Its size is 0 where the driver reports none.
type Pool struct {
	Server, Name                   string
	Size, Used, Promised, Reserved int64
}

// Room is what the pool can still promise.
func (p Pool) Room() int64 {
	return max(0, min(p.Size-p.Used, p.Size-p.Reserved-p.Promised))
}

// Class is a storage class whose volumes take space from a pool as files are written.
type Class struct{ groups *regexp.Regexp }

// ReadClass is nil for a class that reserves a volume's full size. The driver ignores the case of parameter names.
func ReadClass(class *storagev1.StorageClass) (*Class, error) {
	parameters := make(map[string]string, len(class.Parameters))
	for name, value := range class.Parameters {
		parameters[strings.ToLower(name)] = value
	}
	if class.Provisioner != Driver || parameters["thinprovision"] != "yes" {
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
	return &Class{groups: groups}, nil
}

// PoolOf is the server and the pool that hold a thin disk. Versions of the driver up to 1.10.1 ignore thinPoolName.
func PoolOf(disk *corev1.PersistentVolume) (server, name string) {
	if disk.Spec.CSI != nil {
		name = poolName(disk.Spec.CSI.VolumeAttributes[groupKey])
	}
	if disk.Spec.NodeAffinity == nil || disk.Spec.NodeAffinity.Required == nil {
		return "", name
	}
	for _, term := range disk.Spec.NodeAffinity.Required.NodeSelectorTerms {
		for _, expression := range term.MatchExpressions {
			if expression.Key == serverKey && len(expression.Values) > 0 {
				return expression.Values[0], name
			}
		}
	}
	return "", name
}

// poolName names the one pool the driver uses in a volume group.
func poolName(group string) string {
	return group + "/" + group + thinPoolSuffix
}

// Pools is the class's pool in each volume group the class uses on the server, with what the disks were promised
// from it.
func (c *Class) Pools(server *unstructured.Unstructured, disks *Disks, reservePercent int64) ([]Pool, error) {
	var read node
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(server.Object, &read); err != nil {
		return nil, fmt.Errorf("read LVM node %s: %w", server.GetName(), err)
	}
	var pools []Pool
	for _, group := range read.VolumeGroups {
		if !c.groups.MatchString(group.Name) {
			continue
		}
		pool := Pool{Server: server.GetName(), Name: poolName(group.Name)}
		for _, found := range group.ThinPools {
			if group.Name+"/"+found.Name == pool.Name {
				pool.Size = found.Size.Value()
				pool.Used = max(0, found.Size.Value()-found.Free.Value())
			}
		}
		pool.Reserved = pool.Size * reservePercent / wholePercent
		pool.Promised = disks.pools[place{pool.Server, pool.Name}]
		for _, claim := range disks.waiting {
			if claim.server == pool.Server && claim.class.groups.MatchString(group.Name) {
				pool.Promised += claim.size
			}
		}
		pools = append(pools, pool)
	}
	return pools, nil
}

// place names a pool on one server.
type place struct{ server, name string }

// Disks adds up the full sizes of the disks in each pool.
type Disks struct {
	classes map[string]*Class
	pools   map[place]int64
	waiting []waitingClaim
}

// waitingClaim is a claim whose disk the server is about to make.
type waitingClaim struct {
	class  *Class
	server string
	size   int64
}

// NewDisks counts no disk yet. classes is every storage class of the cluster.
func NewDisks(classes []storagev1.StorageClass) (*Disks, error) {
	disks := &Disks{classes: make(map[string]*Class, len(classes)), pools: map[place]int64{}}
	for i := range classes {
		class, err := ReadClass(&classes[i])
		if err != nil {
			return nil, err
		}
		disks.classes[classes[i].Name] = class
	}
	return disks, nil
}

// Add counts size bytes for the disk, and none for a disk outside the pools.
func (d *Disks) Add(disk *corev1.PersistentVolume, size int64) {
	if disk.Spec.CSI == nil || disk.Spec.CSI.Driver != Driver {
		return
	}
	// The disk of a deleted class can be in the pool.
	if class, known := d.classes[disk.Spec.StorageClassName]; class != nil || !known {
		server, name := PoolOf(disk)
		d.pools[place{server, name}] += size
	}
}

// AddWaiting counts size bytes for a claim whose disk the server is about to make, in every pool its class can use.
func (d *Disks) AddWaiting(className, server string, size int64) {
	if class := d.classes[className]; class != nil {
		d.waiting = append(d.waiting, waitingClaim{class: class, server: server, size: size})
	}
}

// Compact keeps the parts of a PersistentVolume that the counting reads, for a cache of every disk.
func Compact(object any) (any, error) {
	disk, ok := object.(*corev1.PersistentVolume)
	if !ok {
		return object, nil
	}
	compact := &corev1.PersistentVolume{
		Name: disk.Name, UID: disk.UID, ResourceVersion: disk.ResourceVersion,
		Spec: corev1.PersistentVolumeSpec{
			Capacity: disk.Spec.Capacity, StorageClassName: disk.Spec.StorageClassName,
			NodeAffinity: disk.Spec.NodeAffinity,
		},
		Status: corev1.PersistentVolumeStatus{Phase: disk.Status.Phase},
	}
	if claim := disk.Spec.ClaimRef; claim != nil {
		compact.Spec.ClaimRef = &corev1.ObjectReference{Namespace: claim.Namespace, Name: claim.Name}
	}
	if csi := disk.Spec.CSI; csi != nil {
		compact.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: csi.Driver}
		if group, named := csi.VolumeAttributes[groupKey]; named {
			compact.Spec.CSI.VolumeAttributes = map[string]string{groupKey: group}
		}
	}
	return compact, nil
}
