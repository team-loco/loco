package configplan

import (
	"fmt"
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

	volumeOutageWarning = "stops the running version before the new one starts, because one replica at a time can " +
		"use the volume; the service is down in between"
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
	ErrVolumeShrinks     = rpcerr.NewCoded(connect.CodeInvalidArgument, "a volume can only grow")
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
// has any, and the largest volume that fits, nil when unknown.
type Disk struct {
	Deleting         bool
	Storage          bool
	LargestFreeBytes *int64
}

// holdsVolume reports whether the environment holds the volume and is not deleting it.
func (s Service) holdsVolume() bool {
	return s.State.Volume != nil && !s.Disk.Deleting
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
	switch added := desired.SizeGiB - live.SizeGiB; {
	case current.Disk.Deleting:
		return fail("", ErrVolumeDeleted.Detail("%s", name))
	case live.Region != desired.Region:
		return fail(PathRegion, ErrVolumeRegionFixed.Detail("%s to %s", live.Region, desired.Region))
	case added < 0:
		return fail(pathSize, ErrVolumeShrinks.Detail("%s is %d GiB", name, live.SizeGiB))
	case added > 0:
		if err := CheckVolumeRoom(
			live.Region, current.Disk.Storage, current.Disk.LargestFreeBytes, added,
		); err != nil {
			return fail(pathSize, err)
		}
	}
	return nil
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
			return []string{"deletes every file on the volume at once; they cannot be recovered"}
		}
		return []string{fmt.Sprintf(
			"deletes every file on the volume after %d hours; until then, loco volume restore %s keeps them",
			int(in.VolumeRetention/time.Hour), service.Name,
		)}
	default:
		return nil
	}
}

// leavesVolume says what a change of the volume a service or job uses does to its files, empty when it
// keeps the one it has.
func leavesVolume(live, desired *locofile.VolumeMount) string {
	switch {
	case live == nil || desired != nil && desired.Name == live.Name:
		return ""
	case desired == nil:
		return fmt.Sprintf("detaches the volume %s and runs without its files, which stay on the volume", live.Name)
	default:
		return fmt.Sprintf("changes to the volume %s; the files stay on the volume %s", desired.Name, live.Name)
	}
}

// stopsForVolume reports whether the update deploys a version with a volume of a running service.
func stopsForVolume(current Service, desired State, changes []Change, building bool) bool {
	if desired.Mount == nil || desired.Job != nil || !current.Running() {
		return false
	}
	return building || slices.ContainsFunc(changes, func(change Change) bool { return !RedeploysNothing(change.Path) })
}

// RedeploysNothing reports whether a change at path leaves the running deployments as they are.
func RedeploysNothing(path string) bool {
	return path == PathPaused || path == PathAutoDeploy || strings.HasPrefix(path, pathDeploy+".")
}
