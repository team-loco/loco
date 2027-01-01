package configplan

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/api/pkg/appdomain"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	// PathVolume is the plan path of the volume a service or job uses.
	PathVolume = "volume"
	pathSize   = "size"

	bytesPerGiB = 1 << 30
)

var (
	ErrVolumeNoStorage = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region has no storage for volumes",
	)
	ErrVolumeNoRoom = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region has no room for a volume this large",
	)
	ErrVolumeShrinks     = rpcerr.NewCoded(connect.CodeInvalidArgument, "a volume cannot get smaller than its disk")
	ErrVolumeRegionFixed = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a volume's region is fixed once it exists; keep the region, or declare a volume under a new name",
	)
	ErrVolumeDeleted = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"a volume with this name is being deleted; restore it with loco volume restore, "+
			"or delete it for good with loco volume delete --now",
	)
)

// Volume is the region and size of a volume.
type Volume struct {
	Region  string
	SizeGiB int32
}

// Disk is whether a volume waits for its deletion, and what its cluster says about storage: whether it
// has any, the size the volume's disk has or grows to, nil when it reports none, and the largest volume that
// fits, nil when unknown.
type Disk struct {
	Deleting         bool
	Storage          bool
	SizeGiB          *int32
	LargestFreeBytes *int64
}

// MinVolumeSize is the lowest size a volume can have: the one its cluster reported for its disk, or the
// stored one while the cluster has reported none.
func MinVolumeSize(reportedGiB *int32, storedGiB int32) int32 {
	if reportedGiB == nil {
		return storedGiB
	}
	return max(*reportedGiB, 1)
}

func flattenVolume(volume *Volume) map[string]string {
	return map[string]string{PathRegion: volume.Region, pathSize: formatInt(volume.SizeGiB) + "Gi"}
}

func flattenMount(mount *locofile.VolumeMount, fields map[string]string) {
	if mount == nil {
		return
	}
	fields[PathVolume+".name"] = mount.Name
	fields[PathVolume+".path"] = mount.Path
	if mount.User != nil {
		fields[PathVolume+".user"] = strconv.FormatInt(*mount.User, 10)
	}
}

// volumeErrors checks a declared volume against the one the environment holds, or for a new one the
// cluster its region places it on. A name that another kind of resource has is an error of its own.
func volumeErrors(name string, current Service, desired *Volume, clusters []appdomain.Cluster) []Error {
	fail := func(path string, err error) []Error {
		return []Error{{Service: name, Path: path, Err: err}}
	}
	if current.Name != "" && current.Type != resourcev1.ResourceType_RESOURCE_TYPE_VOLUME {
		return nil
	}
	live := current.State.Volume
	if live == nil {
		index := slices.IndexFunc(
			clusters,
			func(cluster appdomain.Cluster) bool { return cluster.Region == desired.Region },
		)
		if index < 0 {
			return fail(PathRegion, fmt.Errorf("%w: %s", ErrUnknownRegion, desired.Region))
		}
		cluster := clusters[index]
		if err := CheckVolumeRoom(
			desired.Region, cluster.Volumes, cluster.VolumeLargestFreeBytes, desired.SizeGiB,
		); err != nil {
			return fail(PathRegion, err)
		}
		return nil
	}
	minimum := MinVolumeSize(current.Disk.SizeGiB, live.SizeGiB)
	switch added := desired.SizeGiB - live.SizeGiB; {
	case current.Disk.Deleting:
		return fail("", ErrVolumeDeleted.Detail("%s", name))
	case live.Region != desired.Region:
		return fail(PathRegion, ErrVolumeRegionFixed.Detail("%s to %s", live.Region, desired.Region))
	case added != 0 && desired.SizeGiB < minimum:
		return fail(pathSize, ErrVolumeShrinks.Detail("%s needs at least %d GiB", name, minimum))
	case added > 0:
		if err := CheckVolumeRoom(
			live.Region, current.Disk.Storage, current.Disk.LargestFreeBytes, added,
		); err != nil {
			return fail(pathSize, err)
		}
	}
	return nil
}

// waitsForItsService reports whether name is a volume that a service or job the environment turns off defines,
// and that the environment does not hold: turning the service or job on creates it.
func waitsForItsService(name string, current Service, disabled map[string]Disabled) bool {
	for _, service := range disabled {
		if service.Mount.Defines() && service.Mount.Name == name {
			isVolume := current.Type == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME
			return current.Name == "" || isVolume && !current.here()
		}
	}
	return false
}

// CheckVolumeRoom refuses to add addedGiB of volume in region when its cluster has no storage for
// volumes, or reports that less is free. largestFree is nil when the cluster does not know.
func CheckVolumeRoom(region string, hasStorage bool, largestFree *int64, addedGiB int32) error {
	switch {
	case !hasStorage:
		return ErrVolumeNoStorage.Detail("%s", region)
	case largestFree != nil && int64(addedGiB)*bytesPerGiB > *largestFree:
		return ErrVolumeNoRoom.Detail(
			"%s has room for %d GiB more, and this needs %d GiB", region, *largestFree/bytesPerGiB, addedGiB,
		)
	}
	return nil
}

// deleteWarnings says what deleting service does to its data.
func deleteWarnings(service Service, in Input) []string {
	switch service.Type {
	case resourcev1.ResourceType_RESOURCE_TYPE_BUCKET:
		return []string{"deletes every object in the bucket; they cannot be recovered"}
	case resourcev1.ResourceType_RESOURCE_TYPE_VOLUME:
		if in.Preview != "" {
			return []string{"deletes every file on the volume once no version runs with it; they cannot be recovered"}
		}
		return []string{fmt.Sprintf(
			"deletes every file on the volume after %d hours, once no version runs with it; "+
				"until then, loco volume restore %s keeps them",
			int(in.VolumeRetention/time.Hour), service.Name,
		)}
	default:
		return nil
	}
}

// leavesVolume reports whether a service or job with the live volume has another one, or none, afterwards.
func leavesVolume(live, desired *locofile.VolumeMount) bool {
	if live == nil {
		return false
	}
	return desired == nil || desired.Name != live.Name
}

// leaveWarning says what leaving the live volume does to the files the service or job sees.
func leaveWarning(live, desired *locofile.VolumeMount) string {
	if desired == nil {
		return fmt.Sprintf("detaches the volume %s and runs without its files", live.Name)
	}
	return fmt.Sprintf("changes to the volume %s, which does not get the files of %s", desired.Name, live.Name)
}

// stopsForVolume reports whether the update deploys a version with a volume of a running service.
func stopsForVolume(current Service, desired State, deploys bool) bool {
	if desired.Mount == nil || desired.Job != nil {
		return false
	}
	return deploys && current.Running()
}

// turnOff is the operation on a service or job the environment turns off: it stops the running one and
// detaches a volume the file does not give it. ok is false when there is nothing to do.
func turnOff(current Service, disabled Disabled, partial string) (op Operation, ok bool) {
	leaves := leavesVolume(current.State.Mount, disabled.Mount)
	if !current.Running() {
		if managed := current.Partial == partial; !managed || !leaves {
			return Operation{}, false
		}
	}
	op = Operation{
		Kind: KindUpdate, Service: current.Name, Type: current.Type,
		Destructive: true, Disabled: true, LeavesVolume: leaves,
	}
	if current.Partial == "" {
		op.Kind = KindImport
	}
	if current.Running() {
		op.Changes = append(op.Changes, disabledChange)
	}
	if leaves {
		mount := map[string]string{}
		flattenMount(current.State.Mount, mount)
		for _, path := range slices.Sorted(maps.Keys(mount)) {
			op.Changes = append(op.Changes, Change{Path: path, Before: mount[path]})
		}
		op.Warnings = append(op.Warnings, leaveWarning(current.State.Mount, nil))
	}
	return op, true
}

// RedeploysNothing reports whether a change at path leaves the running deployments as they are.
func RedeploysNothing(path string) bool {
	return path == PathPaused || path == PathAutoDeploy || strings.HasPrefix(path, pathDeploy+".")
}

// ChangesImageOrMount reports whether a change at path is one of the image or of the volume's mount.
func ChangesImageOrMount(path string) bool {
	field, _, _ := strings.Cut(path, ".")
	return field == pathImage || field == PathVolume
}
