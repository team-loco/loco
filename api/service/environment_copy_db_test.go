package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
)

const (
	copyKeptSecret   = "API_KEY"
	copyUnreadSecret = "UNREAD"
	copyInstallation = 4463
	copyDatabaseURL  = "postgres://prod"
	copyEnvironment  = "review"
)

// copyFixture is a service running in production in us-va-1, with a hostname, a GitHub source and
// a variable reading DATABASE_URL and API_KEY, and an empty staging environment that already sets
// API_KEY.
type copyFixture struct {
	*deployFixture
	staging   uuid.UUID
	workspace uuid.UUID
	provider  secretkeys.Provider
}

func newCopyFixture(t *testing.T) *copyFixture {
	t.Helper()
	f := &copyFixture{deployFixture: prepareRegionSave(t, false), provider: testKeys("k1")}
	f.workspace = f.workspaceID(t)
	targets, revision := regionTargets(t, f.deployFixture)
	if err := updateResourceRegions(t, f.deployFixture, moveRegion(targets, otherRegion), revision); err != nil {
		t.Fatal(err)
	}
	f.staging = f.addStagingEnvironment(t)
	f.setSecrets(t, f.envID, map[string]string{
		databaseURLName: copyDatabaseURL, copyKeptSecret: "prod-key", copyUnreadSecret: "unread",
	})
	f.setSecrets(t, f.staging, map[string]string{copyKeptSecret: "staging-key"})
	service := imageService()
	service.Env = secretEnvOf([]string{databaseURLName, copyKeptSecret})
	service.Env["PLAIN"] = "plain"
	if _, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}, f.workspaceScope(genDb.ScopeRead)); err != nil {
		t.Fatal(err)
	}
	f.addDomain(t, "svc."+testAppDomain)
	if _, err := f.pool.Exec(t.Context(),
		`INSERT INTO github_installations (id, org_id, account_login) VALUES ($1, $2, 'acme')`,
		copyInstallation, f.tenant.orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.queries.UpsertGitHubSource(t.Context(), genDb.UpsertGitHubSourceParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, InstallationID: copyInstallation,
		Repository: "acme/svc", Branch: githubBuildBranch, Folder: ".", AutoDeploy: new(false),
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *copyFixture) workspaceScope(scope genDb.Scope) genDb.EntityScope {
	return genDb.EntityScope{EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspace, Scope: scope}
}

func (f *copyFixture) setSecrets(t *testing.T, environmentID uuid.UUID, values map[string]string) {
	t.Helper()
	server := NewSecretServer(f.pool, f.queries, f.provider, testSecretConfig(), limits.Defaults())
	if _, err := server.SetSecrets(f.tenant.owner(t), &secretv1.SetSecretsRequest{
		EnvironmentId: environmentID.String(), Values: values,
	}); err != nil {
		t.Fatalf("set secrets: %v", err)
	}
}

// secrets is every people-set secret of the environment with its value.
func (f *copyFixture) secrets(t *testing.T, environmentID uuid.UUID) map[string]string {
	t.Helper()
	env, err := f.queries.GetEnvironmentByID(t.Context(), environmentID)
	if err != nil {
		t.Fatal(err)
	}
	_, dek, err := environmentDEK(t.Context(), f.queries, f.provider, environmentID)
	if err != nil {
		t.Fatal(err)
	}
	defer secretkeys.Zero(dek)
	rows, err := f.queries.ListEnvironmentSecretCiphertexts(t.Context(), environmentID)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, row := range rows {
		plaintext, openErr := openSecret(dek, secretTarget{env: env}, genDb.ListSecretCiphertextsRow(row))
		if openErr != nil {
			t.Fatal(openErr)
		}
		values[row.Name] = string(plaintext)
	}
	return values
}

func (f *copyFixture) environments() *EnvironmentServer {
	return NewEnvironmentServer(f.pool, f.queries, f.provider, limits.Defaults(), nil, nil)
}

func (f *copyFixture) add(t *testing.T, ctx context.Context) error {
	t.Helper()
	_, err := f.environments().AddResource(ctx, &environmentv1.AddResourceRequest{
		EnvironmentId: f.staging.String(), ResourceId: f.resourceID.String(), SourceEnvironmentId: f.envID.String(),
	})
	return err
}

// resourceEnvironment is the resource's settings in the environment as GetResource returns them.
func (f *copyFixture) resourceEnvironment(t *testing.T, environmentID uuid.UUID) *resourcev1.ResourceEnvironment {
	t.Helper()
	server := NewResourceServer(f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter, limits.Defaults(),
		nil, nil, nil, nil)
	res, err := server.GetResource(f.tenant.owner(t), &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.resourceID.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range res.GetResource().GetEnvironments() {
		if env.GetEnvironmentId() == environmentID.String() {
			return env
		}
	}
	return nil
}

func TestAddResourceCopiesSettingsSourceAndSecretsWithoutDeploying(t *testing.T) {
	t.Parallel()
	f := newCopyFixture(t)
	if f.resourceEnvironment(t, f.staging) != nil {
		t.Fatal("the service has settings in staging before the copy")
	}
	if err := f.add(t, f.tenant.owner(t)); err != nil {
		t.Fatal(err)
	}

	source, copied := f.resourceEnvironment(t, f.envID), f.resourceEnvironment(t, f.staging)
	if copied == nil {
		t.Fatal("GetResource shows no settings in staging after the copy")
	}
	if !proto.Equal(copied.GetSpec(), source.GetSpec()) ||
		!proto.Equal(copied.GetFailurePolicy(), source.GetFailurePolicy()) {
		t.Fatalf("staging settings = %v, want production's %v", copied, source)
	}
	if copied.GetRevision() != 1 {
		t.Fatalf("staging revision = %d, want a fresh 1", copied.GetRevision())
	}
	if n := countRows(
		t,
		f.pool,
		`SELECT count(*) FROM deployment_requests WHERE environment_id = $1`,
		f.staging,
	); n != 0 {
		t.Fatalf("the copy made %d deployments in staging", n)
	}
	if n := countRows(t, f.pool, `SELECT count(*) FROM resource_domains WHERE environment_id = $1`, f.staging); n != 0 {
		t.Fatalf("the copy gave staging %d domains", n)
	}
	gh, err := f.queries.GetGitHubSource(t.Context(), genDb.GetGitHubSourceParams{
		ResourceID: f.resourceID, EnvironmentID: f.staging,
	})
	if err != nil || gh.Repository != "acme/svc" || gh.Branch != githubBuildBranch || gh.AutoDeploy {
		t.Fatalf("staging GitHub source = %+v, %v; want production's", gh, err)
	}
	want := map[string]string{databaseURLName: copyDatabaseURL, copyKeptSecret: "staging-key"}
	if got := f.secrets(t, f.staging); len(got) != len(want) || got[databaseURLName] != want[databaseURLName] ||
		got[copyKeptSecret] != want[copyKeptSecret] {
		t.Fatalf(
			"staging secrets = %v, want %v: the read one copied, staging's own kept, the unread one left",
			got,
			want,
		)
	}
	actions := `SELECT count(*) FROM audit_log WHERE action = $1 AND environment_id = $2`
	updates := countRows(t, f.pool, actions, audit.ResourceUpdated, f.staging)
	sets := countRows(t, f.pool, actions, audit.SecretSet, f.staging)
	if updates != 1 || sets != 2 {
		t.Fatalf("staging audit has %d resource.updated and %d secret.set, want 1 and 2", updates, sets)
	}
}

func TestAddResourceThenDeployUsesTheCopiedRegions(t *testing.T) {
	t.Parallel()
	f := newCopyFixture(t)
	if err := f.add(t, f.tenant.owner(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.staging.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: imageService()}},
	}); err != nil {
		t.Fatal(err)
	}
	active := f.activeDeployments(t, f.staging)
	if len(active) != 1 || active[0].Region != otherRegion {
		t.Fatalf("staging's first deployment = %v, want one in the copied region %s", active, otherRegion)
	}
}

func TestAddResourceRefusesAnEnvironmentWithSettings(t *testing.T) {
	t.Parallel()
	f := newCopyFixture(t)
	if err := f.add(t, f.tenant.owner(t)); err != nil {
		t.Fatal(err)
	}
	before := f.resourceEnvironment(t, f.staging)
	wantCode(t, f.add(t, f.tenant.owner(t)), connect.CodeAlreadyExists)
	if after := f.resourceEnvironment(t, f.staging); !proto.Equal(after, before) {
		t.Fatalf("a refused copy changed staging from %v to %v", before, after)
	}

	dev := f.addEnvironment(t, "dev")
	_, err := f.environments().AddResource(f.tenant.owner(t), &environmentv1.AddResourceRequest{
		EnvironmentId: f.staging.String(), ResourceId: f.resourceID.String(), SourceEnvironmentId: dev.String(),
	})
	wantCode(t, err, connect.CodeAlreadyExists)
	_, err = f.environments().AddResource(f.tenant.owner(t), &environmentv1.AddResourceRequest{
		EnvironmentId: dev.String(), ResourceId: f.resourceID.String(), SourceEnvironmentId: dev.String(),
	})
	wantCode(t, err, connect.CodeInvalidArgument)
	other := f.addEnvironment(t, "other")
	_, err = f.environments().AddResource(f.tenant.owner(t), &environmentv1.AddResourceRequest{
		EnvironmentId: other.String(), ResourceId: f.resourceID.String(), SourceEnvironmentId: dev.String(),
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestAddResourceNeedsWriteOnTheResourceAndTheWorkspace(t *testing.T) {
	t.Parallel()
	f := newCopyFixture(t)
	resource := func(scope genDb.Scope) genDb.EntityScope {
		return genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: scope}
	}
	for name, scopes := range map[string][]genDb.EntityScope{
		"resource write":  {resource(genDb.ScopeWrite), f.workspaceScope(genDb.ScopeRead)},
		"workspace read":  {f.workspaceScope(genDb.ScopeRead)},
		"resource read":   {resource(genDb.ScopeRead)},
		"no grant at all": {},
	} {
		ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
			UserID: f.userID, ActorID: f.userID, Scopes: scopes,
			Entity:    genDb.Entity{Type: genDb.EntityTypeUser, ID: f.userID},
			ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
		})
		err := f.add(t, ctx)
		if code := connect.CodeOf(err); code != connect.CodePermissionDenied && code != connect.CodeNotFound {
			t.Fatalf("%s: copy error = %v, want a refusal", name, err)
		}
	}
	if f.resourceEnvironment(t, f.staging) != nil {
		t.Fatal("a refused caller copied the settings")
	}
	writer := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: f.userID, ActorID: f.userID, Scopes: []genDb.EntityScope{f.workspaceScope(genDb.ScopeWrite)},
		Entity:    genDb.Entity{Type: genDb.EntityTypeUser, ID: f.userID},
		ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
	})
	if err := f.add(t, writer); err != nil {
		t.Fatalf("workspace write: %v", err)
	}
}

// newSourceEnvironment is the job fixture's production, holding a service and a job with settings,
// and a bucket.
func newSourceEnvironment(t *testing.T) (*jobFixture, []uuid.UUID) {
	t.Helper()
	f := newJobFixture(t, testJobSchedule)
	var service uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `SELECT id FROM resources WHERE slug = 'svc'`).Scan(&service); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO resources (workspace_id, slug, name, type, description, created_by)
SELECT workspace_id, 'files', 'files', 'bucket', '', created_by FROM resources WHERE id = $1`, service); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
SELECT r.id, $1, r.workspace_id, '{"region": "us-ca-1"}', 1 FROM resources r WHERE r.slug = 'files'`,
		f.envID); err != nil {
		t.Fatal(err)
	}
	return f, []uuid.UUID{service, f.resourceID}
}

func TestCreateEnvironmentFromASourceCopiesEveryServiceAndJob(t *testing.T) {
	t.Parallel()
	f, copied := newSourceEnvironment(t)
	provider := testKeys("k1")
	f.storeSecret(t, provider, databaseURLName, copyDatabaseURL)
	f.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:   secretEnvOf([]string{databaseURLName}),
	})
	server := NewEnvironmentServer(f.pool, f.queries, provider, limits.Defaults(), nil, nil)
	created, err := server.CreateEnvironment(f.tenant.owner(t), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: f.workspaceID(t).String(), Name: copyEnvironment, SourceEnvironmentId: new(f.envID.String()),
	})
	if err != nil {
		t.Fatal(err)
	}
	preview := uuid.MustParse(created.GetEnvironmentId())
	for _, id := range copied {
		source := testResourceConfiguration(t, f.queries, id, f.envID)
		target := testResourceConfiguration(t, f.queries, id, preview)
		if string(target.Spec) != string(source.Spec) || target.Revision != 1 {
			t.Fatalf("resource %s in preview = %s at %d, want %s at a fresh revision", id, target.Spec, target.Revision,
				source.Spec)
		}
	}
	if n := countRows(
		t,
		f.pool,
		`SELECT count(*) FROM resource_environments WHERE environment_id = $1`,
		preview,
	); n != 2 {
		t.Fatalf("preview has %d resources with settings, want the service and the job and no bucket", n)
	}
	if n := countRows(
		t,
		f.pool,
		`SELECT count(*) FROM deployment_requests WHERE environment_id = $1`,
		preview,
	); n != 0 {
		t.Fatalf("creating preview made %d deployments", n)
	}
	cf := &copyFixture{deployFixture: f.deployFixture, provider: provider}
	if got := cf.secrets(t, preview); len(got) != 1 || got[databaseURLName] != copyDatabaseURL {
		t.Fatalf("preview secrets = %v, want the job's %s", got, databaseURLName)
	}
}

func TestCreateEnvironmentFromASourceRollsBackEverythingOnAFailure(t *testing.T) {
	t.Parallel()
	f, _ := newSourceEnvironment(t)
	provider := testKeys("k1")
	f.storeSecret(t, provider, databaseURLName, copyDatabaseURL)
	f.storeSecret(t, provider, copyKeptSecret, "prod-key")
	f.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:   secretEnvOf([]string{databaseURLName, copyKeptSecret}),
	})
	counts := limits.Defaults()
	limits.SecretsPerEnvironment.Set(counts, 1)
	server := NewEnvironmentServer(f.pool, f.queries, provider, counts, nil, nil)
	_, err := server.CreateEnvironment(f.tenant.owner(t), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: f.workspaceID(t).String(), Name: copyEnvironment, SourceEnvironmentId: new(f.envID.String()),
	})
	wantCode(t, err, connect.CodeResourceExhausted)
	if n := countRows(t, f.pool, `SELECT count(*) FROM environments WHERE slug = $1`, copyEnvironment); n != 0 {
		t.Fatal("a failed copy left the environment")
	}
	if n := countRows(
		t,
		f.pool,
		`SELECT count(*) FROM resource_environments WHERE environment_id <> $1`,
		f.envID,
	); n != 0 {
		t.Fatalf("a failed copy left %d resource settings", n)
	}
}

func countRows(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestAddResourceRefusedCreatesNoDataKeyInTheTarget(t *testing.T) {
	t.Parallel()
	f := newCopyFixture(t)
	dev := f.addEnvironment(t, "dev")
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
SELECT resource_id, $2, workspace_id, spec, spec_version FROM resource_environments
WHERE resource_id = $1 AND environment_id = $3`, f.resourceID, dev, f.envID); err != nil {
		t.Fatal(err)
	}
	_, err := f.environments().AddResource(f.tenant.owner(t), &environmentv1.AddResourceRequest{
		EnvironmentId: dev.String(), ResourceId: f.resourceID.String(), SourceEnvironmentId: f.envID.String(),
	})
	wantCode(t, err, connect.CodeAlreadyExists)
	if n := countRows(t, f.pool, `SELECT count(*) FROM environment_keys WHERE environment_id = $1`, dev); n != 0 {
		t.Fatal("a refused copy created the target environment's data key")
	}
}

func TestCreateEnvironmentFromASourceWithoutSecretsCopiesAPausedJob(t *testing.T) {
	t.Parallel()
	f, copied := newSourceEnvironment(t)
	if _, err := f.pool.Exec(t.Context(), `
UPDATE resource_environments SET spec = jsonb_set(spec, '{paused}', 'true'), job_paused_audit_id = $3
WHERE resource_id = $1 AND environment_id = $2`, f.resourceID, f.envID, f.requestedBy); err != nil {
		t.Fatal(err)
	}
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	created, err := server.CreateEnvironment(f.tenant.owner(t), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: f.workspaceID(t).String(), Name: copyEnvironment, SourceEnvironmentId: new(f.envID.String()),
	})
	if err != nil {
		t.Fatal(err)
	}
	preview := uuid.MustParse(created.GetEnvironmentId())
	for _, id := range copied {
		testResourceConfiguration(t, f.queries, id, preview)
	}
	if n := countRows(t, f.pool, `SELECT count(*) FROM environment_keys WHERE environment_id = $1`, preview); n != 0 {
		t.Fatal("a copy without secrets created a data key")
	}
	if n := countRows(t, f.pool, `SELECT count(*) FROM secrets WHERE environment_id = $1`, preview); n != 0 {
		t.Fatalf("a copy without secrets wrote %d secrets", n)
	}
	var pausedBy, createdBy uuid.UUID
	if err = f.pool.QueryRow(t.Context(),
		`SELECT job_paused_audit_id FROM resource_environments WHERE resource_id = $1 AND environment_id = $2`,
		f.resourceID, preview).Scan(&pausedBy); err != nil {
		t.Fatalf("the copied job is not paused: %v", err)
	}
	if err = f.pool.QueryRow(t.Context(),
		`SELECT id FROM audit_log WHERE action = $1 AND environment_id = $2`, audit.EnvironmentCreated, preview).
		Scan(&createdBy); err != nil {
		t.Fatal(err)
	}
	if pausedBy != createdBy {
		t.Fatalf("the copied pause is recorded by %s, want the environment.created record %s", pausedBy, createdBy)
	}
}

func TestAddResourceWithoutSecretsAdvancesTheTargetRevision(t *testing.T) {
	t.Parallel()
	f := &copyFixture{deployFixture: prepareRegionSave(t, false), provider: testKeys("k1")}
	f.staging = f.addStagingEnvironment(t)
	before := f.revision(t, f.staging)
	if err := f.add(t, f.tenant.owner(t)); err != nil {
		t.Fatal(err)
	}
	if after := f.revision(t, f.staging); after != before+1 {
		t.Fatalf(
			"staging revision = %d after the copy, want %d so an older plan does not apply over it",
			after,
			before+1,
		)
	}
	if n := countRows(t, f.pool, `SELECT count(*) FROM environment_keys WHERE environment_id = $1`, f.staging); n != 0 {
		t.Fatal("a copy without secrets created a data key")
	}
}

func TestCopiesRefuseAPreviewEnvironment(t *testing.T) {
	t.Parallel()
	f := newCopyFixture(t)
	preview := f.addPreview(t, f.envID, "pr-1", time.Now().Add(time.Hour))
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
SELECT resource_id, $2, workspace_id, spec, spec_version FROM resource_environments
WHERE resource_id = $1 AND environment_id = $3`, f.resourceID, preview, f.envID); err != nil {
		t.Fatal(err)
	}
	for name, req := range map[string]*environmentv1.AddResourceRequest{
		"from a preview": {EnvironmentId: f.staging.String(), ResourceId: f.resourceID.String(),
			SourceEnvironmentId: preview.String()},
		"into a preview": {EnvironmentId: preview.String(), ResourceId: f.resourceID.String(),
			SourceEnvironmentId: f.staging.String()},
	} {
		_, err := f.environments().AddResource(f.tenant.owner(t), req)
		wantCode(t, err, connect.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "can't be copied from or into") {
			t.Fatalf("AddResource %s = %v, want the preview refusal", name, err)
		}
	}
	if f.resourceEnvironment(t, f.staging) != nil {
		t.Fatal("a refused copy from a preview gave staging settings")
	}
	_, err := f.environments().CreateEnvironment(f.tenant.owner(t), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: f.workspace.String(), Name: copyEnvironment, SourceEnvironmentId: new(preview.String()),
	})
	wantCode(t, err, connect.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "can't be copied from or into") {
		t.Fatalf("CreateEnvironment from a preview = %v, want the preview refusal", err)
	}
	if n := countRows(t, f.pool, `SELECT count(*) FROM environments WHERE slug = $1`, copyEnvironment); n != 0 {
		t.Fatal("a refused copy from a preview created the environment")
	}
}
