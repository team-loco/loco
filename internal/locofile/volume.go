package locofile

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// VolumeOutageWarning is what a deploy of a running service with a volume does to it.
const VolumeOutageWarning = "stops the running version before the new one starts, because one replica at a time can " +
	"use the volume; the service is down in between"

// volumeSizePattern is a whole number of gibibytes, such as 10Gi.
var volumeSizePattern = regexp.MustCompile(`^[1-9][0-9]{0,8}Gi$`)

var (
	ErrVolumeRegion   = errors.New("region is required; a volume is a disk in one region")
	ErrVolumeSize     = errors.New("must be a whole number of gibibytes, such as 10Gi")
	ErrVolumeMount    = errors.New("name and path are required")
	ErrVolumeUnknown  = errors.New("the file declares no volume with this name under volumes")
	ErrVolumeShared   = errors.New("one service or job uses a volume")
	ErrVolumeRegions  = errors.New("a service or job with a volume runs in the volume's region only")
	ErrVolumeReplicas = errors.New(
		"a service with a volume runs one replica: set replicas.min and replicas.max to 1, without autoscaling",
	)
)

// Volume is a disk in one region that one service or job keeps files on. Its region is fixed and its
// size only grows once it exists.
type Volume struct {
	Region       string                    `json:"region"`
	Size         string                    `json:"size"`
	Environments map[string]VolumeOverride `json:"environments,omitempty"`
}

// VolumeOverride is the part of a volume that one environment changes.
type VolumeOverride struct {
	Region string `json:"region,omitempty"`
	Size   string `json:"size,omitempty"`
}

// VolumeMount is the volume of a service or job, the folder its container sees it at, and the
// numeric user the container runs as.
type VolumeMount struct {
	Name string `json:"name"`
	Path string `json:"path"`
	User *int64 `json:"user,omitempty"`
}

// ParseVolumeSize returns the gibibytes of a volume's size, such as 10 for 10Gi.
func ParseVolumeSize(size string) (int32, error) {
	if !volumeSizePattern.MatchString(size) {
		return 0, ErrVolumeSize
	}
	gib, err := strconv.ParseInt(strings.TrimSuffix(size, "Gi"), 10, 32)
	return int32(gib), err
}

// SizeGiB is the size of a valid volume.
func (v Volume) SizeGiB() int32 {
	size, err := ParseVolumeSize(v.Size)
	if err != nil {
		panic(fmt.Errorf("volume size %q: %w", v.Size, err))
	}
	return size
}

// ResolveVolumes returns every volume as it applies to env, like Resolve does for services.
func ResolveVolumes(file *File, env string) (map[string]Volume, error) {
	return resolve(file, env, keyVolumes, validateVolume)
}

func validateVolume(path string, volume Volume) []error {
	var errs []error
	if volume.Region == "" {
		errs = append(errs, &FieldError{Path: path + ".region", Err: ErrVolumeRegion})
	}
	if _, err := ParseVolumeSize(volume.Size); err != nil {
		errs = append(errs, &FieldError{Path: path + ".size", Err: err})
	}
	return errs
}

// volumeUser is a service or job with a volume.
type volumeUser struct {
	path       string
	mount      *VolumeMount
	regions    []string
	oneReplica bool
}

// validateMounts checks the volumes the services and jobs of one environment use, where suffix
// names the environment in an error's path.
func validateMounts(
	services map[string]Service,
	jobs map[string]Job,
	volumes map[string]Volume,
	suffix string,
) []error {
	users := make([]volumeUser, 0, len(services)+len(jobs))
	for _, name := range sortedKeys(services) {
		service := services[name]
		users = append(users, volumeUser{
			path: servicePath(name), mount: service.Volume, regions: sortedKeys(service.Regions),
			oneReplica: !slices.ContainsFunc(slices.Collect(maps.Values(service.Regions)), Region.scales),
		})
	}
	for _, name := range sortedKeys(jobs) {
		users = append(users, volumeUser{
			path: entryPath(keyJobs, name), mount: jobs[name].Volume, regions: sortedKeys(jobs[name].Regions),
			oneReplica: true,
		})
	}
	var errs []error
	usedBy := map[string]string{}
	for _, user := range users {
		if user.mount == nil {
			continue
		}
		fail := func(field string, err error) {
			errs = append(errs, &FieldError{Path: user.path + field + suffix, Err: err})
		}
		name := user.mount.Name
		volume, declared := volumes[name]
		if !declared {
			fail(".volume.name", fmt.Errorf("%w: %s", ErrVolumeUnknown, name))
			continue
		}
		if other, taken := usedBy[name]; taken {
			fail(".volume.name", fmt.Errorf("%w: %s uses %s", ErrVolumeShared, other, name))
		}
		usedBy[name] = user.path
		if !slices.Equal(user.regions, []string{volume.Region}) {
			fail(".regions", fmt.Errorf("%w: %s is in %s", ErrVolumeRegions, name, volume.Region))
		}
		if !user.oneReplica {
			fail(".regions", ErrVolumeReplicas)
		}
	}
	return errs
}

// scales reports whether the region can run more or fewer than one replica.
func (r Region) scales() bool {
	if r.Autoscaling != nil || r.Replicas == nil {
		return true
	}
	return deref(r.Replicas.Min) != 1 || deref(r.Replicas.Max) != 1
}

func deref(value *int32) int32 {
	if value == nil {
		return 0
	}
	return *value
}

// validateMount checks that a mount names its volume and folder; the API checks the folder and user.
func validateMount(path string, mount *VolumeMount) []error {
	if mount == nil {
		return nil
	}
	if mount.Name == "" || mount.Path == "" {
		return []error{&FieldError{Path: path + ".volume", Err: ErrVolumeMount}}
	}
	return nil
}
