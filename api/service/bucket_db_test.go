package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/bucketaddress"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/api/purge"
	"github.com/team-loco/loco/api/reqctx"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	consumerSecretVar   = "S3_SECRET"
	consumerKeyVar      = "S3_KEY"
	testObjectKey       = "photos/cat.png"
	testBucketSlug      = "media"
	testBucketAppDomain = "apps.test"
	testBucketS3Domain  = "s3." + testRegion + "." + testBucketAppDomain
	testStoreHostname   = "s3-" + testRegion + "." + testBucketAppDomain
)

// bucketFixture is a bucket created through the API in the deploy fixture's workspace.
type bucketFixture struct {
	*deployFixture
	provider  secretkeys.Provider
	resources *ResourceServer
	agent     *AgentServer
	bucketID  uuid.UUID
	// name is the bucket's S3 name.
	name string
}

func newBucketFixture(t *testing.T) *bucketFixture {
	t.Helper()
	return bucketFixtureFor(t, newDeployFixture(t))
}

// bucketFixtureFor adds the bucket to the deploy fixture.
func bucketFixtureFor(t *testing.T, f *deployFixture) *bucketFixture {
	t.Helper()
	serve := `UPDATE clusters SET domains = ARRAY[$1], object_store = true`
	if _, err := f.pool.Exec(t.Context(), serve, testBucketAppDomain); err != nil {
		t.Fatal(err)
	}
	provider := newTestKeyProvider(t, "k1")
	b := &bucketFixture{
		deployFixture: f,
		provider:      provider,
		resources: NewResourceServer(
			f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter, limits.Defaults(), nil, nil,
			NewStoragePlacer(f.queries, testServiceDefaults(), testClusterSilentAfter, limits.Defaults(), BucketConfig{
				LinkTTL: time.Hour, Provider: provider,
			}),
			nil,
		),
		agent: NewAgentServer(f.pool, f.queries, nil, nil, provider, testHeartbeatInterval, testAgentConfig()),
	}
	created, err := b.resources.CreateResource(b.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
		WorkspaceId: f.workspaceID(t).
			String(),
		Name:          testBucketSlug,
		Type:          resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
		EnvironmentId: f.envID.String(),
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Bucket{Bucket: &deploymentv1.BucketSpec{
			Region:      testRegion,
			ExpiryRules: []*deploymentv1.BucketExpiryRule{{Prefix: applyBucketFolder, Days: 7}},
		}}},
	})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	b.bucketID = uuid.MustParse(created.GetResourceId())
	bucket, err := f.queries.GetBucket(
		t.Context(),
		genDb.GetBucketParams{ResourceID: b.bucketID, EnvironmentID: f.envID},
	)
	if err != nil {
		t.Fatalf("read bucket: %v", err)
	}
	b.name = bucket.BucketName
	return b
}

// createBucket creates a bucket named name in the fixture's environment with spec.
func (b *bucketFixture) createBucket(t *testing.T, name string, spec *deploymentv1.BucketSpec) (uuid.UUID, error) {
	t.Helper()
	created, err := b.resources.CreateResource(b.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
		WorkspaceId: b.workspaceID(t).String(), Name: name, Type: resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
		EnvironmentId: b.envID.String(),
		Spec:          &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Bucket{Bucket: spec}},
	})
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.MustParse(created.GetResourceId()), nil
}

// placedBucket is the BucketSpec the bucket's placement in the fixture's environment carries.
func (b *bucketFixture) placedBucket(t *testing.T, bucketID uuid.UUID) *locoControllerV1.BucketSpec {
	t.Helper()
	placement, err := b.queries.GetResourceEnvironmentPlacement(
		t.Context(),
		genDb.GetResourceEnvironmentPlacementParams{
			ResourceID: bucketID, EnvironmentID: b.envID, ClusterID: b.clusterID,
		},
	)
	if err != nil {
		t.Fatalf("bucket placement: %v", err)
	}
	var payload locoControllerV1.PlacementPayload
	if err = json.Unmarshal(placement.DesiredSpec, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.AppSpec.Type != locoControllerV1.ResourceTypeBucket {
		t.Fatalf("placement type = %s, want %s", payload.AppSpec.Type, locoControllerV1.ResourceTypeBucket)
	}
	return payload.AppSpec.BucketSpec
}

// as is a caller holding scope on the fixture's workspace.
func (b *bucketFixture) as(t *testing.T, scope genDb.Scope) context.Context {
	t.Helper()
	return reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: b.userID,
		Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeWorkspace, EntityID: b.workspaceID(t), Scope: genDb.ScopeRead},
			{EntityType: genDb.EntityTypeWorkspace, EntityID: b.workspaceID(t), Scope: scope},
		},
		ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
	})
}

func (b *bucketFixture) bucketPlacement(t *testing.T) genDb.Placement {
	t.Helper()
	placement, err := b.queries.GetResourceEnvironmentPlacement(
		t.Context(),
		genDb.GetResourceEnvironmentPlacementParams{
			ResourceID: b.bucketID, EnvironmentID: b.envID, ClusterID: b.clusterID,
		},
	)
	if err != nil {
		t.Fatalf("bucket placement: %v", err)
	}
	return placement
}

// sentTo returns the Apply the agent sync sends for resource, failing when there is none.
func sentTo(t *testing.T, sent []*agentv1.SyncResponse, resource uuid.UUID) *agentv1.Apply {
	t.Helper()
	for _, message := range sent {
		if message.GetApply().GetResourceId() == resource.String() {
			return message.GetApply()
		}
	}
	t.Fatalf("no Apply for %s in %v", resource, sent)
	return nil
}

func (b *bucketFixture) reveal(t *testing.T) *resourcev1.RevealBucketKeysResponse {
	t.Helper()
	keys, err := b.resources.RevealBucketKeys(b.as(t, genDb.ScopeWrite), &resourcev1.RevealBucketKeysRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(),
	})
	if err != nil {
		t.Fatalf("reveal keys: %v", err)
	}
	return keys
}

func TestCreateBucketPlacesItWithItsKeysAndEndpoint(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)

	if !regexp.MustCompile(`^` + testBucketSlug + `-[0-9a-f]{8}$`).MatchString(b.name) {
		t.Fatalf("bucket name = %q, want %s-<8 hex digits>", b.name, testBucketSlug)
	}
	want := locoControllerV1.BucketSpec{
		BucketName:  b.name,
		ExpiryRules: []locoControllerV1.BucketExpiryRule{{Prefix: "tmp/", Days: 7}},
	}
	if got := b.placedBucket(t, b.bucketID); !reflect.DeepEqual(got, &want) {
		t.Fatalf("placed bucket = %+v, want %+v", got, want)
	}
	host, err := b.queries.GetResourceEnvironmentDomain(t.Context(), genDb.GetResourceEnvironmentDomainParams{
		ResourceID: b.bucketID, EnvironmentID: b.envID,
	})
	if err != nil || host != b.name+"."+testBucketS3Domain {
		t.Fatalf("bucket address = %q (%v), want %s.%s", host, err, b.name, testBucketS3Domain)
	}

	keys := b.reveal(t)
	apply := sentTo(t, b.sendPending(t, b.agent), b.bucketID)
	data := apply.GetEnvSecret().GetData()
	if string(data[locoControllerV1.BucketAccessKeyID]) != keys.GetAccessKeyId() ||
		string(data[locoControllerV1.BucketSecretAccessKey]) != keys.GetSecretAccessKey() ||
		len(keys.GetSecretAccessKey()) != 40 || len(data) != 2 {
		t.Fatalf("env secret = %v, want exactly the bucket's keys %v", data, keys)
	}
	if strings.Contains(string(apply.GetApplication()), keys.GetSecretAccessKey()) {
		t.Fatal("the Application payload carries the secret key")
	}
}

func TestCreateBucketInARegionWithoutAClusterFails(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	_, err := b.resources.CreateResource(b.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
		WorkspaceId: b.workspaceID(t).String(), Name: "elsewhere", Type: resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
		EnvironmentId: b.envID.String(),
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Bucket{Bucket: &deploymentv1.BucketSpec{
			Region: "eu-de-1",
		}}},
	})
	if !errors.Is(err, errNoActiveCluster) {
		t.Fatalf("create in a region without a cluster: %v, want %v", err, errNoActiveCluster)
	}
}

func TestCreateBucketNeedsTheRegionsClusterToRunAnObjectStore(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	setObjectStore := func(running bool) {
		t.Helper()
		if _, err := b.pool.Exec(t.Context(), `UPDATE clusters SET object_store = $1`, running); err != nil {
			t.Fatal(err)
		}
	}
	spec := &deploymentv1.BucketSpec{Region: testRegion}
	setObjectStore(false)
	if _, err := b.createBucket(t, "storeless", spec); !errors.Is(err, configplan.ErrBucketNoObjectStore) {
		t.Fatalf("create in a region whose cluster runs no object store: %v, want %v",
			err, configplan.ErrBucketNoObjectStore)
	}
	setObjectStore(true)
	if _, err := b.createBucket(t, "storeless", spec); err != nil {
		t.Fatalf("create once the cluster runs an object store: %v", err)
	}
}

func TestBucketSecretKeysAreHiddenFromTheSecretsPage(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	secrets := NewSecretServer(b.pool, b.queries, b.provider, testSecretConfig(), limits.Defaults())
	ctx := b.as(t, genDb.ScopeWrite)
	listed, err := secrets.ListSecrets(ctx, &secretv1.ListSecretsRequest{EnvironmentId: b.envID.String()})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.GetSecrets()) != 0 {
		t.Fatalf("secrets page lists %v, want none", listed.GetSecrets())
	}
	name := bucketSecretName(b.bucketID, b.reveal(t).GetAccessKeyId())
	_, err = secrets.SetSecrets(ctx, &secretv1.SetSecretsRequest{
		EnvironmentId: b.envID.String(), Values: map[string]string{name: "mine"},
	})
	if !errors.Is(err, errSecretPrefixReserved) {
		t.Fatalf("set the bucket's key: %v, want %v", err, errSecretPrefixReserved)
	}
	_, err = secrets.DeleteSecrets(ctx, &secretv1.DeleteSecretsRequest{
		EnvironmentId: b.envID.String(), Names: []string{name},
	})
	if !errors.Is(err, ErrSecretNotFound) && !errors.Is(err, ErrSecretInUse) {
		t.Fatalf("delete the bucket's key: %v, want a refusal", err)
	}
	if keys := b.reveal(t); len(keys.GetSecretAccessKey()) != 40 {
		t.Fatalf("bucket key after the refused edits = %q", keys.GetSecretAccessKey())
	}
}

// testOrigin is a website a test lets use a bucket from the browser.
const testOrigin = "https://app.example.com"

// testExposedHeader is the response header a CORS rule exposes by default.
const testExposedHeader = "ETag"

func TestCreateBucketFillsItsCORSDefaults(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	id, err := b.createBucket(t, "photos", &deploymentv1.BucketSpec{
		Region: testRegion, CorsRules: []*deploymentv1.BucketCorsRule{{Origins: []string{testOrigin}}},
	})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	want := []locoControllerV1.BucketCORSRule{{
		Origins:        []string{testOrigin},
		Methods:        []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPost},
		RequestHeaders: []string{"*"},
		ExposedHeaders: []string{testExposedHeader},
		MaxAgeSeconds:  3600,
	}}
	if got := b.placedBucket(t, id).CORSRules; !reflect.DeepEqual(got, want) {
		t.Fatalf("placed CORS rules = %+v, want %+v", got, want)
	}
}

func TestUpdateBucketCORSRulesFillsDefaultsAndLeavesExpiryAlone(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	update := func(rules ...*deploymentv1.BucketCorsRule) {
		t.Helper()
		config, err := b.queries.GetResourceEnvironment(t.Context(), genDb.GetResourceEnvironmentParams{
			ResourceID: b.bucketID, EnvironmentID: b.envID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = b.resources.UpdateResource(b.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
			ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Revision: config.Revision,
			BucketCorsRules: &resourcev1.BucketCorsRules{Rules: rules},
		}); err != nil {
			t.Fatalf("update CORS rules: %v", err)
		}
	}
	want := locoControllerV1.BucketSpec{
		BucketName:  b.name,
		ExpiryRules: []locoControllerV1.BucketExpiryRule{{Prefix: "tmp/", Days: 7}},
		CORSRules: []locoControllerV1.BucketCORSRule{
			{
				Origins:        []string{testOrigin},
				Methods:        []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPost},
				RequestHeaders: []string{"*"},
				ExposedHeaders: []string{testExposedHeader},
				MaxAgeSeconds:  3600,
			},
			{
				Origins: []string{"*"}, Methods: []string{http.MethodGet},
				RequestHeaders: []string{"range"}, ExposedHeaders: []string{"x-amz-meta-owner"}, MaxAgeSeconds: 0,
			},
		},
	}
	update(
		&deploymentv1.BucketCorsRule{Origins: []string{testOrigin}},
		&deploymentv1.BucketCorsRule{
			Origins: []string{"*"}, Methods: []string{http.MethodGet}, RequestHeaders: []string{"range"},
			ExposedHeaders: []string{"x-amz-meta-owner"}, MaxAgeSeconds: new(int32(0)),
		},
	)
	if got := b.placedBucket(t, b.bucketID); !reflect.DeepEqual(got, &want) {
		t.Fatalf("placed bucket = %+v, want %+v", got, want)
	}
	var recorded string
	if err := b.pool.QueryRow(t.Context(), `SELECT changes->'bucket.corsRules'->'after'->0->'origins'->>0
FROM audit_log WHERE action = 'resource.updated' AND target_id = $1`, b.bucketID).Scan(&recorded); err != nil ||
		recorded != testOrigin {
		t.Fatalf("audited origin = %q (%v), want %s", recorded, err, testOrigin)
	}

	update()
	want.CORSRules = nil
	if got := b.placedBucket(t, b.bucketID); !reflect.DeepEqual(got, &want) {
		t.Fatalf("placed bucket after removing every rule = %+v, want %+v", got, want)
	}
}

func TestUpdateBucketExpiryRulesPlacesItAgainAndKeepsItsRegion(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	before := b.bucketPlacement(t)
	config, err := b.queries.GetResourceEnvironment(t.Context(), genDb.GetResourceEnvironmentParams{
		ResourceID: b.bucketID, EnvironmentID: b.envID,
	})
	if err != nil {
		t.Fatal(err)
	}
	update := func(revision int64) error {
		t.Helper()
		_, updateErr := b.resources.UpdateResource(b.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
			ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Revision: revision,
			BucketExpiryRules: &resourcev1.BucketExpiryRules{Rules: []*deploymentv1.BucketExpiryRule{
				{Prefix: "", Days: 30}, {Prefix: "logs/", Days: 2},
			}},
		})
		return updateErr
	}
	if err = update(config.Revision - 1); !errors.Is(err, errResourceRevisionMoved) {
		t.Fatalf("update from an old revision: %v, want %v", err, errResourceRevisionMoved)
	}
	if err = update(config.Revision); err != nil {
		t.Fatalf("update rules: %v", err)
	}
	after := b.bucketPlacement(t)
	var payload locoControllerV1.PlacementPayload
	if err = json.Unmarshal(after.DesiredSpec, &payload); err != nil {
		t.Fatal(err)
	}
	want := []locoControllerV1.BucketExpiryRule{{Prefix: "", Days: 30}, {Prefix: "logs/", Days: 2}}
	if after.DesiredRevision <= before.DesiredRevision || !slices.Equal(payload.AppSpec.BucketSpec.ExpiryRules, want) {
		t.Fatalf("placement revision %d -> %d with rules %v, want a new revision with %v",
			before.DesiredRevision, after.DesiredRevision, payload.AppSpec.BucketSpec.ExpiryRules, want)
	}

	_, err = b.resources.UpdateResource(b.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Revision: config.Revision + 1,
		Regions: &resourcev1.RegionTargets{Targets: map[string]*resourcev1.RegionTarget{"eu-de-1": {Enabled: true}}},
	})
	if !errors.Is(err, errOnlyServiceResources) {
		t.Fatalf("move the bucket: %v, want %v", err, errOnlyServiceResources)
	}
	if moved := b.bucketPlacement(t); moved.DesiredRevision != after.DesiredRevision || moved.Region != testRegion {
		t.Fatalf("placement after the refused move = %s revision %d", moved.Region, moved.DesiredRevision)
	}
}

func TestRotateBucketKeysKeepsThePreviousPairForADay(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	first := b.reveal(t)
	b.sendPending(t, b.agent)
	b.rotate(t)
	second := b.reveal(t)
	data := sentTo(t, b.sendPending(t, b.agent), b.bucketID).GetEnvSecret().GetData()
	expires, err := time.Parse(time.RFC3339, string(data[locoControllerV1.BucketPreviousKeysExpireAt]))
	if err != nil || time.Until(expires) < 23*time.Hour || time.Until(expires) > 25*time.Hour {
		t.Fatalf(
			"previous keys expire at %q (%v), want in a day",
			data[locoControllerV1.BucketPreviousKeysExpireAt],
			err,
		)
	}
	if second.GetAccessKeyId() == first.GetAccessKeyId() ||
		string(data[locoControllerV1.BucketAccessKeyID]) != second.GetAccessKeyId() ||
		string(data[locoControllerV1.BucketSecretAccessKey]) != second.GetSecretAccessKey() ||
		string(data[locoControllerV1.BucketPreviousAccessKeyID]) != first.GetAccessKeyId() ||
		string(data[locoControllerV1.BucketPreviousSecretAccessKey]) != first.GetSecretAccessKey() {
		t.Fatalf("env secret after a rotation = %v, want %v then %v", data, second, first)
	}

	b.endKeyGrace(t)
	b.rotate(t)
	third := b.reveal(t)
	data = sentTo(t, b.sendPending(t, b.agent), b.bucketID).GetEnvSecret().GetData()
	if string(data[locoControllerV1.BucketAccessKeyID]) != third.GetAccessKeyId() ||
		string(data[locoControllerV1.BucketPreviousAccessKeyID]) != second.GetAccessKeyId() ||
		string(data[locoControllerV1.BucketPreviousSecretAccessKey]) != second.GetSecretAccessKey() {
		t.Fatalf("env secret after a second rotation = %v, want %v then %v and no %v", data, third, second, first)
	}
}

func TestListResourceOutputsReportsWhenTheReplacedPairStops(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	previousExpiry := func() *timestamppb.Timestamp {
		t.Helper()
		listed, err := b.resources.ListResourceOutputs(b.as(t, genDb.ScopeRead), &resourcev1.ListResourceOutputsRequest{
			EnvironmentId: b.envID.String(), ResourceId: b.bucketID.String(),
		})
		if err != nil || len(listed.GetResources()) != 1 {
			t.Fatalf("list bucket outputs: %v %v", listed, err)
		}
		return listed.GetResources()[0].GetPreviousKeysExpireAt()
	}
	if got := previousExpiry(); got != nil {
		t.Fatalf("previous keys of a new bucket expire at %v, want none", got)
	}

	b.rotate(t)
	if until := time.Until(previousExpiry().AsTime()); until < 23*time.Hour || until > 25*time.Hour {
		t.Fatalf("outputs say previous keys expire in %v, want a day", until)
	}

	b.endKeyGrace(t)
	if got := previousExpiry(); got != nil {
		t.Fatalf("outputs say previous keys expire at %v after the grace, want none", got)
	}
}

func TestRotateBucketKeysRefusesARotationWhileTheReplacedPairStillWorks(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	b.rotate(t)
	current := b.reveal(t)
	before := b.bucketPlacement(t).DesiredRevision

	if err := b.tryRotate(t, false); !errors.Is(err, errBucketKeysInGrace) {
		t.Fatalf("rotation inside the grace: %v, want %v", err, errBucketKeysInGrace)
	}
	if got := b.reveal(t); got.GetAccessKeyId() != current.GetAccessKeyId() {
		t.Fatalf("current key after a refused rotation = %s, want %s", got.GetAccessKeyId(), current.GetAccessKeyId())
	}
	if after := b.bucketPlacement(t).DesiredRevision; after != before {
		t.Fatalf("placement revision %d -> %d after a refused rotation, want unchanged", before, after)
	}

	b.endKeyGrace(t)
	b.rotate(t)
}

func TestRotateBucketKeysWithRevokePreviousStopsTheOldKeysAtOnce(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	b.sendPending(t, b.agent)
	b.rotate(t)
	b.sendPending(t, b.agent)

	if err := b.tryRotate(t, true); err != nil {
		t.Fatalf("rotate with revoke_previous inside the grace: %v", err)
	}
	b.wantOnlyCurrentKeys(t)
}

func TestRotateBucketKeysWithRevokePreviousLeavesNothingToWaitFor(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	b.sendPending(t, b.agent)

	if err := b.tryRotate(t, true); err != nil {
		t.Fatalf("rotate with revoke_previous: %v", err)
	}
	b.wantOnlyCurrentKeys(t)
	if err := b.tryRotate(t, false); err != nil {
		t.Fatalf("rotate after revoking the old keys: %v", err)
	}
}

// wantOnlyCurrentKeys checks that the bucket's next env secret holds its current keys and no previous pair.
func (b *bucketFixture) wantOnlyCurrentKeys(t *testing.T) {
	t.Helper()
	current := b.reveal(t)
	data := sentTo(t, b.sendPending(t, b.agent), b.bucketID).GetEnvSecret().GetData()
	if got := string(data[locoControllerV1.BucketAccessKeyID]); got != current.GetAccessKeyId() {
		t.Fatalf("env secret access key = %q, want %s", got, current.GetAccessKeyId())
	}
	if previous, ok := data[locoControllerV1.BucketPreviousAccessKeyID]; ok {
		t.Fatalf("env secret keeps previous key %q, want none", previous)
	}
}

// rotate rotates the bucket's keys as a writer, keeping the replaced keys for the grace.
func (b *bucketFixture) rotate(t *testing.T) {
	t.Helper()
	if err := b.tryRotate(t, false); err != nil {
		t.Fatalf("rotate: %v", err)
	}
}

func (b *bucketFixture) tryRotate(t *testing.T, revokePrevious bool) error {
	t.Helper()
	_, err := b.resources.RotateBucketKeys(b.as(t, genDb.ScopeWrite), &resourcev1.RotateBucketKeysRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), RevokePrevious: revokePrevious,
	})
	return err
}

// endKeyGrace makes the bucket's previous keys expire, as a day after a rotation does.
func (b *bucketFixture) endKeyGrace(t *testing.T) {
	t.Helper()
	if _, err := b.pool.Exec(t.Context(),
		`UPDATE buckets SET previous_expires_at = NOW() - interval '1 second'
		 WHERE resource_id = $1 AND environment_id = $2 AND previous_expires_at IS NOT NULL`, b.bucketID, b.envID,
	); err != nil {
		t.Fatal(err)
	}
}

func TestRevealBucketKeysNeedsWriteAndIsAudited(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	request := &resourcev1.RevealBucketKeysRequest{ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String()}
	if _, err := b.resources.RevealBucketKeys(b.as(t, genDb.ScopeRead), request); connect.CodeOf(err) !=
		connect.CodePermissionDenied {
		t.Fatalf("reveal as a reader: %v, want PermissionDenied", err)
	}
	b.reveal(t)
	var revealed int
	if err := b.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM audit_log WHERE action = $1 AND resource_id = $2`, audit.ResourceKeysRevealed, b.bucketID,
	).Scan(&revealed); err != nil {
		t.Fatal(err)
	}
	if revealed != 1 {
		t.Fatalf("%d %s records, want 1", revealed, audit.ResourceKeysRevealed)
	}
}

// addresses reads every place that states the fixture bucket's address and fails unless each says want, and that
// clients need path style exactly when pathStyle.
func (b *bucketFixture) addresses(t *testing.T, domain, endpoint, address string, pathStyle bool) {
	t.Helper()
	target, err := b.resources.bucketTarget(
		b.as(t, genDb.ScopeRead), b.bucketID.String(), b.envID.String(), actions.GetResource,
	)
	if err != nil {
		t.Fatal(err)
	}
	if want := (bucketaddress.Address{Endpoint: endpoint, URL: address, PathStyle: pathStyle}); target.address != want {
		t.Errorf("the API's own client reaches %+v, want %+v", target.address, want)
	}
	listed, err := b.resources.ListResourceOutputs(b.as(t, genDb.ScopeRead), &resourcev1.ListResourceOutputsRequest{
		EnvironmentId: b.envID.String(), ResourceId: b.bucketID.String(),
	})
	if err != nil || len(listed.GetResources()) != 1 {
		t.Fatalf("list bucket outputs: %v %v", listed, err)
	}
	values := map[string]string{}
	for _, output := range listed.GetResources()[0].GetOutputs() {
		values[output.GetKey()] = output.GetValue()
	}
	if values[varref.S3Endpoint] != endpoint || values[varref.S3ForcePathStyle] != strconv.FormatBool(pathStyle) {
		t.Errorf("outputs = %v, want endpoint %s and path style %v", values, endpoint, pathStyle)
	}
	got, err := b.resources.GetResource(b.as(t, genDb.ScopeRead), &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: b.bucketID.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	stated := got.GetResource().GetDomains()[0]
	if stated.GetDomain() != domain || stated.GetBucketAddress().GetEndpoint() != endpoint ||
		stated.GetBucketAddress().GetUrl() != address {
		t.Errorf("resource domain = %v, want %s, endpoint %s and URL %s", stated, domain, endpoint, address)
	}
}

func (b *bucketFixture) setStoreHostname(t *testing.T, clusterID uuid.UUID, hostname string) {
	t.Helper()
	if _, err := b.pool.Exec(
		t.Context(), `UPDATE clusters SET object_store_hostname = $2 WHERE id = $1`, clusterID, hostname,
	); err != nil {
		t.Fatal(err)
	}
}

func TestABucketsAddressFollowsTheHostnameOfTheStoreThatHoldsIt(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	regionDomain := b.name + "." + testBucketS3Domain
	atRegion := func() {
		t.Helper()
		b.addresses(t, regionDomain, "https://"+testBucketS3Domain, "https://"+regionDomain, false)
	}
	atRegion()

	for _, hostname := range []string{testStoreHostname, "files.example.test"} {
		b.setStoreHostname(t, b.clusterID, hostname)
		b.addresses(t, hostname, "https://"+hostname, "https://"+hostname+"/"+b.name, true)
	}

	var other uuid.UUID
	if err := b.pool.QueryRow(t.Context(), `
INSERT INTO clusters (name, region, provider, is_active, is_default, domains, object_store, object_store_hostname)
VALUES ('newer', $1, 'kubernetes', true, true, ARRAY[$2], true, 'newer.example.test') RETURNING id`,
		testRegion, testBucketAppDomain).Scan(&other); err != nil {
		t.Fatal(err)
	}
	b.addresses(t, "files.example.test", "https://files.example.test", "https://files.example.test/"+b.name, true)

	b.setStoreHostname(t, b.clusterID, "")
	atRegion()
}

func TestABucketAtItsStoresHostnameNeedsNoAppDomain(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	unserved := func() []string {
		t.Helper()
		var domains []string
		if err := b.pool.QueryRow(t.Context(),
			`SELECT unserved_domains FROM resource_region_inputs WHERE resource_id = $1`, b.bucketID,
		).Scan(&domains); err != nil {
			t.Fatal(err)
		}
		return domains
	}
	if _, err := b.pool.Exec(t.Context(), `UPDATE clusters SET domains = ARRAY['other.test']`); err != nil {
		t.Fatal(err)
	}
	if want := []string{b.name + "." + testBucketS3Domain}; !slices.Equal(unserved(), want) {
		t.Fatalf("unserved domains = %v, want %v", unserved(), want)
	}
	b.setStoreHostname(t, b.clusterID, testStoreHostname)
	if got := unserved(); len(got) != 0 {
		t.Fatalf("unserved domains at the store's hostname = %v, want none", got)
	}
}

func TestBucketOutputsKeepTheSecretKeyOutOfPlainValues(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	keys := b.reveal(t)

	listed, err := b.resources.ListResourceOutputs(b.as(t, genDb.ScopeRead), &resourcev1.ListResourceOutputsRequest{
		EnvironmentId: b.envID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var outputs *resourcev1.ResourceOutputs
	for _, resource := range listed.GetResources() {
		if resource.GetResourceSlug() == testBucketSlug {
			outputs = resource
		}
	}
	values := map[string]string{}
	for _, output := range outputs.GetOutputs() {
		values[output.GetKey()] = output.GetValue()
		if output.GetSecret() != (output.GetKey() == varref.S3SecretAccessKey) {
			t.Fatalf("output %s secret = %v", output.GetKey(), output.GetSecret())
		}
	}
	if values[varref.S3Bucket] != b.name || values[varref.S3Region] != testRegion ||
		values[varref.S3AccessKeyID] != keys.GetAccessKeyId() || values[varref.S3SecretAccessKey] != "" ||
		values[varref.S3Endpoint] != "https://"+testBucketS3Domain ||
		outputs.GetKeysCreatedAt() == nil {
		t.Fatalf("bucket outputs = %v (keys made %v)", values, outputs.GetKeysCreatedAt())
	}

	created, err := b.deployConsumer(t, genDb.ScopeWrite, map[string]string{
		consumerKeyVar:    ref(testBucketSlug, varref.S3AccessKeyID),
		consumerSecretVar: ref(testBucketSlug, varref.S3SecretAccessKey),
	})
	if err != nil {
		t.Fatalf("deploy a consumer: %v", err)
	}
	deployment, err := b.queries.GetDeploymentByID(t.Context(), uuid.MustParse(created.GetDeploymentId()))
	if err != nil {
		t.Fatal(err)
	}
	if deployment.PlainEnv["S3_KEY"] != keys.GetAccessKeyId() || deployment.PlainEnv[consumerSecretVar] != "" ||
		strings.Contains(string(deployment.Spec), keys.GetSecretAccessKey()) {
		t.Fatalf("consumer plain env = %v, want only the access key id", deployment.PlainEnv)
	}
	apply := sentTo(t, b.sendPending(t, b.agent), b.resourceID)
	if got := string(apply.GetEnvSecret().GetData()[consumerSecretVar]); got != keys.GetSecretAccessKey() {
		t.Fatalf("consumer env secret S3_SECRET = %q, want the bucket's secret key", got)
	}
}

func TestOneResourcesOutputsNeedReadOnThatResourceAndHoldOnlyWhatItProvides(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	secrets := NewSecretServer(b.pool, b.queries, b.provider, testSecretConfig(), limits.Defaults())
	if _, err := secrets.SetSecrets(b.as(t, genDb.ScopeWrite), &secretv1.SetSecretsRequest{
		EnvironmentId: b.envID.String(), Values: map[string]string{"API_TOKEN": plaintextValue},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.deployConsumer(t, genDb.ScopeWrite, map[string]string{
		consumerKeyVar: ref(testBucketSlug, varref.S3AccessKeyID),
		"TOKEN":        varref.Ref{Source: varref.Secrets, Key: "API_TOKEN"}.String(),
		"GREETING":     "hello",
	}); err != nil {
		t.Fatalf("deploy a consumer: %v", err)
	}
	reader := func(resourceID uuid.UUID) context.Context {
		return reqctx.WithPrincipal(t.Context(), reqctx.Principal{
			UserID: b.userID,
			Scopes: []genDb.EntityScope{
				{EntityType: genDb.EntityTypeResource, EntityID: resourceID, Scope: genDb.ScopeRead},
			},
			ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
		})
	}
	list := func(ctx context.Context, environmentID, resourceID uuid.UUID) (*resourcev1.ResourceOutputs, error) {
		listed, err := b.resources.ListResourceOutputs(ctx, &resourcev1.ListResourceOutputsRequest{
			EnvironmentId: environmentID.String(), ResourceId: resourceID.String(),
		})
		if err != nil {
			return nil, err
		}
		if len(listed.GetResources()) != 1 || listed.GetResources()[0].GetResourceId() != resourceID.String() {
			t.Fatalf("outputs = %v, want %s alone", listed.GetResources(), resourceID)
		}
		return listed.GetResources()[0], nil
	}
	keys := func(outputs *resourcev1.ResourceOutputs) []string {
		var names []string
		for _, output := range outputs.GetOutputs() {
			if !output.GetBuiltIn() {
				names = append(names, output.GetKey())
			}
		}
		return names
	}

	whole, err := b.resources.ListResourceOutputs(b.as(t, genDb.ScopeRead), &resourcev1.ListResourceOutputsRequest{
		EnvironmentId: b.envID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, resource := range whole.GetResources() {
		if resource.GetResourceId() == b.bucketID.String() && len(resource.GetUsedBy()) == 0 {
			t.Fatal("the workspace listing names no user of the bucket; the consumer did not deploy")
		}
	}

	bucket, err := list(reader(b.bucketID), b.envID, b.bucketID)
	if err != nil {
		t.Fatalf("list the bucket's outputs with read on it: %v", err)
	}
	if len(bucket.GetOutputs()) == 0 || len(bucket.GetUsedBy()) != 0 {
		t.Fatalf("bucket outputs %v used by %v, want its outputs and no user", bucket.GetOutputs(), bucket.GetUsedBy())
	}
	service, err := list(reader(b.resourceID), b.envID, b.resourceID)
	if err != nil {
		t.Fatalf("list the service's outputs with read on it: %v", err)
	}
	if got := keys(service); !slices.Equal(got, []string{"GREETING"}) {
		t.Fatalf("service variables = %v, want GREETING alone, without values from the bucket or a secret", got)
	}

	if _, err = b.resources.ListResourceOutputs(reader(b.bucketID), &resourcev1.ListResourceOutputsRequest{
		EnvironmentId: b.envID.String(),
	}); err == nil {
		t.Fatal("listed every resource's outputs with read on one bucket")
	}
	if _, err = list(reader(b.resourceID), b.envID, b.bucketID); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("list the bucket's outputs with read on another resource: %v, want PermissionDenied", err)
	}
	missing := uuid.New()
	if _, err = list(reader(missing), b.envID, missing); !errors.Is(err, ErrEnvironmentNotFound) {
		t.Fatalf("list a resource that does not exist: %v, want %v", err, ErrEnvironmentNotFound)
	}
	deleted, err := b.createBucket(t, "old", &deploymentv1.BucketSpec{Region: testRegion})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.resources.DeleteResource(b.as(t, genDb.ScopeAdmin), &resourcev1.DeleteResourceRequest{
		ResourceId: deleted.String(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = list(reader(deleted), b.envID, deleted); !errors.Is(err, ErrEnvironmentNotFound) {
		t.Fatalf("list a deleted bucket: %v, want %v", err, ErrEnvironmentNotFound)
	}
	elsewhere := b.tenant.resource(t, b.tenant.workspace(t, "other"), "elsewhere", &resourcev1.ServiceSpec{})
	if _, err = list(reader(elsewhere), b.envID, elsewhere); !errors.Is(err, ErrEnvironmentNotFound) {
		t.Fatalf("list another workspace's resource in this environment: %v, want %v", err, ErrEnvironmentNotFound)
	}
}

func TestDeleteBucketRemovesItsPlacementKeysAndEndpoint(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	if _, err := b.resources.DeleteResource(b.as(t, genDb.ScopeAdmin), &resourcev1.DeleteResourceRequest{
		ResourceId: b.bucketID.String(),
	}); err != nil {
		t.Fatalf("delete bucket: %v", err)
	}
	var deleted bool
	if err := b.pool.QueryRow(t.Context(),
		`SELECT desired_deleted FROM placements WHERE resource_id = $1`, b.bucketID).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	var keys, domains int
	if err := b.pool.QueryRow(t.Context(), `
SELECT (SELECT count(*) FROM secrets WHERE resource_id = $1),
       (SELECT count(*) FROM resource_domains WHERE resource_id = $1)`,
		b.bucketID).Scan(&keys, &domains); err != nil {
		t.Fatal(err)
	}
	if !deleted || keys != 0 || domains != 0 {
		t.Fatalf("after delete: placement deleted %v, %d keys, %d domains", deleted, keys, domains)
	}
}

func TestBucketStatusFollowsItsPlacement(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	status := func() resourcev1.ResourceStatus {
		t.Helper()
		statuses, err := b.resources.environmentStatuses(t.Context(), []uuid.UUID{b.bucketID})
		if err != nil {
			t.Fatal(err)
		}
		return statuses[b.bucketID][0].GetStatus()
	}
	if got := status(); got != resourcev1.ResourceStatus_RESOURCE_STATUS_DEPLOYING {
		t.Fatalf("new bucket status = %s, want DEPLOYING", got)
	}
	if _, err := b.pool.Exec(t.Context(),
		`UPDATE placements SET ready_replicas = 1, status = 'running' WHERE resource_id = $1`, b.bucketID); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY {
		t.Fatalf("ready bucket status = %s, want HEALTHY", got)
	}
}

func TestBucketsCountTowardTheWorkspaceResourceLimit(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	var count int32
	if err := b.pool.QueryRow(t.Context(), `SELECT count(*) FROM resources WHERE workspace_id = $1`,
		b.workspaceID(t)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	counts := limits.Defaults()
	limits.ResourcesPerWorkspace.Set(counts, count)
	b.resources.counts = counts
	_, err := b.resources.CreateResource(b.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
		WorkspaceId: b.workspaceID(t).String(), Name: "another", Type: resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
		EnvironmentId: b.envID.String(),
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Bucket{Bucket: &deploymentv1.BucketSpec{
			Region: testRegion,
		}}},
	})
	if !errors.Is(err, limits.ErrLimitReached) {
		t.Fatalf("create past the limit: %v, want %v", err, limits.ErrLimitReached)
	}
}

// stubS3 answers S3 requests for the fixture's bucket at its own host, recording the host and
// the access key id each request signs with; ready false answers as a bucket its cluster has not
// created yet.
type stubS3 struct {
	ready   bool
	objects map[string]string
	hosts   []string
	keyIDs  []string
	// deleting runs before an object is deleted.
	deleting func()
}

func (s *stubS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.hosts = append(s.hosts, r.Host)
	if credential := r.Header.Get("Authorization"); credential != "" {
		_, after, _ := strings.Cut(credential, "Credential=")
		keyID, _, _ := strings.Cut(after, "/")
		s.keyIDs = append(s.keyIDs, keyID)
	}
	if !s.ready {
		w.WriteHeader(http.StatusNotFound)
		writeStub(w, `<Error><Code>NoSuchBucket</Code><Message>no bucket</Message></Error>`)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		writeStub(w, `<ListBucketResult><Name>media</Name><Prefix>photos/</Prefix><KeyCount>3</KeyCount>`+
			`<IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken>`+
			`<CommonPrefixes><Prefix>photos/2026/</Prefix></CommonPrefixes>`+
			`<Contents><Key>photos/</Key><Size>0</Size><LastModified>2026-12-01T00:00:00Z</LastModified></Contents>`+
			`<Contents><Key>photos/cat.png</Key><Size>42</Size><LastModified>2026-12-01T00:00:00Z</LastModified></Contents>`+
			`</ListBucketResult>`)
	case r.Method == http.MethodHead && key == "":
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodHead:
		if _, ok := s.objects[key]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodDelete:
		s.deleting()
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func writeStub(w http.ResponseWriter, body string) {
	if _, err := w.Write([]byte(body)); err != nil {
		panic(err)
	}
}

// serveObjects sends every request the API makes to a bucket host to stub.
func (b *bucketFixture) serveObjects(t *testing.T, stub http.Handler) {
	t.Helper()
	server := httptest.NewTLSServer(stub)
	t.Cleanup(server.Close)
	client := server.Client()
	base, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("httptest transport is %T", client.Transport)
	}
	transport := base.Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	// httptest's certificate names example.com.
	transport.TLSClientConfig.ServerName = "example.com"
	client.Transport = transport
	b.resources.placer.config.HTTPClient = client
}

func TestBucketObjectRequestsUseTheBucketKeysAndMapS3Errors(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	stub := &stubS3{objects: map[string]string{testObjectKey: "meow"}}
	b.serveObjects(t, stub)
	ctx := b.as(t, genDb.ScopeWrite)
	list := &resourcev1.ListBucketObjectsRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Prefix: "photos/",
	}

	_, err := b.resources.ListBucketObjects(ctx, list)
	if connect.CodeOf(err) != connect.CodeUnavailable || strings.Contains(err.Error(), "NoSuchBucket") {
		t.Fatalf("list before the bucket exists: %v, want Unavailable without the S3 cause", err)
	}

	if _, err = b.pool.Exec(t.Context(),
		`UPDATE buckets SET keys_created_at = NOW() - interval '10 minutes' WHERE resource_id = $1`, b.bucketID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err = b.resources.ListBucketObjects(ctx, list); err == nil || connect.CodeOf(err) == connect.CodeUnavailable {
		t.Fatalf("list of a missing bucket long after its keys: %v, want a failure, not Unavailable", err)
	}

	stub.ready = true
	page, err := b.resources.ListBucketObjects(ctx, list)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !slices.Equal(page.GetFolders(), []string{"photos/2026/"}) || len(page.GetObjects()) != 1 ||
		page.GetObjects()[0].GetKey() != testObjectKey || page.GetObjects()[0].GetSizeBytes() != 42 ||
		page.GetNextPageToken() != "next" {
		t.Fatalf("page = %v", page)
	}

	link, err := b.resources.GetBucketObjectURL(ctx, &resourcev1.GetBucketObjectURLRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Key: testObjectKey,
	})
	keys := b.reveal(t)
	if err != nil ||
		!strings.HasPrefix(link.GetUrl(), "https://"+b.name+"."+testBucketS3Domain+"/"+testObjectKey+"?") ||
		!strings.Contains(link.GetUrl(), "X-Amz-Signature=") ||
		strings.Contains(link.GetUrl(), keys.GetSecretAccessKey()) ||
		time.Until(link.GetExpiresAt().AsTime()) < 59*time.Minute {
		t.Fatalf("link = %v, %v", link, err)
	}
	week := 7 * 24 * time.Hour
	link, err = b.resources.GetBucketObjectURL(ctx, &resourcev1.GetBucketObjectURLRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Key: testObjectKey,
		Lifetime: durationpb.New(week),
	})
	if err != nil ||
		!strings.Contains(link.GetUrl(), "X-Amz-Expires=604800&") ||
		(time.Until(link.GetExpiresAt().AsTime())-week).Abs() > time.Minute {
		t.Fatalf("link for a week = %v, %v", link, err)
	}
	_, err = b.resources.GetBucketObjectURL(ctx, &resourcev1.GetBucketObjectURLRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Key: "photos/dog.png",
	})
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("link to a missing object: %v, want NotFound", err)
	}

	caller, disconnect := context.WithCancel(ctx)
	defer disconnect()
	stub.deleting = disconnect
	if _, err = b.resources.DeleteBucketObject(caller, &resourcev1.DeleteBucketObjectRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Key: testObjectKey,
	}); err != nil {
		t.Fatalf("delete for a caller that disconnects meanwhile: %v", err)
	}
	var key string
	if err = b.pool.QueryRow(t.Context(),
		`SELECT data->>'key' FROM audit_log WHERE action = $1 AND target_id = $2`,
		audit.BucketObjectDeleted, b.bucketID,
	).Scan(&key); err != nil || key != testObjectKey {
		t.Fatalf("audited the delete of %q, %v", key, err)
	}
	if _, held := stub.objects[testObjectKey]; held {
		t.Fatal("the object survived its delete")
	}
	if len(stub.keyIDs) < 4 {
		t.Fatalf("stub saw %d signed requests, want every request signed", len(stub.keyIDs))
	}
	for _, keyID := range stub.keyIDs {
		if keyID != keys.GetAccessKeyId() {
			t.Fatalf("a request signed with %q, want the bucket's key %q", keyID, keys.GetAccessKeyId())
		}
	}
	for _, host := range stub.hosts {
		if host != b.name+"."+testBucketS3Domain {
			t.Fatalf("a request went to %q, want the bucket's host %s.%s", host, b.name, testBucketS3Domain)
		}
	}
}

func TestBucketObjectLinksAreAudited(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	stub := &stubS3{ready: true, objects: map[string]string{testObjectKey: "meow"}}
	b.serveObjects(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A slow store: the link is signed over a second after the request arrives.
		time.Sleep(1100 * time.Millisecond)
		stub.ServeHTTP(w, r)
	}))
	linkTo := func(ctx context.Context, key string) (*resourcev1.GetBucketObjectURLResponse, error) {
		return b.resources.GetBucketObjectURL(ctx, &resourcev1.GetBucketObjectURLRequest{
			ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Key: key,
			Lifetime: durationpb.New(24 * time.Hour),
		})
	}
	type record struct {
		Data map[string]string
		Row  string
	}
	records := func() []record {
		t.Helper()
		rows, err := b.pool.Query(t.Context(),
			`SELECT data, to_jsonb(a)::text AS row FROM audit_log a WHERE action = $1 AND target_id = $2`,
			audit.BucketLinkCreated, b.bucketID)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByName[record])
		if err != nil {
			t.Fatal(err)
		}
		return found
	}

	stranger := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: b.userID, ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
	})
	if link, err := linkTo(stranger, testObjectKey); err == nil {
		t.Fatalf("a caller without access got %v", link)
	}
	reader := b.as(t, genDb.ScopeRead)
	if _, err := linkTo(reader, "photos/dog.png"); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("link to a missing object: %v, want NotFound", err)
	}
	if got := records(); len(got) != 0 {
		t.Fatalf("requests that made no link recorded %v", got)
	}

	link, err := linkTo(reader, testObjectKey)
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	got := records()
	if len(got) != 1 {
		t.Fatalf("one link recorded %v", got)
	}
	data := got[0].Data
	want := map[string]string{
		"key": testObjectKey, "expires_at": link.GetExpiresAt().AsTime().Format(time.RFC3339),
	}
	if !maps.Equal(data, want) {
		t.Fatalf("recorded %v, want %v", data, want)
	}
	signed, err := url.Parse(link.GetUrl())
	if err != nil {
		t.Fatal(err)
	}
	signedAt, err := time.Parse("20060102T150405Z", signed.Query().Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	if stops := signedAt.Add(24 * time.Hour).Format(time.RFC3339); data["expires_at"] < stops {
		t.Fatalf("recorded expiry %s, but the link works until %s", data["expires_at"], stops)
	}
	for _, part := range []string{testBucketS3Domain, "X-Amz-"} {
		if strings.Contains(got[0].Row, part) {
			t.Fatalf("the record holds %q, a part of the link: %s", part, got[0].Row)
		}
	}

	if _, err = b.pool.Exec(t.Context(), failEventInsertsSQL); err != nil {
		t.Fatal(err)
	}
	link, err = linkTo(reader, testObjectKey)
	if err == nil || link != nil {
		t.Fatalf("link without its record = %v, %v, want only an error", link, err)
	}
	if strings.Contains(err.Error(), "X-Amz-") {
		t.Fatalf("the error holds a part of the link: %v", err)
	}
}

func TestDeleteBucketObjectNeedsWrite(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	_, err := b.resources.DeleteBucketObject(b.as(t, genDb.ScopeRead), &resourcev1.DeleteBucketObjectRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Key: "a",
	})
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("delete as a reader: %v, want PermissionDenied", err)
	}
}

func TestAConsumerKeepsAMatchingKeyPairAcrossRotations(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	first := b.reveal(t)
	if _, err := b.deployConsumer(t, genDb.ScopeWrite, map[string]string{
		consumerKeyVar:    ref(testBucketSlug, varref.S3AccessKeyID),
		consumerSecretVar: ref(testBucketSlug, varref.S3SecretAccessKey),
	}); err != nil {
		t.Fatalf("deploy a consumer: %v", err)
	}
	b.sendPending(t, b.agent)
	b.rotate(t)
	if err := restartResource(t, b.deployFixture, b.envID, "", genDb.ScopeWrite); err != nil {
		t.Fatalf("restart the consumer: %v", err)
	}
	apply := sentTo(t, b.sendPending(t, b.agent), b.resourceID)
	if got := string(apply.GetEnvSecret().GetData()[consumerSecretVar]); got != first.GetSecretAccessKey() {
		t.Fatalf(
			"consumer secret after a rotation = %q, want the secret of its access key %s",
			got,
			first.GetAccessKeyId(),
		)
	}

	b.endKeyGrace(t)
	b.rotate(t)
	if err := restartResource(t, b.deployFixture, b.envID, "", genDb.ScopeWrite); err != nil {
		t.Fatalf("restart the consumer: %v", err)
	}
	apply = sentTo(t, b.sendPending(t, b.agent), b.resourceID)
	if got := string(apply.GetEnvSecret().GetData()[consumerSecretVar]); got != first.GetSecretAccessKey() {
		t.Fatalf("consumer secret after a second rotation = %q, want its own pair's secret", got)
	}

	if _, err := b.deployConsumer(t, genDb.ScopeWrite, map[string]string{
		consumerSecretVar: ref(testBucketSlug, varref.S3SecretAccessKey),
	}); err != nil {
		t.Fatalf("redeploy the consumer: %v", err)
	}
	b.endKeyGrace(t)
	b.rotate(t)
	var rows int
	if err := b.pool.QueryRow(t.Context(), `SELECT count(*) FROM secrets WHERE resource_id = $1 AND name = $2`,
		b.bucketID, bucketSecretName(b.bucketID, first.GetAccessKeyId())).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatal("the first pair's secret key outlived the last placement that read it")
	}
}

func TestABucketDeploymentCannotBeDeletedOrCanceled(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	deploymentID := *b.bucketPlacement(t).DeploymentID
	deployments := NewDeploymentServer(
		b.pool, b.queries, nil, "", testServiceDefaults(), testClusterSilentAfter, 0, limits.Defaults(), nil,
	)
	ctx := b.as(t, genDb.ScopeWrite)
	if _, err := deployments.DeleteDeployment(ctx, &deploymentv1.DeleteDeploymentRequest{
		DeploymentId: deploymentID.String(),
	}); !errors.Is(err, errBucketDeploy) {
		t.Fatalf("delete the bucket's deployment: %v, want %v", err, errBucketDeploy)
	}
	if _, err := deployments.CancelDeployment(ctx, &deploymentv1.CancelDeploymentRequest{
		DeploymentId: deploymentID.String(),
	}); !errors.Is(err, errBucketDeploy) {
		t.Fatalf("cancel the bucket's deployment: %v, want %v", err, errBucketDeploy)
	}
	if b.bucketPlacement(t).DesiredDeleted {
		t.Fatal("the bucket's placement was removed")
	}
}

func TestABucketNameNeverLandsOnTwoBuckets(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	other, err := b.createBucket(t, "other", &deploymentv1.BucketSpec{Region: testRegion})
	if err != nil {
		t.Fatalf("create a second bucket: %v", err)
	}
	if _, err = b.pool.Exec(t.Context(), `DELETE FROM buckets WHERE resource_id = $1`, other); err != nil {
		t.Fatal(err)
	}
	inserted, err := b.queries.CreateBucket(t.Context(), genDb.CreateBucketParams{
		ResourceID: other, EnvironmentID: b.envID, BucketName: b.name, AccessKeyID: "AKID",
	})
	if err != nil || inserted != 0 {
		t.Fatalf("insert a taken name: %d rows (%v), want none", inserted, err)
	}
}

func TestDeletingABucketQueuesItsTelemetryPurge(t *testing.T) {
	t.Parallel()
	for name, remove := range map[string]func(b *bucketFixture) error{
		"delete the bucket": func(b *bucketFixture) error {
			_, err := b.resources.DeleteResource(b.as(t, genDb.ScopeAdmin), &resourcev1.DeleteResourceRequest{
				ResourceId: b.bucketID.String(),
			})
			return err
		},
		"delete its workspace": func(b *bucketFixture) error {
			workspaces := NewWorkspaceServer(b.pool, b.queries, limits.Defaults(), b.resources.purges)
			_, err := workspaces.DeleteWorkspace(b.as(t, genDb.ScopeAdmin), &workspacev1.DeleteWorkspaceRequest{
				WorkspaceId: b.workspaceID(t).String(), ConfirmDeleteApps: true,
			})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBucketFixture(t)
			b.resources.purges = mustPurgeQueue(b.pool)
			if err := remove(b); err != nil {
				t.Fatalf("delete: %v", err)
			}
			want := purge.Buckets([]string{b.name})[0]
			for _, queued := range queuedPurges(t, b.pool) {
				if reflect.DeepEqual(queued.Args, want) {
					return
				}
			}
			t.Fatalf("queued purges = %+v, want one of %+v", queuedPurges(t, b.pool), want)
		})
	}
}

func TestAPausedClusterStillTakesItsBucketsChanges(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	if _, err := b.pool.Exec(
		t.Context(),
		`UPDATE clusters SET is_active = false WHERE id = $1`,
		b.clusterID,
	); err != nil {
		t.Fatal(err)
	}
	before := b.bucketPlacement(t).DesiredRevision
	b.rotate(t)
	config, err := b.queries.GetResourceEnvironment(t.Context(), genDb.GetResourceEnvironmentParams{
		ResourceID: b.bucketID, EnvironmentID: b.envID,
	})
	if err != nil {
		t.Fatal(err)
	}
	rule := &deploymentv1.BucketExpiryRule{Prefix: "exports/", Days: 3}
	if _, err = b.resources.UpdateResource(b.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Revision: config.Revision,
		BucketExpiryRules: &resourcev1.BucketExpiryRules{Rules: []*deploymentv1.BucketExpiryRule{rule}},
	}); err != nil {
		t.Fatalf("change expiry rules on a paused cluster: %v", err)
	}
	if after := b.bucketPlacement(t).DesiredRevision; after < before+2 {
		t.Fatalf("placement revision %d -> %d, want both changes placed", before, after)
	}
	want := []locoControllerV1.BucketExpiryRule{{Prefix: "exports/", Days: 3}}
	if got := b.placedBucket(t, b.bucketID).ExpiryRules; !slices.Equal(got, want) {
		t.Fatalf("placed expiry rules = %v, want %v", got, want)
	}
}

// deployConsumer deploys the fixture's service with env as a caller holding write on the service,
// read on the workspace and bucketScope on the bucket.
func (b *bucketFixture) deployConsumer(
	t *testing.T, bucketScope genDb.Scope, env map[string]string,
) (*deploymentv1.CreateDeploymentResponse, error) {
	t.Helper()
	seedDeployment(t, b.deployFixture, sameRegionSpec)
	service := imageService()
	service.Env = env
	return deployRequest(t, b.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId:    b.resourceID.String(),
		Regions:       []string{testRegion},
		EnvironmentId: b.envID.String(),
		Spec:          &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}, append(
		b.workspaceReadScopes(t),
		genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: b.bucketID, Scope: bucketScope},
	)...)
}

func TestReadingABucketsSecretKeyNeedsWriteOnTheBucket(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	secretName := bucketSecretName(b.bucketID, b.reveal(t).GetAccessKeyId())
	for name, env := range map[string]map[string]string{
		"output":      {consumerSecretVar: ref(testBucketSlug, varref.S3SecretAccessKey)},
		"secret name": {consumerSecretVar: varref.Ref{Source: varref.Secrets, Key: secretName}.String()},
	} {
		if _, err := b.deployConsumer(t, genDb.ScopeRead, env); !errors.Is(err, errBucketKeysDenied) ||
			!strings.HasSuffix(err.Error(), ": "+testBucketSlug) {
			t.Errorf(
				"%s with read on the bucket: %v, want %v naming %s",
				name,
				err,
				errBucketKeysDenied,
				testBucketSlug,
			)
		}
		if _, err := b.deployConsumer(t, genDb.ScopeWrite, env); err != nil {
			t.Errorf("%s with write on the bucket: %v", name, err)
		}
	}
	if _, err := b.deployConsumer(t, genDb.ScopeRead, map[string]string{
		consumerKeyVar: ref(testBucketSlug, varref.S3AccessKeyID),
	}); err != nil {
		t.Fatalf("the access key id with read on the bucket: %v", err)
	}
}

func TestOnlyABucketsOwnSecretNeedsWriteOnTheBucket(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	secrets := NewSecretServer(b.pool, b.queries, b.provider, testSecretConfig(), limits.Defaults())
	ctx := b.as(t, genDb.ScopeWrite)
	const lookalike = bucketSecretPrefix + "00000000000000000000000000000000_X"
	_, err := secrets.SetSecrets(ctx, &secretv1.SetSecretsRequest{
		EnvironmentId: b.envID.String(), Values: map[string]string{lookalike: plaintextValue},
	})
	if !errors.Is(err, errSecretPrefixReserved) {
		t.Fatalf("set %s: %v, want %v", lookalike, err, errSecretPrefixReserved)
	}
	if _, err = secrets.SetSecrets(ctx, &secretv1.SetSecretsRequest{
		EnvironmentId: b.envID.String(), Values: map[string]string{"MINE": plaintextValue},
	}); err != nil {
		t.Fatal(err)
	}
	// A row people own keeps its owner whatever its name, as one written before the prefix was reserved.
	if _, err = b.pool.Exec(t.Context(), `UPDATE secrets SET name = $1 WHERE environment_id = $2 AND name = 'MINE'`,
		lookalike, b.envID); err != nil {
		t.Fatal(err)
	}
	if _, err = b.deployConsumer(t, genDb.ScopeRead, map[string]string{
		consumerSecretVar: varref.Ref{Source: varref.Secrets, Key: lookalike}.String(),
	}); err != nil {
		t.Fatalf("deploy a reference to a people's secret named like a bucket key: %v", err)
	}
}

func TestABucketReportedReadyIsHealthy(t *testing.T) {
	t.Parallel()
	for name, ready := range map[string]int32{"ready": 1, "not ready": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBucketFixture(t)
			placement := b.bucketPlacement(t)
			b.agent.recordStatus(t.Context(), b.clusterID, 0, &agentv1.PlacementStatus{
				PlacementId: placement.ID.String(), ObservedRevision: placement.DesiredRevision,
				Available: ready == 1, Healthy: ready == 1, Deployed: true,
				ReadyReplicas: ready, DesiredReplicas: 1,
			})
			statuses, err := b.resources.environmentStatuses(t.Context(), []uuid.UUID{b.bucketID})
			if err != nil {
				t.Fatal(err)
			}
			healthy := statuses[b.bucketID][0].GetStatus() == resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY
			if healthy != (ready == 1) {
				t.Fatalf("bucket reported %d of 1 ready = %s, want healthy %v",
					ready, statuses[b.bucketID][0].GetStatus(), ready == 1)
			}
		})
	}
}

func TestAFullOrganizationsBucketPlacementsCarryThePause(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	placement := b.bucketPlacement(t)
	sent := func() *locoControllerV1.BucketSpec {
		t.Helper()
		listed, err := listSyncPlacements(t.Context(), b.queries, placement.ClusterID, []uuid.UUID{placement.ID})
		if err != nil || len(listed) != 1 {
			t.Fatalf("list sync placements: %v, %d placements", err, len(listed))
		}
		var payload locoControllerV1.PlacementPayload
		if err = json.Unmarshal(listed[0].DesiredSpec, &payload); err != nil {
			t.Fatal(err)
		}
		return payload.AppSpec.BucketSpec
	}
	if sent().WritesPaused {
		t.Fatal("a bucket of an organization never counted was sent paused")
	}
	if _, err := b.pool.Exec(t.Context(), `
INSERT INTO org_bucket_storage (org_id, used_bytes, uncounted_buckets, writes_paused)
SELECT w.org_id, 1, 0, true FROM workspaces w WHERE w.id = $1`, b.workspaceID(t)); err != nil {
		t.Fatal(err)
	}
	if got := sent(); !got.WritesPaused || got.BucketName != b.name {
		t.Fatalf("sent %+v, want the bucket paused for its organization", got)
	}
	if stored := b.placedBucket(t, b.bucketID); stored.WritesPaused {
		t.Fatal("the pause was written into the stored placement, which a redeploy would then keep")
	}
}

func TestABucketPlacementThatDoesNotDecodeIsSkippedWhileItsOrganizationIsFull(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	placement := b.bucketPlacement(t)
	if _, err := b.pool.Exec(t.Context(), `
INSERT INTO org_bucket_storage (org_id, used_bytes, uncounted_buckets, writes_paused)
SELECT w.org_id, 1, 0, true FROM workspaces w WHERE w.id = $1`, b.workspaceID(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.pool.Exec(
		t.Context(),
		`UPDATE placements SET desired_spec = '{}' WHERE id = $1`,
		placement.ID,
	); err != nil {
		t.Fatal(err)
	}
	listed, err := listSyncPlacements(t.Context(), b.queries, placement.ClusterID, []uuid.UUID{placement.ID})
	if err != nil || len(listed) != 0 {
		t.Fatalf(
			"list sync placements: %v, %d placements; want the undecodable one skipped without an error",
			err,
			len(listed),
		)
	}
}

// asConsumerWriter is a caller with write on the consumer and bucketScope on the bucket.
func (b *bucketFixture) asConsumerWriter(t *testing.T, bucketScope genDb.Scope) context.Context {
	t.Helper()
	return reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: b.userID,
		Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeResource, EntityID: b.resourceID, Scope: genDb.ScopeWrite},
			{EntityType: genDb.EntityTypeResource, EntityID: b.bucketID, Scope: bucketScope},
		},
		ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
	})
}

func TestScalingAConsumerMovesItToTheBucketsCurrentKeys(t *testing.T) {
	t.Parallel()
	changes := map[string]struct {
		job  bool
		make func(*testing.T, *bucketFixture, context.Context) error
	}{
		"service replicas": {make: func(t *testing.T, b *bucketFixture, ctx context.Context) error {
			t.Helper()
			_, err := b.resources.ScaleResource(ctx, &resourcev1.ScaleResourceRequest{
				ResourceId: b.resourceID.String(), EnvironmentId: b.envID.String(), Replicas: new(int32(2)),
			})
			return err
		}},
		"service region size": {make: func(t *testing.T, b *bucketFixture, ctx context.Context) error {
			t.Helper()
			targets, revision := regionTargets(t, b.deployFixture)
			targets[testRegion].Cpu = biggerCPU
			_, err := b.resources.UpdateResource(ctx, &resourcev1.UpdateResourceRequest{
				ResourceId: b.resourceID.String(), EnvironmentId: b.envID.String(), Revision: revision,
				Regions: &resourcev1.RegionTargets{Targets: targets},
			})
			return err
		}},
		"job memory": {job: true, make: func(t *testing.T, b *bucketFixture, ctx context.Context) error {
			t.Helper()
			_, err := b.resources.ScaleResource(ctx, &resourcev1.ScaleResourceRequest{
				ResourceId: b.resourceID.String(), EnvironmentId: b.envID.String(), Memory: new("512Mi"),
			})
			return err
		}},
		"job schedule": {job: true, make: func(t *testing.T, b *bucketFixture, ctx context.Context) error {
			t.Helper()
			job := &jobFixture{deployFixture: b.deployFixture, ctx: ctx}
			spec, revision := job.settings(t)
			spec.Schedule = testNightlySchedule
			_, err := b.resources.UpdateResource(ctx, &resourcev1.UpdateResourceRequest{
				ResourceId: b.resourceID.String(), EnvironmentId: b.envID.String(), Revision: revision, Job: spec,
			})
			return err
		}},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBucketFixture(t)
			env := map[string]string{
				consumerKeyVar:    ref(testBucketSlug, varref.S3AccessKeyID),
				consumerSecretVar: ref(testBucketSlug, varref.S3SecretAccessKey),
			}
			if change.job {
				b.deployJobConsumer(t, env)
			} else if _, err := b.deployConsumer(t, genDb.ScopeWrite, env); err != nil {
				t.Fatalf("deploy a consumer: %v", err)
			}
			b.finishRollouts(t)
			b.rotate(t)

			err := change.make(t, b, b.asConsumerWriter(t, genDb.ScopeRead))
			if !errors.Is(err, errBucketKeysDenied) {
				t.Fatalf("change without write on the bucket = %v, want %v", err, errBucketKeysDenied)
			}
			if err = change.make(t, b, b.asConsumerWriter(t, genDb.ScopeWrite)); err != nil {
				t.Fatal(err)
			}
			current := b.reveal(t)
			got, err := b.queries.GetDeploymentByID(t.Context(), b.liveDeployment(t))
			if err != nil {
				t.Fatal(err)
			}
			wantSecret := secretRef(bucketSecretName(b.bucketID, current.GetAccessKeyId()))
			if got.PlainEnv[consumerKeyVar] != current.GetAccessKeyId() ||
				got.SecretEnv[consumerSecretVar] != wantSecret {
				t.Fatalf("consumer runs with %v and %v, want the pair of %s",
					got.PlainEnv, got.SecretEnv, current.GetAccessKeyId())
			}
		})
	}
}

func TestScalingNeedsWriteOnlyOnBucketsWhoseKeysChanged(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	if _, err := b.createBucket(t, "archive", &deploymentv1.BucketSpec{Region: testRegion}); err != nil {
		t.Fatalf("create a second bucket: %v", err)
	}
	seedDeployment(t, b.deployFixture, sameRegionSpec)
	service := imageService()
	service.Env = map[string]string{
		consumerSecretVar: ref(testBucketSlug, varref.S3SecretAccessKey),
		"ARCHIVE_SECRET":  ref("archive", varref.S3SecretAccessKey),
	}
	if _, err := deployRequest(t, b.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: b.resourceID.String(), EnvironmentId: b.envID.String(), Regions: []string{testRegion},
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}, append(b.workspaceReadScopes(t),
		genDb.EntityScope{EntityType: genDb.EntityTypeWorkspace, EntityID: b.workspaceID(t), Scope: genDb.ScopeWrite},
	)...); err != nil {
		t.Fatalf("deploy a consumer: %v", err)
	}
	b.finishRollouts(t)
	b.rotate(t)
	if _, err := b.resources.ScaleResource(b.asConsumerWriter(t, genDb.ScopeWrite), &resourcev1.ScaleResourceRequest{
		ResourceId: b.resourceID.String(), EnvironmentId: b.envID.String(), Replicas: new(int32(2)),
	}); err != nil {
		t.Fatalf("scale with write on the rotated bucket only: %v", err)
	}
}

// deployJobConsumer points the fixture at a job deployed with env.
func (b *bucketFixture) deployJobConsumer(t *testing.T, env map[string]string) {
	t.Helper()
	b.markClustersHealthy(t)
	created, err := b.resources.CreateResource(b.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
		WorkspaceId: b.workspaceID(t).String(), Name: "nightly", Type: resourcev1.ResourceType_RESOURCE_TYPE_JOB,
		EnvironmentId: b.envID.String(),
		Spec:          &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Job{Job: testJobSpec()}},
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	b.resourceID = uuid.MustParse(created.GetResourceId())
	job := &jobFixture{deployFixture: b.deployFixture, workspaceScopes: []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: b.workspaceID(t), Scope: genDb.ScopeRead},
		{EntityType: genDb.EntityTypeWorkspace, EntityID: b.workspaceID(t), Scope: genDb.ScopeWrite},
	}}
	job.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage}, Env: env,
	})
}
