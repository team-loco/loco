package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/bucketaddress"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/api/purge"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// bucketKeyGrace is how long a bucket's previous keys keep working after a rotation.
const bucketKeyGrace = 24 * time.Hour

var (
	errNotBucket     = rpcerr.NewCoded(connect.CodeFailedPrecondition, "the resource is not a bucket")
	errBucketMissing = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the bucket does not exist in this environment",
	)
	errStorageUnplaced = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"no cluster holds the resource in this environment",
	)
	errBucketDomain = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"Loco assigns a bucket's endpoint; a bucket takes no other domain",
	)
	errBucketDeploy = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a bucket has no deploys: Loco places it when it is created or changed",
	)
	errBucketKeysInGrace = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the keys the last rotation replaced still work",
	)
	errBucketSecretTaken = errors.New("a secret people set holds the bucket's key name")
	errBucketNameTaken   = rpcerr.NewCoded(
		connect.CodeAborted,
		"every bucket name tried is taken; try again",
	)
)

// bucketNameAttempts is how many random names createBucket tries before giving up.
const bucketNameAttempts = 3

// BucketConfig is what the API creates buckets with and reaches their objects through.
type BucketConfig struct {
	// LinkTTL is how long a link GetBucketObjectURL returns works when the request sets no lifetime.
	LinkTTL time.Duration
	// HTTPClient carries the API's requests to buckets' S3 endpoints.
	HTTPClient *http.Client
	// Provider unwraps the environment keys that seal buckets' secret keys.
	Provider secretkeys.Provider
}

// StoragePlacer creates buckets and volumes and places them, for the RPCs and loco.yaml apply alike.
type StoragePlacer struct {
	queries            genDb.Querier
	defaults           servicedefaults.Defaults
	clusterSilentAfter time.Duration
	counts             *configv1.CountLimits
	config             BucketConfig
}

// NewStoragePlacer returns the placer the resource and plan servers create and change buckets
// and volumes with.
func NewStoragePlacer(
	queries genDb.Querier,
	defaults servicedefaults.Defaults,
	clusterSilentAfter time.Duration,
	counts *configv1.CountLimits,
	config BucketConfig,
) *StoragePlacer {
	return &StoragePlacer{
		queries: queries, defaults: defaults, clusterSilentAfter: clusterSilentAfter, counts: counts, config: config,
	}
}

// reservedBucketPrefixes are the name prefixes S3 keeps for itself. Its reserved suffixes
// (-s3alias, --ol-s3, --x-s3) end in letters and a generated name ends in hex digits, and a slug
// starts with a letter and holds no dots, so no name looks like an IP address.
var reservedBucketPrefixes = []string{"xn--", "sthree-", "amzn-s3-demo-"}

// newBucketName is a bucket's S3 name: its slug, which is already lowercase letters, digits and
// hyphens, with a random suffix, as every workspace's buckets share their cluster's store. A slug
// with a reserved prefix gets "b-" in front.
func newBucketName(slug string) string {
	if slices.ContainsFunc(
		reservedBucketPrefixes,
		func(prefix string) bool { return strings.HasPrefix(slug, prefix) },
	) {
		slug = "b-" + slug
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	tag := "-" + hex.EncodeToString(suffix)
	if len(slug) > 63-len(tag) {
		slug = strings.TrimRight(slug[:63-len(tag)], "-")
	}
	return slug + tag
}

// bucketSecretPrefix starts the name of every secrets row that holds a bucket's secret key.
const bucketSecretPrefix = locofile.BucketSecretPrefix

// bucketSecretName is the secrets row that holds the secret key paired with accessKeyID, so a
// deployment that resolved an access key id keeps reading that pair's secret key.
func bucketSecretName(resourceID uuid.UUID, accessKeyID string) string {
	return bucketSecretPrefix + hex.EncodeToString(resourceID[:]) + "_" + accessKeyID
}

// parseBucketSecretName returns the bucket and access key ID in a name bucketSecretName made.
func parseBucketSecretName(name string) (uuid.UUID, string, bool) {
	rest, isBucket := strings.CutPrefix(name, bucketSecretPrefix)
	id, accessKeyID, found := strings.Cut(rest, "_")
	if !isBucket || !found {
		return uuid.Nil, "", false
	}
	bucketID, err := uuid.Parse(id)
	return bucketID, accessKeyID, err == nil
}

var errBucketKeysDenied = rpcerr.NewCoded(
	connect.CodePermissionDenied,
	"reading a bucket's secret key needs write on the bucket",
)

// authorizeBucketKeys refuses variables that read a bucket's secret key in the environment, through
// the bucket's output or the secret's name, unless the caller may reveal that bucket's keys. A secrets
// row a bucket owns names its bucket.
func authorizeBucketKeys(
	ctx context.Context, q genDb.Querier, environmentID uuid.UUID, secretEnv map[string]string,
) error {
	names := varref.SecretNames(secretEnv)
	if len(names) == 0 {
		return nil
	}
	rows, err := q.ListSecretCiphertexts(
		ctx,
		genDb.ListSecretCiphertextsParams{EnvironmentID: environmentID, Names: names},
	)
	if err != nil {
		return fmt.Errorf("read secret owners: %w", err)
	}
	authorizer := authz.New(q)
	for _, row := range rows {
		if row.ResourceID == nil {
			continue
		}
		err = authorize(ctx, authorizer, actions.RevealBucketKeys, *row.ResourceID)
		if err == nil {
			continue
		}
		if !accessDenied(err) {
			return err
		}
		bucket, getErr := q.GetResourceByID(ctx, *row.ResourceID)
		if getErr != nil {
			return fmt.Errorf("get bucket: %w", getErr)
		}
		return errBucketKeysDenied.Detail("%s", bucket.Slug)
	}
	return nil
}

// withCurrentBucketKeys returns resolved with every bucket key pair in it replaced by the pair its
// bucket has in the environment. Each pair that changes needs the access a deploy that reads it needs.
func withCurrentBucketKeys(
	ctx context.Context, q genDb.Querier, environmentID uuid.UUID, resolved varref.Resolved,
) (varref.Resolved, error) {
	var replacements []string
	moved := map[string]string{}
	for _, name := range varref.SecretNames(resolved.Secret) {
		bucketID, accessKeyID, ok := parseBucketSecretName(name)
		if !ok {
			continue
		}
		bucket, err := q.GetBucket(ctx, genDb.GetBucketParams{ResourceID: bucketID, EnvironmentID: environmentID})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return varref.Resolved{}, fmt.Errorf("get bucket: %w", err)
		}
		if bucket.AccessKeyID != accessKeyID {
			replacements = append(replacements, accessKeyID, bucket.AccessKeyID)
			moved[name] = secretRef(bucketSecretName(bucketID, bucket.AccessKeyID))
		}
	}
	if len(replacements) == 0 {
		return resolved, nil
	}
	if err := authorizeBucketKeys(ctx, q, environmentID, moved); err != nil {
		return varref.Resolved{}, err
	}
	// A pair's secret name ends in its access key ID, so replacing the ID moves both halves.
	replacer := strings.NewReplacer(replacements...)
	current := varref.Resolved{
		Plain: make(map[string]string, len(resolved.Plain)), Secret: make(map[string]string, len(resolved.Secret)),
	}
	for key, value := range resolved.Plain {
		current.Plain[key] = replacer.Replace(value)
	}
	for key, value := range resolved.Secret {
		current.Secret[key] = replacer.Replace(value)
	}
	return current, nil
}

// newBucketKeys returns a new access key id of 20 characters and a secret key of 40.
func newBucketKeys() (string, []byte) {
	return rand.Text()[:20], []byte((rand.Text() + rand.Text())[:configplan.BucketSecretKeyBytes])
}

// bucketSecretEnv is the env Secret of a bucket's placement: its keys, and its previous keys
// while they still work.
func bucketSecretEnv(resourceID uuid.UUID, bucket genDb.Bucket, now time.Time) map[string]string {
	env := map[string]string{
		locoControllerV1.BucketAccessKeyID:     bucket.AccessKeyID,
		locoControllerV1.BucketSecretAccessKey: secretRef(bucketSecretName(resourceID, bucket.AccessKeyID)),
	}
	if previous, ok := workingPreviousKeys(bucket, now); ok {
		env[locoControllerV1.BucketPreviousAccessKeyID] = previous.accessKeyID
		env[locoControllerV1.BucketPreviousSecretAccessKey] = secretRef(
			bucketSecretName(resourceID, previous.accessKeyID),
		)
		env[locoControllerV1.BucketPreviousKeysExpireAt] = previous.expiresAt.UTC().Format(time.RFC3339)
	}
	return env
}

// previousBucketKeys is the key pair a bucket's last rotation replaced.
type previousBucketKeys struct {
	accessKeyID string
	expiresAt   time.Time
}

// workingPreviousKeys returns the bucket's previous pair while it still works at now.
func workingPreviousKeys(bucket genDb.Bucket, now time.Time) (previousBucketKeys, bool) {
	if bucket.PreviousAccessKeyID == nil || bucket.PreviousExpiresAt == nil || !bucket.PreviousExpiresAt.After(now) {
		return previousBucketKeys{}, false
	}
	return previousBucketKeys{accessKeyID: *bucket.PreviousAccessKeyID, expiresAt: *bucket.PreviousExpiresAt}, true
}

func bucketCORSRules(rules []*deploymentv1.BucketCorsRule) []locoControllerV1.BucketCORSRule {
	converted := make([]locoControllerV1.BucketCORSRule, 0, len(rules))
	for _, rule := range rules {
		converted = append(converted, locoControllerV1.BucketCORSRule{
			Origins:        rule.GetOrigins(),
			Methods:        rule.GetMethods(),
			RequestHeaders: rule.GetRequestHeaders(),
			ExposedHeaders: rule.GetExposedHeaders(),
			MaxAgeSeconds:  rule.GetMaxAgeSeconds(),
		})
	}
	return converted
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

func (p *StoragePlacer) bucketKeys(ctx context.Context, env genDb.Environment) (bucketKeys, error) {
	key, dek, err := environmentDEK(ctx, p.queries, p.config.Provider, env.ID)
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
func (p *StoragePlacer) createBucket(
	ctx context.Context,
	qtx *genDb.Queries,
	keys bucketKeys,
	resource genDb.Resource,
	spec *deploymentv1.BucketSpec,
	auditID uuid.UUID,
) (uuid.UUID, error) {
	clusters, err := eligibleClusters(ctx, qtx, p.clusterSilentAfter, p.defaults.TargetPlatform)
	if err != nil {
		return uuid.Nil, err
	}
	cluster, found := clusterForRegion(clusters, spec.GetRegion())
	if !found {
		return uuid.Nil, errNoActiveCluster.Detail("%s", spec.GetRegion())
	}
	if !cluster.ObjectStore {
		return uuid.Nil, configplan.ErrBucketNoObjectStore.Detail("%s", spec.GetRegion())
	}
	if len(cluster.Domains) == 0 {
		return uuid.Nil, configplan.ErrBucketNoAppDomain.Detail("%s", spec.GetRegion())
	}
	if len(validation.IsDNS1123Label(cluster.Region)) > 0 {
		return uuid.Nil, configplan.ErrBucketRegionNotDNS.Detail("%s", cluster.Region)
	}
	if err = keys.lock(ctx, qtx); err != nil {
		return uuid.Nil, err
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
		return uuid.Nil, err
	}
	name, err := insertBucket(ctx, qtx, genDb.CreateBucketParams{
		ResourceID: resource.ID, EnvironmentID: keys.env.ID, AccessKeyID: accessKeyID,
	}, resource.Slug)
	if err != nil {
		return uuid.Nil, err
	}
	appDomain := cluster.Domains[0]
	domain := name + "." + bucketaddress.RegionHost(cluster.Region, appDomain)
	label := strings.TrimSuffix(domain, "."+appDomain)
	_, err = qtx.CreateResourceDomain(ctx, genDb.CreateResourceDomainParams{
		ResourceID: resource.ID, EnvironmentID: keys.env.ID, Domain: domain,
		DomainSource: genDb.DomainSourceApp, SubdomainLabel: &label, AppDomain: &appDomain,
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("insert bucket domain: %w", err)
	}
	return p.placeStorage(
		ctx,
		qtx,
		resource,
		keys.env.ID,
		placementTarget{region: cluster.Region, clusterID: cluster.ID},
		false,
	)
}

// insertBucket stores a new bucket under a random name derived from slug that no other bucket
// holds, and returns the name.
func insertBucket(
	ctx context.Context,
	qtx *genDb.Queries,
	bucket genDb.CreateBucketParams,
	slug string,
) (string, error) {
	for range bucketNameAttempts {
		bucket.BucketName = newBucketName(slug)
		inserted, err := qtx.CreateBucket(ctx, bucket)
		if err != nil {
			return "", fmt.Errorf("insert bucket: %w", err)
		}
		if inserted == 1 {
			return bucket.BucketName, nil
		}
	}
	return "", errBucketNameTaken
}

// placeStorage records a deployment of a bucket's or volume's configuration in the environment and
// places it on target, so its cluster applies the current expiry rules and keys, or size. It returns
// the deployment's ID.
func (p *StoragePlacer) placeStorage(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	target placementTarget,
	placed bool,
) (uuid.UUID, error) {
	config, err := resourceEnvironment(ctx, qtx, resource.ID, environmentID)
	if err != nil {
		return uuid.Nil, err
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, resource.Type)
	if err != nil {
		return uuid.Nil, fmt.Errorf("decode %s configuration: %w", resource.Type, err)
	}
	render, err := newPlacementRenderer(ctx, qtx, resource, environmentID, p.defaults)
	if err != nil {
		return uuid.Nil, err
	}
	_, counts, err := workspaceLimits(ctx, qtx, p.counts, resource.WorkspaceID)
	if err != nil {
		return uuid.Nil, err
	}
	resolved := varref.Resolved{Plain: map[string]string{}, Secret: map[string]string{}}
	storage := &deploymentv1.DeploymentSpec{}
	if volume := spec.GetVolume(); volume != nil {
		storage.Spec = &deploymentv1.DeploymentSpec_Volume{Volume: volume}
	} else {
		storage.Spec = &deploymentv1.DeploymentSpec_Bucket{Bucket: spec.GetBucket()}
		resolved.Secret = bucketSecretEnv(resource.ID, render.bucket, time.Now())
	}
	requested := uuid.Must(uuid.NewV7())
	deploymentID, err := createDeployment(ctx, qtx, &counts, newDeployment{
		params: genDb.CreateDeploymentParams{
			ResourceID: resource.ID, EnvironmentID: environmentID, RequestedByAuditID: requested,
			Trigger: genDb.DeploymentTriggerDeploy,
		},
		storage:         storage,
		storagePlatform: string(p.defaults.TargetPlatform),
		resolved:        resolved,
		targets:         []placementTarget{target},
		render:          render.payload,
		placed:          placed,
	})
	if err != nil {
		return uuid.Nil, err
	}
	return deploymentID, recordDeploymentCreated(
		ctx, qtx, requested, resource, environmentID, deploymentID, []string{target.region},
		genDb.DeploymentTriggerDeploy,
	)
}

// replaceStorage places a bucket or volume again on the cluster that holds it, paused or not.
func (p *StoragePlacer) replaceStorage(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
) (uuid.UUID, error) {
	placements, err := qtx.ListResourceEnvironmentPlacements(ctx, genDb.ListResourceEnvironmentPlacementsParams{
		ResourceID: resource.ID, EnvironmentID: environmentID,
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("list %s placements: %w", resource.Type, err)
	}
	if len(placements) == 0 {
		return uuid.Nil, errStorageUnplaced.Detail("%s", resource.Slug)
	}
	target := placementTarget{region: placements[0].Region, clusterID: placements[0].ClusterID}
	return p.placeStorage(ctx, qtx, resource, environmentID, target, true)
}

// rejectStorage returns bucketErr for a bucket and volumeErr for a volume, whose deployments and
// addresses Loco alone manages.
func rejectStorage(resource genDb.Resource, bucketErr, volumeErr error) error {
	switch resource.Type {
	case genDb.ResourceTypeBucket:
		return bucketErr
	case genDb.ResourceTypeVolume:
		return volumeErr
	}
	return nil
}

// purgeBuckets queues, in tx, the telemetry purge of the buckets among resourceIDs before they are
// deleted: their records name no workspace or resource ID that a workspace or resource purge reaches.
func purgeBuckets(
	ctx context.Context, tx pgx.Tx, qtx *genDb.Queries, purges *purge.Queue, resourceIDs []uuid.UUID,
) error {
	names, err := qtx.ListResourceBucketNames(ctx, resourceIDs)
	if err != nil {
		return fmt.Errorf("list bucket names: %w", err)
	}
	for _, job := range purge.Buckets(names) {
		if err = purges.Enqueue(ctx, tx, job); err != nil {
			return err
		}
	}
	return nil
}

// changesBucket reports whether an UpdateResource sets a bucket's expiry or CORS rules.
func changesBucket(req *resourcev1.UpdateResourceRequest) bool {
	return req.GetBucketExpiryRules() != nil || req.GetBucketCorsRules() != nil
}

// updateBucket checks an UpdateResource of a bucket's expiry or CORS rules against the
// environment's revision, stores them and places the bucket again on the cluster that holds it.
func (s *ResourceServer) updateBucket(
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
	stored, err := converter.DeserializeResourceSpec(config.Spec, resource.Type)
	if err != nil {
		return nil, fmt.Errorf("decode bucket configuration: %w", err)
	}
	bucket := stored.GetBucket()
	changes := map[string]audit.Change{}
	if expiry := req.GetBucketExpiryRules(); expiry != nil {
		changes[fieldExpiryRules] = audit.Change{Before: bucket.GetExpiryRules(), After: expiry.GetRules()}
		bucket.ExpiryRules = expiry.GetRules()
	}
	if cors := req.GetBucketCorsRules(); cors != nil {
		servicedefaults.FillBucketCORS(cors.GetRules())
		changes[fieldCORSRules] = audit.Change{Before: bucket.GetCorsRules(), After: cors.GetRules()}
		bucket.CorsRules = cors.GetRules()
	}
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
	if _, err = s.placer.replaceStorage(ctx, qtx, resource, environmentID); err != nil {
		return nil, err
	}
	return changes, nil
}

// The names of a bucket's changes in resource.updated.
const (
	fieldExpiryRules = "bucket.expiryRules"
	fieldCORSRules   = "bucket.corsRules"
)

// RotateBucketKeys gives a bucket new application keys in one environment; the keys it replaces
// keep working for bucketKeyGrace, or stop at once with revoke_previous. A bucket holds one
// previous pair, so a rotation while an earlier replaced pair still works needs revoke_previous.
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
		if lockErr := keys.lock(ctx, qtx); lockErr != nil {
			return lockErr
		}
		if lockErr := lockResource(ctx, qtx, resource.ID); lockErr != nil {
			return lockErr
		}
		bucket, getErr := qtx.GetBucket(ctx, genDb.GetBucketParams{ResourceID: resource.ID, EnvironmentID: env.ID})
		if getErr != nil {
			return fmt.Errorf("get bucket: %w", getErr)
		}
		now := time.Now()
		if previous, ok := workingPreviousKeys(bucket, now); ok && !req.GetRevokePrevious() {
			return errBucketKeysInGrace.Detail(
				"they work until %s; rotate after then, or revoke them and the current keys now "+
					"with revoke_previous (loco bucket rotate-keys --revoke-old)",
				previous.expiresAt.UTC().Format(time.RFC3339),
			)
		}
		actionID := uuid.Must(uuid.NewV7())
		newName := bucketSecretName(resource.ID, accessKeyID)
		if storeErr := keys.store(ctx, qtx, resource.ID, newName, secret, actionID); storeErr != nil {
			return storeErr
		}
		expires := now.Add(bucketKeyGrace)
		if req.GetRevokePrevious() {
			expires = now
		}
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
		if _, placeErr := s.placer.replaceStorage(ctx, qtx, resource, env.ID); placeErr != nil {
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
	secret, err := s.bucketSecret(ctx, target)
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
		AccessKeyId: target.bucket.AccessKeyID, SecretAccessKey: secret,
	}, nil
}

// bucketTarget is one bucket in one environment that a bucket RPC addresses.
type bucketTarget struct {
	resource genDb.Resource
	env      genDb.Environment
	bucket   genDb.Bucket
	address  bucketaddress.Address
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
	if errors.Is(err, pgx.ErrNoRows) {
		return bucketTarget{}, ErrEnvironmentNotFound
	}
	if err != nil {
		return bucketTarget{}, fmt.Errorf("get environment: %w", err)
	}
	if env.WorkspaceID != resource.WorkspaceID {
		return bucketTarget{}, ErrEnvironmentNotFound
	}
	row, err := s.queries.GetBucketWithDomain(ctx, genDb.GetBucketWithDomainParams{
		ResourceID: resourceID, EnvironmentID: env.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return bucketTarget{}, errBucketMissing
	}
	if err != nil {
		return bucketTarget{}, fmt.Errorf("get bucket: %w", err)
	}
	return bucketTarget{
		resource: resource, env: env, bucket: row.Bucket,
		address: bucketaddress.Of(row.Domain, row.BucketHostname),
	}, nil
}

// bucketSecret is the secret key paired with the bucket's current access key id. It reads the
// ciphertext while holding the data key it unwrapped, so a rewrap can't land in between.
func (s *ResourceServer) bucketSecret(ctx context.Context, target bucketTarget) (string, error) {
	keys, err := s.placer.bucketKeys(ctx, target.env)
	if err != nil {
		return "", err
	}
	defer keys.zero()
	var secret []byte
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if lockErr := keys.lock(ctx, qtx); lockErr != nil {
			return lockErr
		}
		var openErr error
		secret, openErr = keys.open(ctx, qtx, bucketSecretName(target.resource.ID, target.bucket.AccessKeyID))
		return openErr
	})
	if err != nil {
		return "", err
	}
	defer secretkeys.Zero(secret)
	return string(secret), nil
}
