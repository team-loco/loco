package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// seedListedBuild records a build created hour hours into the test's clock.
func (f *buildFixture) seedListedBuild(
	t *testing.T,
	resourceID uuid.UUID,
	environmentID *uuid.UUID,
	status genDb.BuildStatus,
	hour int,
) string {
	t.Helper()
	id := uuid.New()
	if _, err := f.queries.CreateBuild(t.Context(), genDb.CreateBuildParams{
		ID: id, ResourceID: resourceID, OriginEnvironmentID: environmentID,
		SourceType: buildSourceTypeUpload, SourceKey: id.String(), SourceSize: 1, Context: defaultBuildContext,
		ImageRepository: testRegistryHost, Platform: testPlatform, RequestedByAuditID: f.requestedBy,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(),
		`UPDATE builds SET status = $2, image_digest = $3, created_at = $4 WHERE id = $1`,
		id, status, testImageDigest, time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC),
	); err != nil {
		t.Fatal(err)
	}
	return id.String()
}

// listAllBuilds follows every page of req and checks that each reports the same total.
func (f *buildFixture) listAllBuilds(
	t *testing.T,
	req *buildv1.ListBuildsRequest,
	grants ...genDb.EntityScope,
) []*buildv1.Build {
	t.Helper()
	ctx := elevate(reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: grants}))
	req.PageSize, req.PageToken, req.IncludeTotalCount = 1, "", true
	var builds []*buildv1.Build
	var total int32
	for {
		page, err := f.server.ListBuilds(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		builds = append(builds, page.GetBuilds()...)
		total = page.GetTotalCount()
		if int(total) < len(builds) {
			t.Fatalf("total = %d after %d builds", total, len(builds))
		}
		if req.PageToken = page.GetNextPageToken(); req.GetPageToken() == "" {
			break
		}
	}
	if int(total) != len(builds) {
		t.Fatalf("total = %d, listed %d", total, len(builds))
	}
	return builds
}

func buildIDs(builds []*buildv1.Build) []string {
	ids := make([]string, len(builds))
	for i, build := range builds {
		ids[i] = build.GetId()
	}
	return ids
}

func TestListBuildsWorkspaceEnvironment(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	ctx := t.Context()
	resource, err := f.queries.GetResourceByID(ctx, f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	workspaceID := resource.WorkspaceID
	orgID, err := f.queries.GetOrganizationIDByWorkspaceID(ctx, workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	staging := f.addStagingEnvironment(t)
	second := f.tenant.resource(t, workspaceID, "billing", &resourcev1.ServiceSpec{})
	hidden := f.tenant.resource(t, workspaceID, "hidden", &resourcev1.ServiceSpec{})
	otherWorkspace := f.tenant.workspace(t, "other")
	foreign := f.tenant.resource(t, otherWorkspace, "foreign", &resourcev1.ServiceSpec{})

	first := f.seedListedBuild(t, f.resourceID, &f.envID, genDb.BuildStatusSucceeded, 0)
	secondBuild := f.seedListedBuild(t, second, &f.envID, genDb.BuildStatusFailed, 1)
	hiddenBuild := f.seedListedBuild(t, hidden, &f.envID, genDb.BuildStatusRunning, 2)
	f.seedListedBuild(t, f.resourceID, &staging, genDb.BuildStatusSucceeded, 3)
	f.seedListedBuild(t, foreign, &f.envID, genDb.BuildStatusSucceeded, 4)
	f.seedListedBuild(t, f.resourceID, nil, genDb.BuildStatusSucceeded, 5)
	latest := f.seedListedBuild(t, f.resourceID, &f.envID, genDb.BuildStatusRunning, 6)

	read := func(entity genDb.EntityType, id uuid.UUID) genDb.EntityScope {
		return genDb.EntityScope{EntityType: entity, EntityID: id, Scope: genDb.ScopeRead}
	}
	some := []genDb.EntityScope{
		read(genDb.EntityTypeResource, f.resourceID),
		read(genDb.EntityTypeResource, second),
		read(genDb.EntityTypeResource, foreign),
		{EntityType: genDb.EntityTypeResource, EntityID: hidden, Scope: genDb.ScopeWrite},
	}
	everything := []string{latest, hiddenBuild, secondBuild, first}
	environment := func() *buildv1.ListBuildsRequest {
		return &buildv1.ListBuildsRequest{
			WorkspaceId: workspaceID.String(), OriginEnvironmentId: new(f.envID.String()),
		}
	}

	listed := f.listAllBuilds(t, environment(), some...)
	if got, want := buildIDs(listed), []string{latest, secondBuild, first}; !slices.Equal(got, want) {
		t.Fatalf("builds = %v, want %v", got, want)
	}
	names := []string{listed[0].GetResourceName(), listed[1].GetResourceName(), listed[2].GetResourceName()}
	if want := []string{"Build Service", "billing", "Build Service"}; !slices.Equal(names, want) {
		t.Fatalf("resource names = %v, want %v", names, want)
	}

	for _, grant := range []genDb.EntityScope{
		read(genDb.EntityTypeWorkspace, workspaceID),
		read(genDb.EntityTypeOrganization, orgID),
		{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeRead},
	} {
		if got := buildIDs(f.listAllBuilds(t, environment(), grant)); !slices.Equal(got, everything) {
			t.Errorf("%s scope: builds = %v, want %v", grant.EntityType, got, everything)
		}
	}
	if got := f.listAllBuilds(t, environment(), read(genDb.EntityTypeWorkspace, otherWorkspace)); len(got) != 0 {
		t.Errorf("another workspace's grant lists %v", buildIDs(got))
	}

	mismatched := environment()
	mismatched.WorkspaceId = otherWorkspace.String()
	mismatched.OriginEnvironmentId = new(staging.String())
	bothWorkspaces := []genDb.EntityScope{
		read(genDb.EntityTypeWorkspace, workspaceID), read(genDb.EntityTypeWorkspace, otherWorkspace),
	}
	if got := f.listAllBuilds(t, mismatched, bothWorkspaces...); len(got) != 0 {
		t.Errorf("another workspace with this environment lists %v", buildIDs(got))
	}

	filtered := environment()
	filtered.Statuses = []buildv1.BuildStatus{
		buildv1.BuildStatus_BUILD_STATUS_FAILED, buildv1.BuildStatus_BUILD_STATUS_RUNNING,
	}
	got := buildIDs(f.listAllBuilds(t, filtered, some...))
	if want := []string{latest, secondBuild}; !slices.Equal(got, want) {
		t.Errorf("failed and running = %v, want %v", got, want)
	}

	filtered = environment()
	filtered.ResourceIds = []string{second.String(), hidden.String(), foreign.String()}
	got = buildIDs(f.listAllBuilds(t, filtered, some...))
	if want := []string{secondBuild}; !slices.Equal(got, want) {
		t.Errorf("filtered resources = %v, want %v", got, want)
	}

	byResource := &buildv1.ListBuildsRequest{
		ResourceId: f.resourceID.String(), OriginEnvironmentId: new(f.envID.String()),
		Statuses: []buildv1.BuildStatus{buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED},
	}
	got = buildIDs(f.listAllBuilds(t, byResource, some...))
	if want := []string{first}; !slices.Equal(got, want) {
		t.Errorf("succeeded builds of the resource = %v, want %v", got, want)
	}
}

// A named statement lets PostgreSQL switch to a generic plan, which reads the whole environment.
func TestListBuildsWorkspaceEnvironmentIsPlannedPerCall(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	config := f.pool.Config()
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	server := NewBuildServer(pool, genDb.New(pool), nil, BuildConfig{}, limits.Defaults(), GitHubBuilds{})
	resource, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = server.ListBuilds(f.ctx, &buildv1.ListBuildsRequest{
		WorkspaceId: resource.WorkspaceID.String(), OriginEnvironmentId: new(f.envID.String()), IncludeTotalCount: true,
	}); err != nil {
		t.Fatal(err)
	}
	var named int
	if err = pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_prepared_statements
		WHERE statement LIKE '-- name: %EnvironmentBuilds %'`).Scan(&named); err != nil {
		t.Fatal(err)
	}
	if named != 0 {
		t.Fatalf("%d environment build queries are named statements", named)
	}
}

func TestListBuildsRequestValidation(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	for _, request := range []*buildv1.ListBuildsRequest{
		{},
		{WorkspaceId: id},
		{OriginEnvironmentId: &id},
		{ResourceId: id, WorkspaceId: id, OriginEnvironmentId: &id},
		{ResourceId: id, ResourceIds: []string{id}},
		{ResourceId: "resource-7"},
		{WorkspaceId: id, OriginEnvironmentId: &id, ResourceIds: []string{"resource-7"}},
		{ResourceId: id, Statuses: []buildv1.BuildStatus{buildv1.BuildStatus_BUILD_STATUS_UNSPECIFIED}},
	} {
		if err := protovalidate.Validate(request); err == nil {
			t.Errorf("accepted invalid request: %v", request)
		}
	}
	for _, request := range []*buildv1.ListBuildsRequest{
		{ResourceId: id},
		{ResourceId: id, OriginEnvironmentId: &id},
		{WorkspaceId: id, OriginEnvironmentId: &id},
		{WorkspaceId: id, OriginEnvironmentId: &id, ResourceIds: []string{id}},
	} {
		if err := protovalidate.Validate(request); err != nil {
			t.Error(err)
		}
	}
}
