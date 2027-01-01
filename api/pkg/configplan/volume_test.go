package configplan

import (
	"slices"
	"strings"
	"testing"
	"time"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
)

const (
	dataVolume   = "pgdata"
	tenGibibytes = "10Gi"
	otherVolume  = "other"
	volumeFolder = "/data"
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

func TestAVolumeChangesOnlyItsSize(t *testing.T) {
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
		"smaller than its disk": {
			size: "8Gi", disk: &Disk{Storage: true, SizeGiB: new(int32(9))}, want: ErrVolumeShrinks, path: pathSize,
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
	// Taking a size back needs no room.
	full := &Disk{Storage: true, SizeGiB: new(int32(5)), LargestFreeBytes: free(0)}
	op = onlyOperation(t, compute(t, volumeInput(testRegion, "5Gi", full)))
	if len(op.Changes) != 1 || op.Changes[0] != (Change{Path: pathSize, Before: tenGibibytes, After: "5Gi"}) {
		t.Errorf("operation = %+v, want the size that the disk has", op)
	}
}

func TestDroppingAVolumeNamesWhenItsFilesGo(t *testing.T) {
	for name, test := range map[string]struct{ preview, want string }{
		"standard environment": {want: "after 48 hours, once no version runs with it"},
		"preview":              {preview: "pr-7", want: "once no version runs with it; they cannot be recovered"},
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
			Image: testPinned, Mount: &locofile.VolumeMount{Name: name, Path: volumeFolder},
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
		"another volume":        {desired: mounted(otherVolume), want: "does not get the files of pgdata"},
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

func TestTurningAServiceOffDetachesAVolumeTheFileDoesNotGiveIt(t *testing.T) {
	const service, job = resourcev1.ResourceType_RESOURCE_TYPE_SERVICE, resourcev1.ResourceType_RESOURCE_TYPE_JOB
	mount := &locofile.VolumeMount{Name: dataVolume, Path: volumeFolder}
	detached := []Change{{Path: "volume.name", Before: dataVolume}, {Path: "volume.path", Before: volumeFolder}}
	stopped := append([]Change{disabledChange}, detached...)
	for name, test := range map[string]struct {
		file      Disabled
		running   bool
		unmanaged bool
		kind      Kind
		changes   []Change
	}{
		"off, volume dropped":          {kind: KindUpdate, changes: detached},
		"off, volume kept":             {file: Disabled{Mount: mount}},
		"off and outside the file":     {unmanaged: true},
		"running, volume dropped":      {running: true, kind: KindUpdate, changes: stopped},
		"running and outside the file": {running: true, unmanaged: true, kind: KindImport, changes: stopped},
		"running, volume kept": {
			file: Disabled{Mount: mount}, running: true, kind: KindUpdate, changes: []Change{disabledChange},
		},
		"off, another volume": {
			file: Disabled{Mount: &locofile.VolumeMount{Name: otherVolume}},
			kind: KindUpdate, changes: detached,
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := input(nil, volumeServiceState(mount, test.running, test.unmanaged))
			test.file.Type = service
			in.Disabled = map[string]Disabled{workerService: test.file}
			plan := compute(t, in)
			if test.changes == nil {
				if len(plan.Operations) != 0 {
					t.Errorf("operations = %+v, want none", plan.Operations)
				}
				return
			}
			op := onlyOperation(t, plan)
			if op.Kind != test.kind || !op.Destructive || !slices.Equal(op.Changes, test.changes) {
				t.Errorf("operation = %+v, want a destructive %v with %v", op, test.kind, test.changes)
			}
		})
	}
	in := input(nil, volumeServiceState(mount, false, false))
	in.Disabled = map[string]Disabled{workerService: {Type: job}}
	onlyError(t, compute(t, in), ErrKindChanged)
}

// volumeServiceState is a service with the volume.
func volumeServiceState(mount *locofile.VolumeMount, running, unmanaged bool) Service {
	service := Service{
		Name: workerService, Type: resourcev1.ResourceType_RESOURCE_TYPE_SERVICE, Partial: testPartial,
		State: State{Image: testPinned, Mount: mount},
	}
	if running {
		service.RunningRegions = []string{testRegion}
	}
	if unmanaged {
		service.Partial = ""
	}
	return service
}

func TestAServiceThatIsOffKeepsTheVolumeItDefinesAndCreatesNone(t *testing.T) {
	off := map[string]Disabled{workerService: {
		Type:  resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
		Mount: &locofile.VolumeMount{Name: dataVolume, Size: tenGibibytes, Path: volumeFolder},
	}}
	for name, disk := range map[string]*Disk{
		"no volume yet":             nil,
		"a volume":                  {Storage: true},
		"a volume that was deleted": {Deleting: true},
	} {
		t.Run(name, func(t *testing.T) {
			in := volumeInput(testRegion, tenGibibytes, disk)
			in.Disabled = off
			if plan := compute(t, in); len(plan.Errors) != 0 || len(plan.Operations) != 0 {
				t.Errorf("plan = %+v, want no operations and no errors", plan)
			}
		})
	}
	taken := volumeInput(testRegion, tenGibibytes, nil)
	taken.Disabled = off
	taken.Live = []Service{{
		Name: dataVolume, Type: resourcev1.ResourceType_RESOURCE_TYPE_BUCKET, Partial: testPartial,
	}}
	onlyError(t, compute(t, taken), ErrKindChanged)
}
