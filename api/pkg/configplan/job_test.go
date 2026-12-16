package configplan

import (
	"errors"
	"reflect"
	"strconv"
	"testing"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"

	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/observabilityconfig"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	backupJob       = "backup"
	nightlySchedule = "0 3 * * *"
)

func fileJob() locofile.Job {
	return locofile.Job{
		Image:    testImage,
		Schedule: nightlySchedule,
		Env:      map[string]string{logLevelKey: logLevelInfo},
		Regions:  map[string]locofile.JobRegion{testRegion: {CPU: testCPU, Memory: testMemory}},
	}
}

func liveJobState() State {
	return State{
		Observability: observabilityconfig.Defaults(),
		Image:         testPinned,
		Env:           map[string]string{logLevelKey: logLevelInfo},
		Regions:       map[string]Region{testRegion: JobRegion(testCPU, testMemory)},
		Job:           &Job{Schedule: nightlySchedule, Timezone: converter.JobTimeZoneUTC},
	}
}

func jobInput(jobs map[string]locofile.Job, live ...Service) Input {
	in := input(nil, live...)
	in.Jobs = jobs
	return in
}

func TestNewJobIsACreateWithoutReplicas(t *testing.T) {
	op := onlyOperation(t, compute(t, jobInput(map[string]locofile.Job{backupJob: fileJob()})))
	if op.Kind != KindCreate || op.NeedsDeploy {
		t.Fatalf("operation = %+v, want a create of an image job", op)
	}
	want := []Change{
		{Path: logLevelPath, After: logLevelInfo},
		{Path: pathImage, After: testPinned},
		{Path: pathInjectOtel, After: strconv.FormatBool(true)},
		{Path: pathTraceSampling, After: "100"},
		{Path: PathPaused, After: strconv.FormatBool(false)},
		{Path: "regions.us-ca-1.cpu", After: testCPU},
		{Path: "regions.us-ca-1.memory", After: testMemory},
		{Path: pathSchedule, After: nightlySchedule},
		{Path: pathTimezone, After: converter.JobTimeZoneUTC},
	}
	if !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("changes = %v, want %v", op.Changes, want)
	}
}

func TestJobScheduleAndPauseChangesMakeAnUpdate(t *testing.T) {
	job := fileJob()
	job.Schedule = "@hourly"
	job.Paused = true
	job.Retries = new(int32(2))
	live := Service{
		Name:           backupJob,
		Type:           resourcev1.ResourceType_RESOURCE_TYPE_JOB,
		Partial:        testPartial,
		RunningRegions: []string{testRegion},
		State:          liveJobState(),
	}
	op := onlyOperation(t, compute(t, jobInput(map[string]locofile.Job{backupJob: job}, live)))
	want := []Change{
		{Path: PathPaused, Before: strconv.FormatBool(false), After: "true"},
		{Path: pathRetries, After: "2"},
		{Path: pathSchedule, Before: nightlySchedule, After: "@hourly"},
	}
	if op.Kind != KindUpdate || !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("operation = %+v, want an update with changes %v", op, want)
	}
}

func TestJobMatchingTheFileHasNoOperation(t *testing.T) {
	live := Service{
		Name:           backupJob,
		Type:           resourcev1.ResourceType_RESOURCE_TYPE_JOB,
		Partial:        testPartial,
		RunningRegions: []string{testRegion},
		State:          liveJobState(),
	}
	plan := compute(t, jobInput(map[string]locofile.Job{backupJob: fileJob()}, live))
	if len(plan.Operations) != 0 || len(plan.Errors) != 0 {
		t.Fatalf("plan = %+v, want no operation", plan)
	}
}

func TestNameOfAnotherKindIsAnError(t *testing.T) {
	service := Service{Name: backupJob, Partial: testPartial, RunningRegions: []string{testRegion}, State: liveState()}
	onlyError(t, compute(t, jobInput(map[string]locofile.Job{backupJob: fileJob()}, service)), ErrKindChanged)

	job := Service{
		Name:    webService,
		Type:    resourcev1.ResourceType_RESOURCE_TYPE_JOB,
		Partial: testPartial,
		State:   liveJobState(),
	}
	onlyError(t, compute(t, input(map[string]locofile.Service{webService: fileService()}, job)), ErrKindChanged)
}

func TestJobTheFileDropsIsDeleted(t *testing.T) {
	live := Service{
		Name:           backupJob,
		Type:           resourcev1.ResourceType_RESOURCE_TYPE_JOB,
		Partial:        testPartial,
		RunningRegions: []string{testRegion},
		State:          liveJobState(),
	}
	op := onlyOperation(t, compute(t, jobInput(nil, live)))
	if op.Kind != KindDelete || !op.Destructive {
		t.Fatalf("operation = %+v, want a destructive delete", op)
	}
}

func TestJobHasNoOutputsForReferences(t *testing.T) {
	service := fileService()
	service.Env["BACKUP"] = "${{ backup.LOG_LEVEL }}"
	in := jobInput(map[string]locofile.Job{backupJob: fileJob()})
	in.Services = map[string]locofile.Service{webService: service}
	plan := compute(t, in)
	if len(plan.Errors) != 1 || plan.Errors[0].Service != webService || plan.Errors[0].Path != "env.BACKUP" {
		t.Fatalf("errors = %v, want the reference to the job refused", plan.Errors)
	}
	if errors.Is(plan.Errors[0].Err, ErrKindChanged) {
		t.Fatalf("error = %v, want a reference error", plan.Errors[0].Err)
	}
}

func TestJobScheduleIsCheckedAgainstTheSmallestInterval(t *testing.T) {
	job := fileJob()
	job.Schedule = "* * * * *"
	in := jobInput(map[string]locofile.Job{backupJob: job})
	in.Defaults.JobMinInterval = 300
	planErr := onlyError(t, compute(t, in), locoControllerV1.ErrCronScheduleTooOften)
	if planErr.Path != pathSchedule {
		t.Fatalf("path = %q, want %q", planErr.Path, pathSchedule)
	}

	job.Schedule = "every minute"
	plan := compute(t, jobInput(map[string]locofile.Job{backupJob: job}))
	if len(plan.Errors) != 1 || plan.Errors[0].Path != pathSchedule {
		t.Fatalf("errors = %v, want one on the schedule", plan.Errors)
	}
}

func TestDisablingANameOfAnotherKindIsAnError(t *testing.T) {
	service := Service{Name: backupJob, Partial: testPartial, RunningRegions: []string{testRegion}, State: liveState()}
	in := jobInput(nil, service)
	in.Disabled = map[string]resourcev1.ResourceType{backupJob: resourcev1.ResourceType_RESOURCE_TYPE_JOB}
	onlyError(t, compute(t, in), ErrKindChanged)
}

func TestOperationsNameTheirKind(t *testing.T) {
	live := Service{
		Name:           backupJob,
		Type:           resourcev1.ResourceType_RESOURCE_TYPE_JOB,
		Partial:        testPartial,
		RunningRegions: []string{testRegion},
		State:          liveJobState(),
	}
	if op := onlyOperation(t, compute(t, jobInput(nil, live))); op.Type != resourcev1.ResourceType_RESOURCE_TYPE_JOB {
		t.Fatalf("delete = %+v, want it marked as a job", op)
	}
	if op := onlyOperation(
		t,
		compute(t, jobInput(map[string]locofile.Job{backupJob: fileJob()})),
	); op.Type != resourcev1.ResourceType_RESOURCE_TYPE_JOB {
		t.Fatalf("create = %+v, want it marked as a job", op)
	}
}
