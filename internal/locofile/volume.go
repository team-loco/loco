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
	ErrVolumeRegion  = errors.New("region is required; a volume is a disk in one region")
	ErrVolumeSize    = errors.New("must be a whole number of gibibytes, such as 10Gi")
	ErrVolumeMount   = errors.New("path is required, and the name of a volume under volumes or the size of a new one")
	ErrVolumeUnknown = errors.New(
		"the file declares no volume with this name under volumes; set size to define it here",
	)
	ErrVolumeShared    = errors.New("one service or job uses a volume")
	ErrVolumeRegions   = errors.New("a service or job with a volume runs in the volume's region only")
	ErrVolumeOneRegion = errors.New("a service or job that defines its volume runs in one region")
	ErrVolumeReplicas  = errors.New(
		"a service with a volume runs one replica: set replicas.min and replicas.max to 1, without autoscaling",
	)
)

// Volume is a disk in one region that one service or job keeps files on. Its region is fixed once
// it exists, and its size cannot get smaller than its disk.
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
// numeric user the container runs as. With a Size it defines the volume, in the region its owner runs in;
// without one it names a volume under volumes.
type VolumeMount struct {
	Name string `json:"name,omitempty"`
	Size string `json:"size,omitempty"`
	Path string `json:"path"`
	User *int64 `json:"user,omitempty"`
}

// Defines reports whether the mount defines its volume; a nil one does not.
func (m *VolumeMount) Defines() bool {
	return m != nil && m.Size != ""
}

// VolumeName is the name of a volume made together with owner, when nobody chose another.
func VolumeName(owner string) string {
	return owner + "-volume"
}

// named returns the mount with the name of the volume it defines filled in: VolumeName by default.
func (m *VolumeMount) named(owner string) *VolumeMount {
	if !m.Defines() || m.Name != "" {
		return m
	}
	mount := *m
	mount.Name = VolumeName(owner)
	return &mount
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

// ResolveVolumes returns every volume as it applies to env, like Resolve does for services: the ones under
// volumes and the ones services and jobs define, including those the file disables for env.
func ResolveVolumes(file *File, env string) (map[string]Volume, error) {
	volumes, err := resolve(file, env, keyVolumes, validateVolume)
	if err != nil {
		return nil, err
	}
	defined, err := definedVolumes(file, env)
	if err != nil {
		return nil, err
	}
	maps.Copy(volumes, defined)
	return volumes, nil
}

// definedVolumes returns the volumes that services and jobs define for env, whether or not env runs them.
func definedVolumes(file *File, env string) (map[string]Volume, error) {
	taken := map[string]bool{}
	for _, names := range [][]string{
		sortedKeys(file.Services), sortedKeys(file.Jobs), sortedKeys(file.Buckets), sortedKeys(file.Volumes),
	} {
		for _, name := range names {
			taken[name] = true
		}
	}
	volumes := map[string]Volume{}
	var errs []error
	for _, section := range []string{keyServices, keyJobs} {
		entries, err := rawEntries(file, section)
		if err != nil {
			return nil, err
		}
		for _, owner := range sortedKeys(entries) {
			entry, err := volumeUser(entries[owner], section, owner, env)
			if err != nil {
				return nil, err
			}
			mount := entry.Volume
			if !mount.Defines() {
				continue
			}
			if checkErrs := checkDefinedVolume(mount, entry.Regions, taken); len(checkErrs) > 0 {
				for _, checkErr := range checkErrs {
					path := entryPath(section, owner, checkErr.Path)
					if env != "" {
						path += " (environment " + env + ")"
					}
					errs = append(errs, &FieldError{Path: path, Err: checkErr.Err})
				}
				continue
			}
			taken[mount.Name] = true
			volumes[mount.Name] = Volume{Region: sortedKeys(entry.Regions)[0], Size: mount.Size}
		}
	}
	return volumes, errors.Join(errs...)
}

// checkDefinedVolume checks the volume a service or job in regions defines, with error paths inside its entry.
// taken holds the names the file already uses.
func checkDefinedVolume(mount *VolumeMount, regions map[string]any, taken map[string]bool) []*FieldError {
	var errs []*FieldError
	if _, err := ParseVolumeSize(mount.Size); err != nil {
		errs = append(errs, &FieldError{Path: "volume.size", Err: err})
	}
	if !IsDNSLabel(mount.Name) {
		errs = append(errs, &FieldError{Path: "volume.name", Err: fmt.Errorf("%w: %s", ErrInvalidName, mount.Name)})
	}
	if taken[mount.Name] {
		errs = append(errs, &FieldError{Path: "volume.name", Err: fmt.Errorf("%w: %s", ErrNameTaken, mount.Name)})
	}
	if len(regions) != 1 {
		errs = append(errs, &FieldError{Path: "regions", Err: ErrVolumeOneRegion})
	}
	return errs
}

// volumeFields are the fields of a service or job that say which volume it uses and where.
type volumeFields struct {
	Volume  *VolumeMount   `json:"volume"`
	Regions map[string]any `json:"regions"`
}

// volumeUser returns the volume fields of a service or job as they apply to env, whether or not env runs it.
func volumeUser(entry map[string]any, section, name, env string) (volumeFields, error) {
	merged, _ := environmentEntry(entry, env)
	fields, err := decodeEntry[volumeFields](map[string]any{
		keyVolume: merged[keyVolume], keyRegions: merged[keyRegions],
	})
	if err != nil {
		return volumeFields{}, &FieldError{Path: entryPath(section, name, keyEnvironments, env), Err: err}
	}
	fields.Volume = fields.Volume.named(name)
	return fields, nil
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

// validateMounts checks the volumes the services and jobs of one environment use, where volumes are the ones
// under volumes and suffix names the environment in an error's path.
func validateMounts(
	services map[string]Service,
	jobs map[string]Job,
	volumes map[string]Volume,
	suffix string,
) []error {
	var errs []error
	usedBy := map[string]string{}
	fail := func(path string, err error) {
		errs = append(errs, &FieldError{Path: path + suffix, Err: err})
	}
	check := func(path string, mount *VolumeMount, regions []string) {
		if mount == nil || mount.Defines() {
			return
		}
		volume, declared := volumes[mount.Name]
		if !declared {
			fail(path+".volume.name", fmt.Errorf("%w: %s", ErrVolumeUnknown, mount.Name))
			return
		}
		if other, taken := usedBy[mount.Name]; taken {
			fail(path+".volume.name", fmt.Errorf("%w: %s uses %s", ErrVolumeShared, other, mount.Name))
		}
		usedBy[mount.Name] = path
		if !slices.Equal(regions, []string{volume.Region}) {
			fail(path+".regions", fmt.Errorf("%w: %s is in %s", ErrVolumeRegions, mount.Name, volume.Region))
		}
	}
	for _, name := range sortedKeys(services) {
		service := services[name]
		check(servicePath(name), service.Volume, sortedKeys(service.Regions))
		scales := slices.ContainsFunc(slices.Collect(maps.Values(service.Regions)), Region.scales)
		if service.Volume != nil && scales {
			fail(servicePath(name)+".regions", ErrVolumeReplicas)
		}
	}
	for _, name := range sortedKeys(jobs) {
		check(entryPath(keyJobs, name), jobs[name].Volume, sortedKeys(jobs[name].Regions))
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

// validateMount checks that a mount has a folder and names or defines its volume; the API checks the folder and user.
func validateMount(path string, mount *VolumeMount) []error {
	if mount == nil {
		return nil
	}
	hasVolume := mount.Name != "" || mount.Defines()
	if mount.Path == "" || !hasVolume {
		return []error{&FieldError{Path: path + ".volume", Err: ErrVolumeMount}}
	}
	return nil
}
