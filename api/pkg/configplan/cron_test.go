package configplan

import (
	"errors"
	"reflect"
	"strconv"
	"testing"

	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/observabilityconfig"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	backupCron      = "backup"
	nightlySchedule = "0 3 * * *"
)

func fileCron() locofile.Cron {
	return locofile.Cron{
		Image:    testImage,
		Schedule: nightlySchedule,
		Env:      map[string]string{logLevelKey: logLevelInfo},
		Regions:  map[string]locofile.CronRegion{testRegion: {CPU: testCPU, Memory: testMemory}},
	}
}

func liveCronState() State {
	return State{
		Observability: observabilityconfig.Defaults(),
		Image:         testPinned,
		Env:           map[string]string{logLevelKey: logLevelInfo},
		Regions:       map[string]Region{testRegion: CronRegion(testCPU, testMemory)},
		Cron:          &Cron{Schedule: nightlySchedule, Timezone: converter.CronTimeZoneUTC},
	}
}

func cronInput(crons map[string]locofile.Cron, live ...Service) Input {
	in := input(nil, live...)
	in.Crons = crons
	return in
}

func TestNewCronJobIsACreateWithoutReplicas(t *testing.T) {
	op := onlyOperation(t, compute(t, cronInput(map[string]locofile.Cron{backupCron: fileCron()})))
	if op.Kind != KindCreate || op.NeedsDeploy {
		t.Fatalf("operation = %+v, want a create of an image cron job", op)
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
		{Path: pathTimezone, After: converter.CronTimeZoneUTC},
	}
	if !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("changes = %v, want %v", op.Changes, want)
	}
}

func TestCronJobScheduleAndPauseChangesMakeAnUpdate(t *testing.T) {
	cron := fileCron()
	cron.Schedule = "@hourly"
	cron.Paused = true
	cron.Retries = new(int32(2))
	live := Service{
		Name: backupCron, Cron: true, Partial: testPartial, RunningRegions: []string{testRegion},
		State: liveCronState(),
	}
	op := onlyOperation(t, compute(t, cronInput(map[string]locofile.Cron{backupCron: cron}, live)))
	want := []Change{
		{Path: PathPaused, Before: strconv.FormatBool(false), After: "true"},
		{Path: pathRetries, After: "2"},
		{Path: pathSchedule, Before: nightlySchedule, After: "@hourly"},
	}
	if op.Kind != KindUpdate || !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("operation = %+v, want an update with changes %v", op, want)
	}
}

func TestCronJobMatchingTheFileHasNoOperation(t *testing.T) {
	live := Service{
		Name: backupCron, Cron: true, Partial: testPartial, RunningRegions: []string{testRegion},
		State: liveCronState(),
	}
	plan := compute(t, cronInput(map[string]locofile.Cron{backupCron: fileCron()}, live))
	if len(plan.Operations) != 0 || len(plan.Errors) != 0 {
		t.Fatalf("plan = %+v, want no operation", plan)
	}
}

func TestNameOfAnotherKindIsAnError(t *testing.T) {
	service := Service{Name: backupCron, Partial: testPartial, RunningRegions: []string{testRegion}, State: liveState()}
	onlyError(t, compute(t, cronInput(map[string]locofile.Cron{backupCron: fileCron()}, service)), ErrKindChanged)

	cron := Service{Name: webService, Cron: true, Partial: testPartial, State: liveCronState()}
	onlyError(t, compute(t, input(map[string]locofile.Service{webService: fileService()}, cron)), ErrKindChanged)
}

func TestCronJobTheFileDropsIsDeleted(t *testing.T) {
	live := Service{
		Name: backupCron, Cron: true, Partial: testPartial, RunningRegions: []string{testRegion},
		State: liveCronState(),
	}
	op := onlyOperation(t, compute(t, cronInput(nil, live)))
	if op.Kind != KindDelete || !op.Destructive {
		t.Fatalf("operation = %+v, want a destructive delete", op)
	}
}

func TestCronJobHasNoOutputsForReferences(t *testing.T) {
	service := fileService()
	service.Env["BACKUP"] = "${{ backup.LOG_LEVEL }}"
	in := cronInput(map[string]locofile.Cron{backupCron: fileCron()})
	in.Services = map[string]locofile.Service{webService: service}
	plan := compute(t, in)
	if len(plan.Errors) != 1 || plan.Errors[0].Service != webService || plan.Errors[0].Path != "env.BACKUP" {
		t.Fatalf("errors = %v, want the reference to the cron job refused", plan.Errors)
	}
	if errors.Is(plan.Errors[0].Err, ErrKindChanged) {
		t.Fatalf("error = %v, want a reference error", plan.Errors[0].Err)
	}
}

func TestCronScheduleIsCheckedAgainstTheSmallestInterval(t *testing.T) {
	cron := fileCron()
	cron.Schedule = "* * * * *"
	in := cronInput(map[string]locofile.Cron{backupCron: cron})
	in.Defaults.CronMinInterval = 300
	planErr := onlyError(t, compute(t, in), locoControllerV1.ErrCronScheduleTooOften)
	if planErr.Path != pathSchedule {
		t.Fatalf("path = %q, want %q", planErr.Path, pathSchedule)
	}

	cron.Schedule = "every minute"
	plan := compute(t, cronInput(map[string]locofile.Cron{backupCron: cron}))
	if len(plan.Errors) != 1 || plan.Errors[0].Path != pathSchedule {
		t.Fatalf("errors = %v, want one on the schedule", plan.Errors)
	}
}

func TestDisablingANameOfAnotherKindIsAnError(t *testing.T) {
	service := Service{Name: backupCron, Partial: testPartial, RunningRegions: []string{testRegion}, State: liveState()}
	in := cronInput(nil, service)
	in.Disabled = map[string]bool{backupCron: true}
	onlyError(t, compute(t, in), ErrKindChanged)
}

func TestOperationsNameTheirKind(t *testing.T) {
	live := Service{
		Name: backupCron, Cron: true, Partial: testPartial, RunningRegions: []string{testRegion},
		State: liveCronState(),
	}
	if op := onlyOperation(t, compute(t, cronInput(nil, live))); !op.Cron {
		t.Fatalf("delete = %+v, want it marked as a cron job", op)
	}
	if op := onlyOperation(t, compute(t, cronInput(map[string]locofile.Cron{backupCron: fileCron()}))); !op.Cron {
		t.Fatalf("create = %+v, want it marked as a cron job", op)
	}
}
