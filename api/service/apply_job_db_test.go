package service

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	applyJob     = "backup"
	applyJobFile = "version: 1\npartial: web\njobs:\n" + `  backup:
    image: nginx:1.27
    command: [/bin/backup]
    schedule: "0 3 * * *"
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi }
`
)

func (f *deployFixture) jobPayload(t *testing.T, res genDb.Resource) *locoControllerV1.CronSpec {
	t.Helper()
	placement, err := f.queries.GetResourceEnvironmentPlacement(context.Background(),
		genDb.GetResourceEnvironmentPlacementParams{EnvironmentID: f.envID, ResourceID: res.ID, ClusterID: f.clusterID})
	if err != nil {
		t.Fatalf("get placement: %v", err)
	}
	var payload locoControllerV1.PlacementPayload
	if decodeErr := json.Unmarshal(placement.DesiredSpec, &payload); decodeErr != nil {
		t.Fatalf("decode desired spec: %v", decodeErr)
	}
	if payload.AppSpec.CronSpec == nil {
		t.Fatalf("placement = %+v, want a job spec", payload.AppSpec)
	}
	return payload.AppSpec.CronSpec
}

func TestApplyCreatesAJobAndDeploysItsSchedule(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)

	resp, err := applyFile(t, f, applyJobFile, applyOptions{}, f.applyScopes(t))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if started := resp.GetDeployments(); len(started) != 1 || started[0].GetService() != applyJob {
		t.Fatalf("deployments = %v, want one for the job", started)
	}
	res, found := f.resourceByName(t, applyJob)
	if !found || res.Type != genDb.ResourceTypeJob || derefString(res.Partial) != planPartial {
		t.Fatalf("resource = %+v found %v, want a job owned by %s", res, found, planPartial)
	}
	job := f.jobPayload(t, res)
	want := locoControllerV1.CronSpec{
		Container: job.Container, Resources: job.Resources, Retries: job.Retries,
		Schedule: "0 3 * * *", TimeZone: converter.JobTimeZoneUTC, TimeoutSeconds: testServiceDefaults().JobTimeout,
	}
	if !reflect.DeepEqual(*job, want) || !slices.Equal(job.Container.Command, []string{"/bin/backup"}) {
		t.Fatalf("job spec = %+v, want the file's schedule and command with the API defaults", job)
	}

	again, err := plan(t, f, applyJobFile, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan after apply: %v", err)
	}
	if len(again.GetOperations()) != 0 || len(again.GetErrors()) != 0 {
		t.Fatalf("plan after apply = %v, want no operations", again)
	}
}

func TestApplyPausesAJobWithoutANewVersion(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	applyOK(t, f, applyJobFile, applyOptions{})
	res, _ := f.resourceByName(t, applyJob)

	paused := strings.Replace(applyJobFile, "    regions:", "    paused: true\n    regions:", 1)
	resp, err := applyFile(t, f, paused, applyOptions{}, f.applyScopes(t))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(resp.GetDeployments()) != 0 {
		t.Fatalf("deployments = %v, want none for a pause", resp.GetDeployments())
	}
	if job := f.jobPayload(t, res); !job.Suspend {
		t.Fatalf("job spec = %+v, want the schedule suspended", job)
	}

	hourly := strings.Replace(applyJobFile, "0 3 * * *", "@hourly", 1)
	resp, err = applyFile(t, f, hourly, applyOptions{}, f.applyScopes(t))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(resp.GetDeployments()) != 1 {
		t.Fatalf("deployments = %v, want a new version for the new schedule", resp.GetDeployments())
	}
	if job := f.jobPayload(t, res); job.Schedule != "@hourly" || job.Suspend {
		t.Fatalf("job spec = %+v, want the new schedule resumed", job)
	}
}

func TestPlanRefusesAJobScheduleTheClusterCannotRead(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	unreadable := strings.Replace(applyJobFile, "0 3 * * *", "@every 10s", 1)
	resp, err := plan(t, f, unreadable, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	errs := resp.GetErrors()
	if len(errs) != 1 {
		t.Fatalf("errors = %v, want one", errs)
	}
	if errs[0].GetService() != applyJob || errs[0].GetPath() != "schedule" {
		t.Fatalf("error = %v, want it on the job's schedule", errs[0])
	}
}

func TestApplyDeploysASourceJobFromItsBuild(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	file := strings.Replace(applyJobFile, "    image: nginx:1.27\n", "    dockerfile: build/Dockerfile\n", 1)
	created := applyOK(t, f, file, applyOptions{})
	if len(created.GetDeployments()) != 0 {
		t.Fatalf("deployments = %v, want none before a build exists", created.GetDeployments())
	}
	buildID := f.addSucceededBuild(t, applyJob, applyBuildDockerfile, defaultBuildContext)

	resp, err := applyBuilds(t, f, file, map[string]string{applyJob: buildID.String()})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(resp.GetDeployments()) != 1 {
		t.Fatalf("deployments = %v, want one for the job", resp.GetDeployments())
	}
	deployment, err := f.queries.GetDeploymentByID(context.Background(),
		uuid.MustParse(resp.GetDeployments()[0].GetDeploymentId()))
	if err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	spec, err := converter.DeserializeDeploymentSpec(deployment.Spec, genDb.ResourceTypeJob)
	if err != nil {
		t.Fatalf("deployment spec: %v", err)
	}
	if got := spec.GetJob().GetBuild().GetBuildId(); got != buildID.String() {
		t.Fatalf("deployment runs build %s, want %s", got, buildID)
	}
	wantCleanPlan(t, f, file)

	moved := strings.Replace(
		file,
		"    dockerfile: build/Dockerfile\n",
		"    dockerfile: build/Dockerfile\n    context: jobs\n",
		1,
	)
	replanned, err := plan(t, f, moved, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if ops := replanned.GetOperations(); len(ops) != 1 || !ops[0].GetNeedsDeploy() {
		t.Fatalf("operations = %v, want one update that needs a new build", ops)
	}
}

func TestApplyCreatesAPausedJobSuspended(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	applyOK(t, f, strings.Replace(applyJobFile, "    regions:", "    paused: true\n    regions:", 1), applyOptions{})
	res, _ := f.resourceByName(t, applyJob)
	if job := f.jobPayload(t, res); !job.Suspend {
		t.Fatalf("job spec = %+v, want the schedule suspended from the start", job)
	}
}

func TestPlanComparesTheScheduleARollbackRuns(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	first := applyOK(t, f, applyJobFile, applyOptions{})
	f.finishRollouts(t)
	hourly := strings.Replace(applyJobFile, "0 3 * * *", "@hourly", 1)
	applyOK(t, f, hourly, applyOptions{})
	f.finishRollouts(t)
	res, _ := f.resourceByName(t, applyJob)

	if _, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId:         res.ID.String(),
		EnvironmentId:      f.envID.String(),
		Regions:            []string{testRegion},
		Trigger:            deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK,
		SourceDeploymentId: first.GetDeployments()[0].GetDeploymentId(),
	}, genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: res.ID, Scope: genDb.ScopeWrite}); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	resp, err := plan(t, f, hourly, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	ops := resp.GetOperations()
	if len(ops) != 1 {
		t.Fatalf("operations = %v, want one update", ops)
	}
	schedule := slices.IndexFunc(ops[0].GetChanges(), func(change *planv1.FieldChange) bool {
		return change.GetPath() == "schedule"
	})
	if schedule < 0 || ops[0].GetChanges()[schedule].GetBefore() != "0 3 * * *" {
		t.Fatalf("changes = %v, want the rolled-back schedule replaced", ops[0].GetChanges())
	}
}
