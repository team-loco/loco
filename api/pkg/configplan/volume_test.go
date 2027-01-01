package configplan

import (
	"strings"
	"testing"
	"time"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
)

const (
	dataVolume   = "pgdata"
	tenGibibytes = "10Gi"
)

func volumeInput(region, size string, disk *Disk) Input {
	in := input(nil)
	in.Volumes = map[string]locofile.Volume{dataVolume: {Region: region, Size: size}}
	in.Clusters[0].Volumes = true
	in.VolumeRetention = 48 * time.Hour
	if disk != nil {
		in.Live = []Service{{
			Name: dataVolume, Type: resourcev1.ResourceType_RESOURCE_TYPE_VOLUME, Partial: testPartial, Disk: disk,
			State: State{Volume: &Volume{Region: testRegion, SizeGiB: 10}},
		}}
	}
	return in
}

func TestAVolumeChangesOnlyByGrowing(t *testing.T) {
	free := func(gib int64) *int64 { return new(gib * bytesPerGiB) }
	for name, test := range map[string]struct {
		region, size string
		disk         *Disk
		want         error
		path         string
	}{
		"smaller": {
			size: "9Gi", disk: &Disk{Storage: true}, want: ErrVolumeShrinks, path: pathSize,
		},
		"another region": {
			region: "eu-de-1", size: tenGibibytes, disk: &Disk{Storage: true}, want: ErrVolumeRegionFixed, path: PathRegion,
		},
		"more than the disk has room for": {
			size: "15Gi", disk: &Disk{Storage: true, LargestFreeBytes: free(4)}, want: ErrVolumeNoRoom, path: pathSize,
		},
		"while it is being deleted": {
			size: tenGibibytes, disk: &Disk{Storage: true, Deleting: true}, want: ErrVolumeDeleted,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if test.region == "" {
				test.region = testRegion
			}
			if got := onlyError(
				t,
				compute(t, volumeInput(test.region, test.size, test.disk)),
				test.want,
			); got.Path != test.path {
				t.Errorf("error path = %q, want %q", got.Path, test.path)
			}
		})
	}
	op := onlyOperation(t, compute(t, volumeInput(testRegion, "14Gi", &Disk{Storage: true, LargestFreeBytes: free(4)})))
	if op.Destructive || len(op.Changes) != 1 ||
		op.Changes[0] != (Change{Path: pathSize, Before: tenGibibytes, After: "14Gi"}) {
		t.Errorf("operation = %+v, want the size alone", op)
	}
}

func TestDroppingAVolumeNamesWhenItsFilesGo(t *testing.T) {
	for name, test := range map[string]struct{ preview, want string }{
		"standard environment": {want: "after 48 hours; until then, loco volume restore pgdata keeps them"},
		"preview":              {preview: "pr-7", want: "at once; they cannot be recovered"},
	} {
		t.Run(name, func(t *testing.T) {
			in := volumeInput(testRegion, tenGibibytes, &Disk{})
			in.Volumes, in.Preview = nil, test.preview
			op := onlyOperation(t, compute(t, in))
			if op.Kind != KindDelete || !op.Destructive || !strings.Contains(strings.Join(op.Warnings, ""), test.want) {
				t.Errorf("operation = %+v, want a destructive delete that warns %q", op, test.want)
			}
		})
	}
	in := volumeInput(testRegion, tenGibibytes, &Disk{Deleting: true})
	in.Volumes = nil
	if plan := compute(t, in); len(plan.Operations) != 0 {
		t.Errorf("operations = %+v, want none for a volume that is already being deleted", plan.Operations)
	}
}

func TestOnlyAnUpdateThatRestartsAVolumesUserWarnsOfAnOutage(t *testing.T) {
	mounted := func(name string) State {
		return State{
			Image: testPinned, Mount: &locofile.VolumeMount{Name: name, Path: "/data"},
			Regions: map[string]Region{testRegion: {CPU: testCPU, Memory: testMemory, MinReplicas: 1, MaxReplicas: 1}},
		}
	}
	change := func(edit func(*State)) State {
		state := mounted(dataVolume)
		edit(&state)
		return state
	}
	anotherPort := change(func(s *State) { s.Port = new(int32(6379)) })
	for name, test := range map[string]struct {
		desired State
		stopped bool
		want    string
	}{
		"another port":          {desired: anotherPort, want: "the service is down in between"},
		"a service that stands": {desired: anotherPort, stopped: true},
		"another volume":        {desired: mounted("other"), want: "the files stay on the volume pgdata"},
		"no volume":             {desired: change(func(s *State) { s.Mount = nil }), want: "detaches the volume pgdata"},
	} {
		t.Run(name, func(t *testing.T) {
			current := Service{
				Name:  workerService,
				Type:  resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
				State: mounted(dataVolume),
			}
			if !test.stopped {
				current.RunningRegions = []string{testRegion}
			}
			warnings := strings.Join(Update(current, test.desired).Warnings, "; ")
			if !strings.Contains(warnings, test.want) || test.want == "" && warnings != "" {
				t.Errorf("warnings = %q, want %q", warnings, test.want)
			}
		})
	}
}
