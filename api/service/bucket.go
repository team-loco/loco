package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// bucketKeyGrace is how long a bucket's previous keys keep working after a rotation.
const bucketKeyGrace = 24 * time.Hour

var (
	errNotBucket     = rpcerr.NewCoded(connect.CodeFailedPrecondition, "the resource is not a bucket")
	errBucketMissing = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the bucket does not exist in this environment",
	)
	errBucketUnplaced = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the bucket has no cluster in this environment",
	)
	errBucketNoAppDomain = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region's cluster serves no app domain for the bucket's endpoint",
	)
	errBucketDomain = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"Loco assigns a bucket's endpoint; a bucket takes no other domain",
	)
	errBucketDeploy = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a bucket has no deploys: Loco places it when it is created or changed",
	)
	errBucketSecretTaken = errors.New("a secret people set holds the bucket's key name")
)

// BucketConfig is what the API creates buckets with and reaches their objects through.
type BucketConfig struct {
	// VolumeSize is the Kubernetes quantity a new bucket's volume holds.
	VolumeSize string
	// LinkTTL is how long a link GetBucketObjectURL returns works.
	LinkTTL time.Duration
	// HTTPClient carries the API's requests to buckets' S3 endpoints.
	HTTPClient *http.Client
	// Provider unwraps the environment keys that seal buckets' secret keys.
	Provider secretkeys.Provider
}

// bucketPlacer creates buckets and places them, for the RPCs and loco.yaml apply alike.
type bucketPlacer struct {
	queries            genDb.Querier
	provider           secretkeys.Provider
	defaults           servicedefaults.Defaults
	clusterSilentAfter time.Duration
	counts             *configv1.CountLimits
	// volumeSize is the volume a new bucket gets.
	volumeSize string
}

// bucketName is the S3 name of the bucket a slug names: a slug is already lowercase letters,
// digits and hyphens, at most 63 long, so only a name shorter than S3's 3 characters changes.
func bucketName(slug string) string {
	if len(slug) < 3 {
		return slug + "-s3"
	}
	return slug
}

// bucketHostLabel is the DNS label of a bucket's endpoint under its cluster's app domain: its
// name with a random suffix, so two workspaces' buckets of one name get different hosts.
func bucketHostLabel(name string) string {
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	tag := "-" + hex.EncodeToString(suffix)
	if len(name) > 63-len(tag) {
		name = strings.TrimRight(name[:63-len(tag)], "-")
	}
	return name + tag
}

// bucketSecretName is the secrets row that holds the secret key paired with accessKeyID, so a
// deployment that resolved an access key id keeps reading that pair's secret key.
func bucketSecretName(resourceID uuid.UUID, accessKeyID string) string {
	return "LOCO_BUCKET_" + hex.EncodeToString(resourceID[:]) + "_" + accessKeyID
}

// newBucketKeys returns a new access key id of 20 characters and a secret key of 40.
func newBucketKeys() (string, []byte) {
	return rand.Text()[:20], []byte((rand.Text() + rand.Text())[:40])
}

// bucketSecretEnv is the env Secret of a bucket's placement: its keys, and its previous keys
// while they still work.
func bucketSecretEnv(resourceID uuid.UUID, bucket genDb.Bucket, now time.Time) map[string]string {
	env := map[string]string{
		locoControllerV1.BucketAccessKeyID:     bucket.AccessKeyID,
		locoControllerV1.BucketSecretAccessKey: secretRef(bucketSecretName(resourceID, bucket.AccessKeyID)),
	}
	if bucket.PreviousExpiresAt != nil && bucket.PreviousExpiresAt.After(now) {
		env[locoControllerV1.BucketPreviousAccessKeyID] = *bucket.PreviousAccessKeyID
		env[locoControllerV1.BucketPreviousSecretAccessKey] = secretRef(
			bucketSecretName(resourceID, *bucket.PreviousAccessKeyID),
		)
		env[locoControllerV1.BucketPreviousKeysExpireAt] = bucket.PreviousExpiresAt.UTC().Format(time.RFC3339)
	}
	return env
}

func secretRef(name string) string {
	return varref.Ref{Source: varref.Secrets, Key: name}.String()
}

func bucketExpiryRules(rules []*deploymentv1.BucketExpiryRule) []locoControllerV1.BucketExpiryRule {
	converted := make([]locoControllerV1.BucketExpiryRule, 0, len(rules))
	for _, rule := range rules {
		converted = append(converted, locoControllerV1.BucketExpiryRule{Prefix: rule.GetPrefix(), Days: rule.GetDays()})
	}
	return converted
}

// bucketKeys is an environment's data key, unwrapped before a transaction writes a bucket's keys.
type bucketKeys struct {
	env genDb.Environment
	key genDb.EnvironmentKey
	dek []byte
}

func (p *bucketPlacer) bucketKeys(ctx context.Context, env genDb.Environment) (bucketKeys, error) {
	key, dek, err := environmentDEK(ctx, p.queries, p.provider, env.ID)
	if err != nil {
		return bucketKeys{}, err
	}
	return bucketKeys{env: env, key: key, dek: dek}, nil
}

func (k bucketKeys) zero() {
	secretkeys.Zero(k.dek)
}

// lock holds the environment's key row for the transaction, so a rewrap waits for the keys it
// writes, and fails when a rewrap replaced the key since it was read.
func (k bucketKeys) lock(ctx context.Context, qtx *genDb.Queries) error {
	locked, err := qtx.LockEnvironmentKey(ctx, k.env.ID)
	if err != nil {
		return fmt.Errorf("lock environment key: %w", err)
	}
	if !bytes.Equal(locked.WrappedDek, k.key.WrappedDek) {
		return rpcerr.New(connect.CodeAborted, ErrSecretKeyChanging)
	}
	return nil
}

// store seals value under the environment's data key as the bucket's secrets row name.
func (k bucketKeys) store(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID uuid.UUID,
	name string,
	value []byte,
	auditID uuid.UUID,
) error {
	existing, err := qtx.ListSecretCiphertexts(ctx, genDb.ListSecretCiphertextsParams{
		EnvironmentID: k.env.ID, Names: []string{name},
	})
	if err != nil {
		return fmt.Errorf("read bucket key %s: %w", name, err)
	}
	version := int32(1)
	if len(existing) > 0 {
		version = existing[0].Version + 1
	}
	nonce, ciphertext, err := secretkeys.Seal(k.dek, value, secretTarget{env: k.env}.aad(name, version))
	if err != nil {
		return fmt.Errorf("seal bucket key: %w", err)
	}
	stored, err := qtx.UpsertBucketSecret(ctx, genDb.UpsertBucketSecretParams{
		EnvironmentID: k.env.ID, ResourceID: &resourceID, Name: name, Version: version, Nonce: nonce,
		Ciphertext: ciphertext, FormatVersion: secretFormatVersion, AuditID: auditID,
	})
	if err != nil {
		return fmt.Errorf("store bucket key: %w", err)
	}
	if stored == 0 {
		return fmt.Errorf("%w: %s", errBucketSecretTaken, name)
	}
	return nil
}

// open decrypts the bucket's secrets row name.
func (k bucketKeys) open(ctx context.Context, q genDb.Querier, name string) ([]byte, error) {
	rows, err := q.ListSecretCiphertexts(ctx, genDb.ListSecretCiphertextsParams{
		EnvironmentID: k.env.ID, Names: []string{name},
	})
	if err != nil {
		return nil, fmt.Errorf("read bucket key: %w", err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: %s", errSecretMissing, name)
	}
	return openSecret(k.dek, secretTarget{env: k.env}, rows[0])
}

// createBucket makes a new bucket's keys, its endpoint under its region's cluster and its
// placement there, inside the transaction that creates the resource.
func (p *bucketPlacer) createBucket(
	ctx context.Context,
	qtx *genDb.Queries,
	keys bucketKeys,
	resource genDb.Resource,
	spec *deploymentv1.BucketSpec,
	auditID uuid.UUID,
) error {
	clusters, err := eligibleClusters(ctx, qtx, p.clusterSilentAfter, p.defaults.TargetPlatform)
	if err != nil {
		return err
	}
	cluster, found := clusterForRegion(clusters, spec.GetRegion())
	if !found {
		return errNoActiveCluster.Detail("%s", spec.GetRegion())
	}
	if len(cluster.Domains) == 0 {
		return errBucketNoAppDomain.Detail("%s", spec.GetRegion())
	}
	name := bucketName(resource.Slug)
	label, appDomain := bucketHostLabel(name), cluster.Domains[0]
	_, err = qtx.CreateResourceDomain(ctx, genDb.CreateResourceDomainParams{
		ResourceID: resource.ID, EnvironmentID: keys.env.ID, Domain: label + "." + appDomain,
		DomainSource: genDb.DomainSourceApp, SubdomainLabel: &label, AppDomain: &appDomain,
	})
	if err != nil {
		return fmt.Errorf("insert bucket domain: %w", err)
	}
	if err = keys.lock(ctx, qtx); err != nil {
		return err
	}
	accessKeyID, secret := newBucketKeys()
	defer secretkeys.Zero(secret)
	if err = keys.store(
		ctx,
		qtx,
		resource.ID,
		bucketSecretName(resource.ID, accessKeyID),
		secret,
		auditID,
	); err != nil {
		return err
	}
	if err = qtx.CreateBucket(ctx, genDb.CreateBucketParams{
		ResourceID: resource.ID, EnvironmentID: keys.env.ID, BucketName: name,
		VolumeSize: p.volumeSize, AccessKeyID: accessKeyID,
	}); err != nil {
		return fmt.Errorf("insert bucket: %w", err)
	}
	return p.placeBucket(
		ctx,
		qtx,
		resource,
		keys.env.ID,
		placementTarget{region: cluster.Region, clusterID: cluster.ID},
	)
}

// placeBucket records a deployment of the bucket's configuration in the environment and places
// it on target, so its cluster applies the current expiry rules and keys.
func (p *bucketPlacer) placeBucket(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	target placementTarget,
) error {
	config, err := resourceEnvironment(ctx, qtx, resource.ID, environmentID)
	if err != nil {
		return err
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, resource.Type)
	if err != nil {
		return fmt.Errorf("decode bucket configuration: %w", err)
	}
	render, err := newPlacementRenderer(ctx, qtx, resource, environmentID, p.defaults)
	if err != nil {
		return err
	}
	_, counts, err := workspaceLimits(ctx, qtx, p.counts, resource.WorkspaceID)
	if err != nil {
		return err
	}
	requested := uuid.Must(uuid.NewV7())
	deploymentID, err := createDeployment(ctx, qtx, &counts, newDeployment{
		params: genDb.CreateDeploymentParams{
			ResourceID: resource.ID, EnvironmentID: environmentID, RequestedByAuditID: requested,
			Trigger: genDb.DeploymentTriggerDeploy,
		},
		bucket:         spec.GetBucket(),
		bucketPlatform: string(p.defaults.TargetPlatform),
		resolved: varref.Resolved{
			Plain: map[string]string{}, Secret: bucketSecretEnv(resource.ID, render.bucket, time.Now()),
		},
		targets: []placementTarget{target},
		render:  render.payload,
	})
	if err != nil {
		return err
	}
	return recordDeploymentCreated(
		ctx, qtx, requested, resource, environmentID, deploymentID, []string{target.region},
		genDb.DeploymentTriggerDeploy,
	)
}

// replaceBucket places a bucket again on the cluster that holds its volume.
func (p *bucketPlacer) replaceBucket(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
) error {
	placements, err := qtx.ListResourceEnvironmentPlacements(ctx, genDb.ListResourceEnvironmentPlacementsParams{
		ResourceID: resource.ID, EnvironmentID: environmentID,
	})
	if err != nil {
		return fmt.Errorf("list bucket placements: %w", err)
	}
	if len(placements) == 0 {
		return errBucketUnplaced
	}
	target := placementTarget{region: placements[0].Region, clusterID: placements[0].ClusterID}
	return p.placeBucket(ctx, qtx, resource, environmentID, target)
}

// updateBucketRules checks an UpdateResource of a bucket's expiry rules against the
// environment's revision and applies it.
func (s *ResourceServer) updateBucketRules(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
) (map[string]audit.Change, error) {
	if resource.Type != genDb.ResourceTypeBucket {
		return nil, errNotBucket
	}
	config, err := resourceEnvironment(ctx, qtx, resource.ID, environmentID)
	if err != nil {
		return nil, err
	}
	if config.Revision != req.GetRevision() {
		return nil, errResourceRevisionMoved
	}
	return s.placer.setBucketExpiryRules(ctx, qtx, resource, environmentID, req.GetBucketExpiryRules().GetRules())
}

// setBucketExpiryRules replaces a bucket's expiry rules in the environment and places it again
// on the cluster that holds its volume.
func (p *bucketPlacer) setBucketExpiryRules(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	rules []*deploymentv1.BucketExpiryRule,
) (map[string]audit.Change, error) {
	config, err := resourceEnvironment(ctx, qtx, resource.ID, environmentID)
	if err != nil {
		return nil, err
	}
	stored, err := converter.DeserializeResourceSpec(config.Spec, resource.Type)
	if err != nil {
		return nil, fmt.Errorf("decode bucket configuration: %w", err)
	}
	bucket := stored.GetBucket()
	before := bucket.GetExpiryRules()
	bucket.ExpiryRules = rules
	specJSON, err := deploymentSpecJSON(bucket)
	if err != nil {
		return nil, err
	}
	if _, err = qtx.UpsertResourceEnvironment(ctx, genDb.UpsertResourceEnvironmentParams{
		ResourceID: resource.ID, EnvironmentID: environmentID, WorkspaceID: resource.WorkspaceID,
		Spec: specJSON, SpecVersion: specVersion,
	}); err != nil {
		return nil, fmt.Errorf("store bucket configuration: %w", err)
	}
	if err = p.replaceBucket(ctx, qtx, resource, environmentID); err != nil {
		return nil, err
	}
	return map[string]audit.Change{fieldExpiryRules: {Before: before, After: bucket.GetExpiryRules()}}, nil
}

// fieldExpiryRules names a change of a bucket's expiry rules in resource.updated.
const fieldExpiryRules = "bucket.expiryRules"

// RotateBucketKeys gives a bucket new application keys in one environment; the previous keys
// keep working for bucketKeyGrace.
func (s *ResourceServer) RotateBucketKeys(
	ctx context.Context,
	req *resourcev1.RotateBucketKeysRequest,
) (*resourcev1.RotateBucketKeysResponse, error) {
	target, err := s.bucketTarget(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.RotateBucketKeys)
	if err != nil {
		return nil, err
	}
	keys, err := s.placer.bucketKeys(ctx, target.env)
	if err != nil {
		return nil, err
	}
	defer keys.zero()
	accessKeyID, secret := newBucketKeys()
	defer secretkeys.Zero(secret)
	resource, env := target.resource, target.env
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if _, lockErr := lockEnvironment(ctx, qtx, env.ID); lockErr != nil {
			return lockErr
		}
		if lockErr := lockResource(ctx, qtx, resource.ID); lockErr != nil {
			return lockErr
		}
		if lockErr := keys.lock(ctx, qtx); lockErr != nil {
			return lockErr
		}
		actionID := uuid.Must(uuid.NewV7())
		newName := bucketSecretName(resource.ID, accessKeyID)
		if storeErr := keys.store(ctx, qtx, resource.ID, newName, secret, actionID); storeErr != nil {
			return storeErr
		}
		expires := time.Now().Add(bucketKeyGrace)
		rotated, rotateErr := qtx.RotateBucketKeys(ctx, genDb.RotateBucketKeysParams{
			ResourceID: resource.ID, EnvironmentID: env.ID, AccessKeyID: accessKeyID, PreviousExpiresAt: &expires,
		})
		if rotateErr != nil {
			return fmt.Errorf("rotate bucket keys: %w", rotateErr)
		}
		if deleteErr := qtx.DeleteBucketSecretsExcept(ctx, genDb.DeleteBucketSecretsExceptParams{
			EnvironmentID: env.ID, ResourceID: &resource.ID,
			Keep: []string{newName, bucketSecretName(resource.ID, *rotated.PreviousAccessKeyID)},
		}); deleteErr != nil {
			return fmt.Errorf("delete dropped bucket keys: %w", deleteErr)
		}
		if placeErr := s.placer.replaceBucket(ctx, qtx, resource, env.ID); placeErr != nil {
			return placeErr
		}
		if bumpErr := bumpEnvironmentRevision(ctx, qtx, env.ID); bumpErr != nil {
			return bumpErr
		}
		return audit.Record(ctx, qtx, audit.Action{
			ID:            actionID,
			Name:          audit.ResourceKeysRotated,
			EnvironmentID: new(env.ID),
			ResourceID:    new(resource.ID),
			Target:        audit.Target{Type: events.SubjectResource, ID: new(resource.ID), Name: resource.Name},
		})
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.RotateBucketKeysResponse{}, nil
}

// RevealBucketKeys returns a bucket's current application keys in one environment.
func (s *ResourceServer) RevealBucketKeys(
	ctx context.Context,
	req *resourcev1.RevealBucketKeysRequest,
) (*resourcev1.RevealBucketKeysResponse, error) {
	target, err := s.bucketTarget(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.RevealBucketKeys)
	if err != nil {
		return nil, err
	}
	credentials, err := s.bucketCredentials(ctx, target)
	if err != nil {
		return nil, err
	}
	err = audit.Record(ctx, s.queries, audit.Action{
		Name:          audit.ResourceKeysRevealed,
		EnvironmentID: new(target.env.ID),
		ResourceID:    new(target.resource.ID),
		Target: audit.Target{
			Type: events.SubjectResource,
			ID:   new(target.resource.ID),
			Name: target.resource.Name,
		},
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.RevealBucketKeysResponse{
		AccessKeyId: credentials.accessKeyID, SecretAccessKey: credentials.secretAccessKey,
	}, nil
}

// bucketTarget is one bucket in one environment that a bucket RPC addresses.
type bucketTarget struct {
	resource genDb.Resource
	env      genDb.Environment
	bucket   genDb.Bucket
}

// bucketTarget authorizes action on the bucket and reads it in the environment.
func (s *ResourceServer) bucketTarget(
	ctx context.Context,
	rawResourceID, rawEnvironmentID string,
	action actions.Action,
) (bucketTarget, error) {
	resourceID, err := parseID("resource_id", rawResourceID)
	if err != nil {
		return bucketTarget{}, err
	}
	environmentID, err := parseID("environment_id", rawEnvironmentID)
	if err != nil {
		return bucketTarget{}, err
	}
	if err = authorize(ctx, s.authz, action, resourceID); err != nil {
		return bucketTarget{}, err
	}
	resource, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return bucketTarget{}, ErrResourceNotFound
	}
	if err != nil {
		return bucketTarget{}, fmt.Errorf("get resource: %w", err)
	}
	if resource.Type != genDb.ResourceTypeBucket {
		return bucketTarget{}, errNotBucket
	}
	env, err := s.queries.GetEnvironmentByID(ctx, environmentID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && env.WorkspaceID != resource.WorkspaceID) {
		return bucketTarget{}, ErrEnvironmentNotFound
	}
	if err != nil {
		return bucketTarget{}, fmt.Errorf("get environment: %w", err)
	}
	bucket, err := s.queries.GetBucket(ctx, genDb.GetBucketParams{ResourceID: resourceID, EnvironmentID: env.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return bucketTarget{}, errBucketMissing
	}
	if err != nil {
		return bucketTarget{}, fmt.Errorf("get bucket: %w", err)
	}
	return bucketTarget{resource: resource, env: env, bucket: bucket}, nil
}

// bucketCredentials is a bucket's current key pair.
type bucketCredentials struct {
	accessKeyID     string
	secretAccessKey string
}

func (s *ResourceServer) bucketCredentials(ctx context.Context, target bucketTarget) (bucketCredentials, error) {
	keys, err := s.placer.bucketKeys(ctx, target.env)
	if err != nil {
		return bucketCredentials{}, err
	}
	defer keys.zero()
	secret, err := keys.open(ctx, s.queries, bucketSecretName(target.resource.ID, target.bucket.AccessKeyID))
	if err != nil {
		return bucketCredentials{}, err
	}
	defer secretkeys.Zero(secret)
	return bucketCredentials{accessKeyID: target.bucket.AccessKeyID, secretAccessKey: string(secret)}, nil
}
