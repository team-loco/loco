package service

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/api/reqctx"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	consumerName        = "consumer"
	consumerVariable    = "TARGET"
	plannedDeletionFile = "version: 1\npartial: " + planPartial + "\nservices:"
	plannedConsumer     = `
  consumer:
    image: nginx:1.27
    env: { TARGET: "${{ old.PRIVATE_HOST }}" }
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`
)

// saveSettingsIn stores the variables of a resource in one environment.
func (f *deployFixture) saveSettingsIn(t *testing.T, id, environmentID uuid.UUID, env map[string]string) {
	t.Helper()
	if _, err := f.queries.UpsertResourceEnvironment(t.Context(), genDb.UpsertResourceEnvironmentParams{
		ResourceID: id, EnvironmentID: environmentID, WorkspaceID: f.workspaceID(t), Spec: []byte("{}"), SpecVersion: 1,
	}); err != nil {
		t.Fatalf("save spec: %v", err)
	}
	run := &resourcev1.RunSettings{Env: env}
	if err := recordRunSettings(t.Context(), f.queries, id, environmentID, run); err != nil {
		t.Fatalf("save run: %v", err)
	}
}

func (f *deployFixture) deleteResource(t *testing.T) error {
	t.Helper()
	server := NewResourceServer(
		f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter, limits.Defaults(), nil, nil, nil, nil,
	)
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{UserID: f.userID, Scopes: f.adminScopes(t)})
	_, err := server.DeleteResource(ctx, &resourcev1.DeleteResourceRequest{ResourceId: f.resourceID.String()})
	return err
}

func TestAReferencedResourceKeepsItsSlugAndIsNotDeleted(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	stagingID := f.addStagingEnvironment(t)
	target, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	consumer := f.otherResource(t, consumerName)
	refers := map[string]string{consumerVariable: "http://" + ref(target.Slug, varref.PrivateHost)}
	f.saveSettingsIn(t, consumer, stagingID, refers)

	changes := map[string]func() error{
		"change the slug": func() error {
			return updateKeys(t, f, &resourcev1.UpdateResourceRequest{Slug: new(testNewSlug)})
		},
		"delete the resource": func() error { return f.deleteResource(t) },
	}
	for name, change := range changes {
		if err = change(); !errors.Is(err, ErrResourceInUse) ||
			!strings.Contains(err.Error(), consumerName+" in "+stagingName) {
			t.Fatalf("%s: %v, want %v naming %s in %s", name, err, ErrResourceInUse, consumerName, stagingName)
		}
	}
	if err = updateKeys(t, f, &resourcev1.UpdateResourceRequest{
		Name: new("Renamed"), Slug: new(target.Slug),
	}); err != nil {
		t.Fatalf("change only the name: %v", err)
	}

	mentions := map[string]string{consumerVariable: "http://" + target.Slug + ".example.com"}
	f.saveSettingsIn(t, consumer, stagingID, mentions)
	preview := f.addPreview(t, f.envID, "pr-7", time.Now().Add(time.Hour))
	f.saveSettingsIn(t, consumer, preview, refers)
	f.saveSettingsIn(t, f.resourceID, f.envID, refers)
	err = updateKeys(t, f, &resourcev1.UpdateResourceRequest{Slug: new(testNewSlug)})
	if !errors.Is(err, ErrResourceInUse) {
		t.Fatalf("change the slug its own variables refer to: %v, want %v", err, ErrResourceInUse)
	}
	if err = f.deleteResource(t); err != nil {
		t.Fatalf("delete with only its own, a preview's and a plain mention left: %v", err)
	}
}

func TestResourceInUseNamesAtMostTenUsers(t *testing.T) {
	t.Parallel()
	if err := resourceInUse(nil); err != nil {
		t.Fatalf("no users: %v", err)
	}
	err := resourceInUse(slices.Repeat([]string{consumerName}, maxNamedUsers+2))
	if !errors.Is(err, ErrResourceInUse) || strings.Count(err.Error(), consumerName) != maxNamedUsers ||
		!strings.Contains(err.Error(), "and 2 more") {
		t.Fatalf("twelve users: %v, want ten named and 2 more", err)
	}
}

func TestApplyRefusesToDeleteAServiceAnotherEnvironmentRefersTo(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	f.addResource(t, planOld, planPartial)
	stagingID := f.addStagingEnvironment(t)
	consumer := f.otherResource(t, consumerName)
	f.saveSettingsIn(t, consumer, stagingID, map[string]string{consumerVariable: ref(planOld, varref.PrivateHost)})

	opts := applyOptions{confirmDestructive: true}
	_, err := applyFile(t, f, emptyServicesFile, opts, f.adminScopes(t))
	if !errors.Is(err, ErrResourceInUse) || !strings.Contains(err.Error(), consumerName+" in "+stagingName) {
		t.Fatalf("Apply: %v, want %v naming %s in %s", err, ErrResourceInUse, consumerName, stagingName)
	}
	if !f.hasResource(t, planOld) {
		t.Fatal("the refused apply deleted the service")
	}

	turnedOff := plannedDeletionFile + strings.Replace(plannedConsumer, "${{ old.PRIVATE_HOST }}", "none", 1) +
		"    environments: { " + stagingName + ": { enabled: false } }\n"
	f.setPartial(t, consumerName)
	if _, err = applyFile(t, f, turnedOff, opts, f.adminScopes(t)); err != nil {
		t.Fatalf("Apply with %s turned off in %s: %v", consumerName, stagingName, err)
	}
	if f.hasResource(t, planOld) {
		t.Fatal("the service remains after the apply that dropped it")
	}
}

func planErrorOf(resp *planv1.PlanResponse, service, text string) bool {
	return slices.ContainsFunc(resp.GetErrors(), func(e *planv1.PlanError) bool {
		return e.GetService() == service && strings.Contains(e.GetMessage(), text)
	})
}

func TestPlanRefusesToDeleteAReferencedService(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	f.addResource(t, planOld, planPartial)
	consumer := f.otherResource(t, consumerName)
	refers := map[string]string{consumerVariable: ref(planOld, varref.PrivateHost)}
	f.saveSettingsIn(t, consumer, f.envID, refers)

	planOf := func(file string) *planv1.PlanResponse {
		t.Helper()
		resp, err := plan(t, f, file, f.workspaceReadScopes(t))
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		return resp
	}
	if resp := planOf(emptyServicesFile); !planErrorOf(resp, planOld, consumerName) {
		t.Fatalf("errors = %v, want one on %s naming %s", resp.GetErrors(), planOld, consumerName)
	}
	if resp := planOf(plannedDeletionFile + plannedConsumer); !planErrorOf(resp, consumerName, consumerVariable) {
		t.Fatalf("errors = %v, want one on the file's %s", resp.GetErrors(), consumerName)
	}
	withoutReference := strings.Replace(plannedConsumer, "${{ old.PRIVATE_HOST }}", "none", 1)
	if resp := planOf(plannedDeletionFile + withoutReference); len(resp.GetErrors()) != 0 {
		t.Fatalf("errors with the reference dropped in the same file = %v, want none", resp.GetErrors())
	}
}
