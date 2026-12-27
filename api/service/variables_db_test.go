package service

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/imageresolver"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	referencedService = "api"
	referencedPort    = 9090
	referencedDomain  = "api.example.com"
	passwordName      = "PW"
	plaintextValue    = "pw-plaintext-7f3a91"
	dbHostName        = "DB_HOST"
	dbHostValue       = "db.internal"
	apiURLName        = "API_URL"
	releaseMode       = "release"
)

// saveSettings stores referencedPort and the variables another service has in the fixture's environment.
func (f *deployFixture) saveSettings(t *testing.T, id uuid.UUID, env map[string]string) {
	t.Helper()
	spec, err := protojson.Marshal(
		&resourcev1.ServiceSpec{Routing: &resourcev1.RoutingConfig{Port: new(int32(referencedPort))}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.queries.UpsertResourceEnvironment(t.Context(), genDb.UpsertResourceEnvironmentParams{
		ResourceID: id, EnvironmentID: f.envID, WorkspaceID: f.workspaceID(t), Spec: spec, SpecVersion: 1,
	}); err != nil {
		t.Fatalf("save spec: %v", err)
	}
	if err = recordRunSettings(t.Context(), f.queries, id, f.envID, &resourcev1.RunSettings{Env: env}); err != nil {
		t.Fatalf("save run: %v", err)
	}
}

// referencedResource records a deployment of another service on referencedPort with the variables
// env, and stores both as its settings.
func (f *deployFixture) referencedResource(t *testing.T, env map[string]string, resolved varref.Resolved) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	id := f.otherResource(t, referencedService)
	spec, err := protojson.Marshal(&deploymentv1.ServiceDeploymentSpec{
		Platform: "linux/amd64", Port: new(int32(referencedPort)), Env: env,
	})
	if err != nil {
		t.Fatal(err)
	}
	params := f.paramsFor(f.clusterID)
	params.ResourceID = id
	params.Spec = spec
	params.Resolved = resolved
	err = withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		_, deployErr := recordTestDeployment(ctx, qtx, limits.Install(limits.Defaults()), params, staticSpec)
		return deployErr
	})
	if err != nil {
		t.Fatalf("deploy %s: %v", referencedService, err)
	}
	f.saveSettings(t, id, env)
	insert := insertAppDomain
	if _, err = f.pool.Exec(ctx, insert, id, f.envID, referencedDomain); err != nil {
		t.Fatalf("domain of %s: %v", referencedService, err)
	}
	return id
}

// createDeploymentReadingSecrets is createDeploymentWith for a caller that can also list the
// workspace's secrets.
func createDeploymentReadingSecrets(
	t *testing.T,
	f *deployFixture,
	resourceSpec string,
	service *deploymentv1.ServiceDeploymentSpec,
) (*deploymentv1.CreateDeploymentResponse, error) {
	t.Helper()
	seedDeployment(t, f, resourceSpec)
	return deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId:    f.resourceID.String(),
		Regions:       []string{testRegion},
		EnvironmentId: f.envID.String(),
		Spec:          &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}, f.workspaceReadScopes(t)...)
}

func plainResolution(env map[string]string) varref.Resolved {
	return varref.Resolved{Plain: env, Secret: map[string]string{}}
}

func ref(source, key string) string {
	return varref.Ref{Source: source, Key: key}.String()
}

// deployVariables deploys the fixture's service with env as a caller that can read referenced
// and the workspace's secrets.
func (f *deployFixture) deployVariables(
	t *testing.T,
	referenced uuid.UUID,
	env map[string]string,
) (*deploymentv1.CreateDeploymentResponse, error) {
	t.Helper()
	seedDeployment(t, f, sameRegionSpec)
	service := imageService()
	service.Env = env
	return deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId:    f.resourceID.String(),
		Regions:       []string{testRegion},
		EnvironmentId: f.envID.String(),
		Spec:          &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}, append(
		f.workspaceReadScopes(t),
		genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: referenced, Scope: genDb.ScopeRead},
	)...)
}

func TestCreateDeploymentResolvesReferencesToSecretsAndOtherResources(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	provider := newTestKeyProvider(t, "k1")
	f.setSecrets(t, provider, map[string]string{passwordName: plaintextValue})
	apiEnv := map[string]string{dbHostName: dbHostValue}
	api := f.referencedResource(t, apiEnv, plainResolution(apiEnv))

	resp, err := f.deployVariables(t, api, map[string]string{
		buildModeKey:   releaseMode,
		apiURLName:     ref(referencedService, varref.PrivateURL),
		"API_PORT":     ref(referencedService, varref.Port),
		"API_PUBLIC":   ref(referencedService, varref.PublicURL),
		dbHostName:     ref(referencedService, dbHostName),
		databaseURL:    "postgres://u:" + ref(varref.Secrets, passwordName) + "@" + ref(referencedService, dbHostName),
		"API_ENDPOINT": ref(referencedService, varref.PrivateHost) + "/v1",
	})
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}

	wantPlain := map[string]string{
		buildModeKey:   releaseMode,
		apiURLName:     "http://api:9090",
		"API_PORT":     "9090",
		"API_PUBLIC":   "https://" + referencedDomain,
		dbHostName:     dbHostValue,
		"API_ENDPOINT": "api/v1",
	}
	wantSecret := map[string]string{
		databaseURL: "postgres://u:" + ref(varref.Secrets, passwordName) + "@" + dbHostValue,
	}
	deployment, err := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(resp.GetDeploymentId()))
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(deployment.PlainEnv, wantPlain) || !maps.Equal(deployment.SecretEnv, wantSecret) {
		t.Fatalf("deployment env = %v and %v, want %v and %v",
			deployment.PlainEnv, deployment.SecretEnv, wantPlain, wantSecret)
	}
	if got := desiredPayload(t, f).AppSpec.ServiceSpec.Deployment.Env; !maps.Equal(got, wantPlain) {
		t.Fatalf("application env = %v, want %v", got, wantPlain)
	}
	if got := f.placement(t, f.clusterID).SecretEnv; !maps.Equal(got, wantSecret) {
		t.Fatalf("placement secret env = %v, want %v", got, wantSecret)
	}

	server := NewAgentServer(f.pool, f.queries, nil, nil, provider, testHeartbeatInterval, testAgentConfig())
	var data map[string][]byte
	for _, msg := range f.sendPending(t, server) {
		if msg.GetApply().GetResourceId() == f.resourceID.String() {
			data = msg.GetApply().GetEnvSecret().GetData()
		}
	}
	if len(data) != 1 || string(data[databaseURL]) != "postgres://u:"+plaintextValue+"@"+dbHostValue {
		t.Fatalf("env secret data = %v, want %s rendered with the password", data, databaseURL)
	}
}

func TestAReferenceReadsTheVariablesAndPortSavedForAResourceThatNeverDeployed(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	api := f.otherResource(t, referencedService)
	f.saveSettings(t, api, map[string]string{dbHostName: dbHostValue})

	resp, err := f.deployVariables(t, api, map[string]string{
		apiURLName: ref(referencedService, varref.PrivateURL),
		dbHostName: ref(referencedService, dbHostName),
	})
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	deployment, err := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(resp.GetDeploymentId()))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{apiURLName: "http://" + referencedService + ":9090", dbHostName: dbHostValue}
	if !maps.Equal(deployment.PlainEnv, want) {
		t.Fatalf("deployment env = %v, want %v", deployment.PlainEnv, want)
	}
}

func TestADeploySavesItsPort(t *testing.T) {
	t.Parallel()
	for scenario, port := range map[string]*int32{"another port": new(int32(9191)), "no port": nil} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			seedDeployment(t, f, sameRegionSpec)
			service := imageService()
			service.Port = port
			if _, err := deployService(t, f, service); err != nil {
				t.Fatalf("deploy: %v", err)
			}
			if got := f.savedService(t).GetRouting().GetPort(); got != service.GetPort() {
				t.Fatalf("saved port = %d, want %d", got, service.GetPort())
			}
		})
	}
}

func TestARollbackSavesTheSourcesPort(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	first, err := deployService(t, f, imageService())
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	f.finishRollouts(t)
	next := imageService()
	next.Port = new(int32(9191))
	if _, err = deployService(t, f, next); err != nil {
		t.Fatalf("deploy another port: %v", err)
	}
	f.finishRollouts(t)
	if _, err = deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
		Trigger:            deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK,
		SourceDeploymentId: first.GetDeploymentId(),
	}); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	if got := f.savedService(t).GetRouting().GetPort(); got != imageService().GetPort() {
		t.Fatalf("saved port = %d, want %d", got, imageService().GetPort())
	}
}

func TestSavingVariablesKeepsTheSavedPort(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	if _, err := deployService(t, f, imageService()); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	f.finishRollouts(t)
	seedDeployment(t, f, strings.Replace(sameRegionSpec, "8080", "9191", 1))
	before := f.count(t, resourceDeploymentsQuery)

	if err := saveRun(t, f, f.envID, imageRun(map[string]string{buildModeKey: releaseMode})); err != nil {
		t.Fatal(err)
	}
	if after := f.count(t, resourceDeploymentsQuery); after != before+1 {
		t.Fatalf("deployments %d -> %d, want one rollout", before, after)
	}
	if got := f.savedService(t).GetRouting().GetPort(); got != 9191 {
		t.Fatalf("saved port = %d, want 9191", got)
	}
}

// resolverFunc runs before the image of a deploy resolves.
type resolverFunc func()

func (f resolverFunc) Resolve(context.Context, name.Reference) (imageresolver.Result, error) {
	f()
	return imageresolver.Result{Digest: testDigest, Entrypoint: testEntrypoint, Cmd: testCmd}, nil
}

func TestADeployOfTheSavedSettingsKeepsAPortSavedMeanwhile(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	seedDeployment(t, f, sameRegionSpec)
	if err := recordRunSettings(t.Context(), f.queries, f.resourceID, f.envID, imageRun(nil)); err != nil {
		t.Fatal(err)
	}
	saveAnotherPort := resolverFunc(func() {
		seedDeployment(t, f, strings.Replace(sameRegionSpec, "8080", "9191", 1))
	})
	if _, err := deployResolving(t, f, saveAnotherPort, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
	}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if got := f.savedService(t).GetRouting().GetPort(); got != 9191 {
		t.Fatalf("saved port = %d, want 9191", got)
	}
}

func (f *deployFixture) savedService(t *testing.T) *resourcev1.ServiceSpec {
	t.Helper()
	config := testResourceConfiguration(t, f.queries, f.resourceID, f.envID)
	spec, err := converter.DeserializeResourceSpec(config.Spec, genDb.ResourceTypeService)
	if err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	return spec.GetService()
}

func TestSecretValuesAreStoredOnlyAsCiphertext(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	provider := newTestKeyProvider(t, "k1")
	f.setSecrets(t, provider, map[string]string{passwordName: plaintextValue})
	service := imageService()
	service.Env = map[string]string{
		buildModeKey: releaseMode,
		databaseURL:  "postgres://u:" + ref(varref.Secrets, passwordName) + "@db",
	}
	resp, err := createDeploymentReadingSecrets(t, f, sameRegionSpec, service)
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}

	var ciphertext []byte
	var row string
	if err = f.pool.QueryRow(t.Context(), `SELECT s.ciphertext, s::text FROM secrets s WHERE name = $1`, passwordName).
		Scan(&ciphertext, &row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ciphertext), plaintextValue) || strings.Contains(row, plaintextValue) ||
		strings.Contains(row, hex.EncodeToString([]byte(plaintextValue))) {
		t.Fatal("the secrets row carries the plaintext")
	}
	for _, query := range []string{
		`SELECT d::text FROM deployments d WHERE resource_id = $1`,
		`SELECT p::text FROM placements p WHERE resource_id = $1`,
	} {
		var stored string
		if err = f.pool.QueryRow(t.Context(), query, f.resourceID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(stored, plaintextValue) {
			t.Fatalf("%s carries the plaintext", query)
		}
	}
	deployment, err := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(resp.GetDeploymentId()))
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{buildModeKey: releaseMode}; !maps.Equal(deployment.PlainEnv, want) {
		t.Fatalf("plain env = %v, want %v", deployment.PlainEnv, want)
	}
	if want := map[string]string{databaseURL: service.GetEnv()[databaseURL]}; !maps.Equal(deployment.SecretEnv, want) {
		t.Fatalf("secret env = %v, want the template %v", deployment.SecretEnv, want)
	}
}

func TestCreateDeploymentFailsOnAReferenceThatDoesNotResolve(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		apiEnv map[string]string
		value  string
		want   error
	}{
		{"missing secret", nil, ref(varref.Secrets, missingName), varref.ErrUnknownSecret},
		{"missing resource", nil, ref("nope", varref.Port), varref.ErrUnknownResource},
		{"missing variable", nil, ref(referencedService, missingName), varref.ErrUnknownOutput},
		{"cycle", map[string]string{"A": ref(deployFixtureService, "B")}, ref(referencedService, "A"), varref.ErrCycle},
		{
			"too large", map[string]string{"A": strings.Repeat("v", varref.MaxValueBytes)},
			"x" + ref(referencedService, "A"), varref.ErrValueTooLarge,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			api := f.referencedResource(t, tc.apiEnv, plainResolution(map[string]string{}))
			before := f.rolloutSnapshot(t)
			_, err := f.deployVariables(t, api, map[string]string{"B": tc.value})
			if !errors.Is(err, tc.want) {
				t.Fatalf("deploy: %v, want %v", err, tc.want)
			}
			if f.rolloutSnapshot(t) != before {
				t.Fatal("the refused deployment changed persisted state")
			}
		})
	}
}

func TestCreateDeploymentCountsTheVariablesThatReadSecrets(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.storeSecret(t, newTestKeyProvider(t, "k1"), passwordName, plaintextValue)
	service := imageService()
	service.Env = map[string]string{passwordName: ref(varref.Secrets, passwordName)}
	for i := range 100 {
		service.Env[fmt.Sprintf("V%d", i)] = "x"
	}
	_, err := createDeploymentReadingSecrets(t, f, sameRegionSpec, service)
	if err == nil || !strings.Contains(err.Error(), "too many environment variables: 101") {
		t.Fatalf("deploy with 101 variables: %v, want too many", err)
	}
}

func TestListResourceOutputsShowsNoVariablesOfAResourceOverTheTotal(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	apiEnv := map[string]string{"Z": "1"}
	for _, key := range []string{"A", "B", "C", "D"} {
		apiEnv[key] = strings.Repeat("v", varref.MaxValueBytes)
	}
	f.referencedResource(t, apiEnv, plainResolution(map[string]string{}))
	f.saveSettings(t, f.resourceID, map[string]string{dbHostName: dbHostValue})
	variables := map[string][]string{}
	builtIn := map[string]int{}
	for _, resource := range f.listOutputs(t).GetResources() {
		for _, output := range resource.GetOutputs() {
			if output.GetBuiltIn() {
				builtIn[resource.GetResourceSlug()]++
			} else {
				variables[resource.GetResourceSlug()] = append(variables[resource.GetResourceSlug()], output.GetKey())
			}
		}
	}
	if len(variables[referencedService]) != 0 || builtIn[referencedService] == 0 {
		t.Errorf("%s lists variables %v and %d built-ins, want only built-ins",
			referencedService, variables[referencedService], builtIn[referencedService])
	}
	if got := variables[deployFixtureService]; !slices.Equal(got, []string{dbHostName}) {
		t.Errorf("%s lists variables %v, want %s", deployFixtureService, got, dbHostName)
	}
}

func TestCreateDeploymentRequiresReadOnTheReferencedResource(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.referencedResource(t, map[string]string{
		"MALFORMED": "${{ x }}", "CYCLE": ref(referencedService, "CYCLE"),
	}, plainResolution(map[string]string{}))
	for _, key := range []string{varref.PrivateURL, "MALFORMED", "CYCLE", missingName} {
		service := imageService()
		service.Env = map[string]string{apiURLName: ref(referencedService, key)}
		_, err := createDeploymentWith(t, f, sameRegionSpec, service)
		wantCode(t, err, connect.CodePermissionDenied)
	}
}

func TestCreateDeploymentReadingASecretRequiresListingSecrets(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	provider := newTestKeyProvider(t, "k1")
	f.setSecrets(t, provider, map[string]string{passwordName: plaintextValue})
	service := imageService()
	service.Env = map[string]string{databaseURL: ref(varref.Secrets, passwordName)}
	_, err := createDeploymentWith(t, f, sameRegionSpec, service)
	wantCode(t, err, connect.CodePermissionDenied)
}

func TestCreateDeploymentRequiresListingSecretsBeforeASecretError(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.storeSecret(t, newTestKeyProvider(t, "k1"), passwordName, strings.Repeat("s", testMaxPlacementBytes))
	api := f.referencedResource(t, map[string]string{
		dbHostName: ref(varref.Secrets, passwordName),
	}, plainResolution(map[string]string{}))
	seedDeployment(t, f, sameRegionSpec)
	readAPI := genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: api, Scope: genDb.ScopeRead}
	listsSecrets := append(f.workspaceReadScopes(t), readAPI)
	for label, tc := range map[string]struct {
		value string
		want  error
	}{
		"missing secret":                      {ref(varref.Secrets, missingName), varref.ErrUnknownSecret},
		"over the limit":                      {ref(varref.Secrets, passwordName), ErrSecretEnvTooLarge},
		"over the limit through the resource": {ref(referencedService, dbHostName), ErrSecretEnvTooLarge},
	} {
		service := imageService()
		service.Env = map[string]string{databaseURL: tc.value}
		request := &deploymentv1.CreateDeploymentRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
			Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
		}
		if _, err := deployRequest(t, f, request, readAPI); codeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s without listing secrets: %v, want permission denied", label, err)
		}
		if _, err := deployRequest(t, f, request, listsSecrets...); !errors.Is(err, tc.want) {
			t.Errorf("%s with listing secrets: %v, want %v", label, err, tc.want)
		}
	}
}

func TestReplayReadingASecretRequiresListingSecrets(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	provider := newTestKeyProvider(t, "k1")
	f.setSecrets(t, provider, map[string]string{passwordName: plaintextValue})
	seedDeployment(t, f, sameRegionSpec)
	service := imageService()
	service.Env = map[string]string{databaseURL: ref(varref.Secrets, passwordName)}
	read := genDb.EntityScope{EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspaceID(t), Scope: genDb.ScopeRead}
	initial := &deploymentv1.CreateDeploymentRequest{
		ResourceId:    f.resourceID.String(),
		EnvironmentId: f.envID.String(),
		Regions:       []string{testRegion},
		Spec:          &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}
	created, err := deployRequest(t, f, initial, read)
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	request := &deploymentv1.CreateDeploymentRequest{
		ResourceId:         f.resourceID.String(),
		EnvironmentId:      f.envID.String(),
		Regions:            []string{testRegion},
		Trigger:            deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY,
		SourceDeploymentId: created.GetDeploymentId(),
	}
	before := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id=$1`)
	if _, err = deployRequest(t, f, request); codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("replay without secret read permission = %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id=$1`); got != before {
		t.Fatal("denied replay created a deployment")
	}
	replayed, err := deployRequest(t, f, request, read)
	if err != nil {
		t.Fatal(err)
	}
	original := f.getDeployment(t, created.GetDeploymentId())
	if got := f.getDeployment(t, replayed.GetDeploymentId()); !proto.Equal(got.GetSpec(), original.GetSpec()) {
		t.Fatal("authorized replay changed the source snapshot")
	}
}

func TestReplayKeepsSecretAuthorizationAfterReferencedVariableBecomesPlain(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	provider := newTestKeyProvider(t, "k1")
	f.setSecrets(t, provider, map[string]string{passwordName: plaintextValue})
	secretReference := ref(varref.Secrets, passwordName)
	api := f.referencedResource(t, map[string]string{dbHostName: secretReference}, varref.Resolved{
		Plain:  map[string]string{},
		Secret: map[string]string{dbHostName: secretReference},
	})
	created, err := f.deployVariables(t, api, map[string]string{databaseURL: ref(referencedService, dbHostName)})
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	original, err := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(created.GetDeploymentId()))
	if err != nil || original.SecretEnv[databaseURL] != secretReference {
		t.Fatalf("original secret binding = %v (%v)", original.SecretEnv, err)
	}
	if _, err = f.queries.UpdateResourceEnvironmentSpec(t.Context(), genDb.UpdateResourceEnvironmentSpecParams{
		ResourceID: api, EnvironmentID: f.envID, Spec: []byte(sameRegionSpec),
	}); err != nil {
		t.Fatal(err)
	}
	plain := imageService()
	plain.Env = map[string]string{dbHostName: dbHostValue}
	if _, err = deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
		ResourceId: api.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: plain}},
	}, genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: api, Scope: genDb.ScopeWrite}); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	request := &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Regions: []string{testRegion},
		Trigger: deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY, SourceDeploymentId: original.ID.String(),
	}
	readAPI := genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: api, Scope: genDb.ScopeRead}
	before := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id=$1`)
	if _, err = deployRequest(t, f, request, readAPI); codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("replay of captured secret after dependency became plain without secret permission = %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id=$1`); got != before {
		t.Fatal("denied replay created a deployment")
	}
	// The current dependency can no longer resolve; the replay still uses its captured bindings.
	if _, err = f.pool.Exec(t.Context(), `UPDATE deployment_requests
		SET spec = jsonb_set(spec, '{env}', $2::jsonb) WHERE resource_id = $1`,
		api, `{"DB_HOST":"${{secrets.MISSING}}"}`); err != nil {
		t.Fatal(err)
	}

	authorized := append(f.workspaceReadScopes(t), readAPI)
	replayed, err := deployRequest(t, f, request, authorized...)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(replayed.GetDeploymentId()))
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(stored.SecretEnv, original.SecretEnv) || !maps.Equal(stored.PlainEnv, original.PlainEnv) {
		t.Fatalf("authorized replay changed captured bindings: %v", stored)
	}
	f.storeSecret(t, provider, passwordName, strings.Repeat("s", testMaxPlacementBytes))
	if _, err = deployRequest(t, f, request, authorized...); !errors.Is(err, ErrSecretEnvTooLarge) {
		t.Fatalf("replay with oversized captured secret binding = %v", err)
	}
	if _, err = f.pool.Exec(t.Context(), `DELETE FROM secrets WHERE environment_id = $1 AND name = $2`,
		f.envID, passwordName); err != nil {
		t.Fatal(err)
	}
	if _, err = deployRequest(t, f, request, authorized...); !errors.Is(err, varref.ErrUnknownSecret) {
		t.Fatalf("replay with missing captured secret binding = %v", err)
	}
}

func TestDeleteSecretsRefusesANameAResourceReads(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	provider := newTestKeyProvider(t, "k1")
	f.setSecrets(t, provider, map[string]string{passwordName: plaintextValue, unusedKey: unusedValue})
	api := f.referencedResource(t, nil, plainResolution(map[string]string{}))
	env := map[string]string{databaseURL: ref(varref.Secrets, passwordName)}
	if _, err := f.deployVariables(t, api, env); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	server := f.secretServer(provider)
	ctx := f.secretWriterContext(t)
	_, err := server.DeleteSecrets(ctx, &secretv1.DeleteSecretsRequest{
		EnvironmentId: f.envID.String(), Names: []string{passwordName, unusedKey},
	})
	code := wireCode(err)
	if code != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), deployFixtureService) {
		t.Fatalf("delete of a read secret: %v, want FailedPrecondition naming %s", err, deployFixtureService)
	}
	listed, err := server.ListSecrets(ctx, &secretv1.ListSecretsRequest{EnvironmentId: f.envID.String()})
	if err != nil || len(listed.GetSecrets()) != 2 {
		t.Fatalf("secrets after the refused delete = %v (%v), want both", listed.GetSecrets(), err)
	}
}

func TestListSecretsNamesTheResourcesThatReadEachSecret(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	provider := newTestKeyProvider(t, "k1")
	f.setSecrets(t, provider, map[string]string{passwordName: plaintextValue, unusedKey: unusedValue})
	template := "postgres://u:" + ref(varref.Secrets, passwordName) + "@db"
	api := f.referencedResource(t, map[string]string{"DB_URL": template}, varref.Resolved{
		Plain: map[string]string{}, Secret: map[string]string{"DB_URL": template},
	})
	if _, err := f.deployVariables(
		t,
		api,
		map[string]string{databaseURL: ref(referencedService, "DB_URL")},
	); err != nil {
		t.Fatalf("deploy: %v", err)
	}

	server := f.secretServer(provider)
	ctx := f.secretWriterContext(t)
	listed, err := server.ListSecrets(ctx, &secretv1.ListSecretsRequest{EnvironmentId: f.envID.String()})
	if err != nil {
		t.Fatal(err)
	}
	users := map[string][]string{}
	for _, secret := range listed.GetSecrets() {
		users[secret.GetName()] = []string{}
		for _, user := range secret.GetUsedBy() {
			users[secret.GetName()] = append(users[secret.GetName()], user.GetResourceSlug())
		}
	}
	if got := users[passwordName]; len(got) != 2 || got[0] != referencedService || got[1] != deployFixtureService {
		t.Fatalf("%s used by %v, want %s and %s", passwordName, got, referencedService, deployFixtureService)
	}
	if got, found := users[unusedKey]; !found || len(got) != 0 {
		t.Fatalf("%s used by %v, want listed and unread", unusedKey, got)
	}

	_, err = server.DeleteSecrets(ctx, &secretv1.DeleteSecretsRequest{
		EnvironmentId: f.envID.String(), Names: []string{passwordName},
	})
	if !errors.Is(err, ErrSecretInUse) || !strings.Contains(err.Error(), referencedService+", "+deployFixtureService) {
		t.Fatalf("delete a secret two resources read: %v, want %v naming both", err, ErrSecretInUse)
	}
	if _, err = server.DeleteSecrets(ctx, &secretv1.DeleteSecretsRequest{
		EnvironmentId: f.envID.String(), Names: []string{unusedKey},
	}); err != nil {
		t.Fatalf("delete a secret nothing reads: %v", err)
	}
	if _, err = f.pool.Exec(ctx, `DELETE FROM secrets WHERE environment_id = $1 AND name = $2`,
		f.envID, passwordName); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	_, err = f.deployVariables(t, api, map[string]string{databaseURL: ref(varref.Secrets, passwordName)})
	if !errors.Is(err, varref.ErrUnknownSecret) {
		t.Fatalf("deploy after the delete: %v, want %v", err, varref.ErrUnknownSecret)
	}
}

// listOutputs reads the outputs of the fixture's environment with workspace read access.
func (f *deployFixture) listOutputs(t *testing.T) *resourcev1.ListResourceOutputsResponse {
	t.Helper()
	server := NewResourceServer(
		f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter, limits.Defaults(), nil, nil, nil, nil,
	)
	resp, err := server.ListResourceOutputs(
		reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: f.workspaceReadScopes(t)}),
		&resourcev1.ListResourceOutputsRequest{EnvironmentId: f.envID.String()},
	)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestListResourceOutputsListsBuiltInsVariablesAndUsers(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	apiEnv := map[string]string{
		dbHostName: dbHostValue,
		"BROKEN":   ref("nope", varref.Port),
		"LARGE":    strings.Repeat("v", varref.MaxValueBytes+1),
	}
	api := f.referencedResource(t, apiEnv, plainResolution(apiEnv))
	if _, err := f.deployVariables(
		t,
		api,
		map[string]string{apiURLName: ref(referencedService, varref.PrivateURL)},
	); err != nil {
		t.Fatalf("deploy: %v", err)
	}

	resp := f.listOutputs(t)
	byName := map[string]*resourcev1.ResourceOutputs{}
	for _, resource := range resp.GetResources() {
		byName[resource.GetResourceSlug()] = resource
	}
	outputs := map[string]string{}
	builtIn := map[string]bool{}
	for _, output := range byName[referencedService].GetOutputs() {
		outputs[output.GetKey()] = output.GetValue()
		builtIn[output.GetKey()] = output.GetBuiltIn()
	}
	want := map[string]string{
		varref.PrivateHost: referencedService,
		varref.Port:        "9090",
		varref.PrivateURL:  "http://api:9090",
		varref.PublicURL:   "https://" + referencedDomain,
		dbHostName:         dbHostValue,
	}
	if !maps.Equal(outputs, want) || !builtIn[varref.PrivateURL] || builtIn[dbHostName] {
		t.Fatalf("outputs of %s = %v (built in %v), want %v", referencedService, outputs, builtIn, want)
	}
	used := byName[referencedService].GetUsedBy()
	if len(used) != 1 || used[0].GetResourceSlug() != deployFixtureService {
		t.Fatalf("%s used by %v, want %s", referencedService, used, deployFixtureService)
	}
	if used := byName[deployFixtureService].GetUsedBy(); len(used) != 0 {
		t.Fatalf("%s used by %v, want none", deployFixtureService, used)
	}
}

func TestListResourceOutputsWithReferencesOnlyNamesTheSameUsers(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	apiID := f.otherResource(t, referencedService)
	f.saveSettings(t, apiID, map[string]string{dbHostName: dbHostValue})
	f.saveSettings(t, f.resourceID, map[string]string{apiURLName: ref(referencedService, varref.PrivateURL)})
	server := NewResourceServer(
		f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter, limits.Defaults(), nil, nil, nil, nil,
	)
	readsOne := f.asCreator(t, genDb.EntityScope{
		EntityType: genDb.EntityTypeResource, EntityID: apiID, Scope: genDb.ScopeRead,
	})
	for label, tc := range map[string]struct {
		ctx        context.Context
		resourceID string
		code       connect.Code
		users      int
	}{
		"owner":                                 {ctx: f.orgAdmin(t), users: 1},
		"read-only member":                      {ctx: f.asCreator(t, f.workspaceReadScopes(t)...), users: 1},
		"reader of one resource":                {ctx: readsOne, code: connect.CodeNotFound},
		"reader of one resource, asking for it": {ctx: readsOne, resourceID: apiID.String()},
		"reader of one resource, asking for another": {
			ctx: readsOne, resourceID: f.resourceID.String(), code: connect.CodePermissionDenied,
		},
	} {
		list := func(referencesOnly bool) (*resourcev1.ListResourceOutputsResponse, error) {
			return server.ListResourceOutputs(tc.ctx, &resourcev1.ListResourceOutputsRequest{
				EnvironmentId: f.envID.String(), ResourceId: tc.resourceID, ReferencesOnly: referencesOnly,
			})
		}
		whole, wholeErr := list(false)
		references, referencesErr := list(true)
		if tc.code != 0 {
			if connect.CodeOf(wholeErr) != tc.code || connect.CodeOf(referencesErr) != tc.code {
				t.Errorf("%s: %v with outputs and %v with references only, want %v",
					label, wholeErr, referencesErr, tc.code)
			}
			continue
		}
		if wholeErr != nil || referencesErr != nil {
			t.Errorf("%s: %v with outputs and %v with references only", label, wholeErr, referencesErr)
			continue
		}
		users := 0
		for _, resource := range whole.GetResources() {
			users += len(resource.GetUsedBy())
			if len(resource.GetOutputs()) == 0 {
				t.Errorf("%s: %s lists no outputs", label, resource.GetResourceSlug())
			}
			resource.Outputs = nil
		}
		if users != tc.users {
			t.Errorf("%s: %d users, want %d", label, users, tc.users)
		}
		if !proto.Equal(references, whole) {
			t.Errorf("%s: references only = %v, want %v", label, references, whole)
		}
	}
}

func TestRegionUpdateKeepsTheResolvedVariablesOfTheRunningDeployment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.setSecrets(t, newTestKeyProvider(t, "k1"), map[string]string{passwordName: plaintextValue})
	service := imageService()
	service.Env = map[string]string{buildModeKey: releaseMode, "AUTH_TOKEN": ref(varref.Secrets, passwordName)}
	resp, err := createDeploymentReadingSecrets(t, f, sameRegionSpec, service)
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	running, err := f.queries.GetDeploymentByID(t.Context(), uuid.MustParse(resp.GetDeploymentId()))
	if err != nil {
		t.Fatal(err)
	}

	targets, revision := regionTargets(t, f)
	targets[testRegion].Cpu = "200m"
	if err = updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatal(err)
	}
	updated, err := f.queries.GetDeploymentByID(t.Context(), f.liveDeployment(t))
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID == running.ID || !maps.Equal(updated.PlainEnv, running.PlainEnv) ||
		!maps.Equal(updated.SecretEnv, running.SecretEnv) {
		t.Fatalf("region update = %s with %v and %v, want a new deployment with %v and %v",
			updated.ID, updated.PlainEnv, updated.SecretEnv, running.PlainEnv, running.SecretEnv)
	}
	if got := desiredPayload(t, f).AppSpec.ServiceSpec.Deployment.Env; !maps.Equal(got, running.PlainEnv) {
		t.Fatalf("application env after the region update = %v, want %v", got, running.PlainEnv)
	}
}

func TestListResourceOutputsNamesTheVariablesThatReadEachResource(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	const cacheName, jobName = "cache", "nightly"
	apiID := f.otherResource(t, referencedService)
	f.otherResource(t, cacheName)
	f.saveSettings(t, apiID, map[string]string{"SELF": ref(referencedService, varref.PrivateHost)})
	f.saveSettings(t, f.resourceID, map[string]string{
		apiURLName: ref(referencedService, varref.PrivateURL),
		"BOTH":     ref(referencedService, varref.PrivateHost) + ref(cacheName, varref.Port),
		"TWICE":    ref(referencedService, varref.Port) + ref(referencedService, varref.Port),
	})
	jobID, err := f.queries.CreateResource(t.Context(), genDb.CreateResourceParams{
		WorkspaceID: f.workspaceID(t), Slug: jobName, Name: jobName, Type: genDb.ResourceTypeJob, CreatedBy: f.userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.saveSettingsIn(t, jobID, f.envID, map[string]string{apiURLName: ref(referencedService, varref.PublicURL)})

	resp := f.listOutputs(t)
	got := map[string][]string{}
	for _, resource := range resp.GetResources() {
		for _, user := range resource.GetUsedBy() {
			for _, reference := range user.GetReferences() {
				got[resource.GetResourceSlug()] = append(got[resource.GetResourceSlug()],
					user.GetResourceSlug()+" "+reference.GetVariable()+" "+reference.GetKey())
			}
		}
	}
	want := map[string][]string{
		referencedService: {
			jobName + " " + apiURLName + " " + varref.PublicURL,
			deployFixtureService + " " + apiURLName + " " + varref.PrivateURL,
			deployFixtureService + " BOTH " + varref.PrivateHost,
			deployFixtureService + " TWICE " + varref.Port,
		},
		cacheName: {deployFixtureService + " BOTH " + varref.Port},
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("references = %v, want %v", got, want)
	}
}
