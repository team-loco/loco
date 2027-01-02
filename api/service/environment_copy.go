package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/varref"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	errAddResourceConfigured = rpcerr.NewCoded(
		connect.CodeAlreadyExists, "the resource already has settings in this environment",
	)
	errAddResourceUnconfigured = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "the resource has no settings in the environment to copy from",
	)
	errCopySameEnvironment = rpcerr.NewCoded(
		connect.CodeInvalidArgument, "the environment to copy from is the environment to copy into",
	)
	errAddBucket = rpcerr.NewCoded(
		connect.CodeInvalidArgument, "a bucket gets settings in an environment by deploying it there",
	)
	errCopyPreview = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a preview environment can't be copied from or into; previews take their settings from their base environment",
	)
	errCopyKeyChanged = rpcerr.NewCoded(
		connect.CodeAborted, "an environment's secrets key changed during the copy; try again",
	)
	errCopyVariablesChanged = rpcerr.NewCoded(
		connect.CodeAborted, "the source's variables changed during the copy; try again",
	)
)

// AddResource copies a service's or job's settings from another environment of its workspace
// into one where it has none, with the secrets its stored variables there read and a volume of its own. It
// deploys nothing.
func (s *EnvironmentServer) AddResource(
	ctx context.Context,
	req *environmentv1.AddResourceRequest,
) (*environmentv1.AddResourceResponse, error) {
	resourceID := uuid.MustParse(req.GetResourceId())
	sourceID, targetID := uuid.MustParse(req.GetSourceEnvironmentId()), uuid.MustParse(req.GetEnvironmentId())
	if sourceID == targetID {
		return nil, errCopySameEnvironment
	}
	if err := authorizeVisible(
		ctx, s.authz, actions.New(actions.UpdateResource, resourceID), ErrResourceNotFound,
	); err != nil {
		return nil, err
	}
	resource, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrResourceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
	// The copy writes the environment's secrets, which needs write on the workspace as SetSecrets does.
	if err = authorize(ctx, s.authz, actions.SetSecrets, resource.WorkspaceID); err != nil {
		return nil, err
	}
	if err = rejectStorage(resource, errAddBucket, errAddVolume); err != nil {
		return nil, err
	}
	c := settingsCopy{resource: &resource.ID, auditID: uuid.Must(uuid.NewV7())}
	if c.source, err = workspaceEnvironment(ctx, s.queries, sourceID, resource.WorkspaceID); err != nil {
		return nil, err
	}
	if c.target, err = workspaceEnvironment(ctx, s.queries, targetID, resource.WorkspaceID); err != nil {
		return nil, err
	}
	if isPreview(c.source) || isPreview(c.target) {
		return nil, errCopyPreview
	}
	// Refusing before the secrets are prepared keeps a refused copy from creating the target's data key.
	if err = addResourceRefusal(ctx, s.queries, resource.ID, c); err != nil {
		return nil, err
	}
	if c.secrets, err = prepareSecretCopy(ctx, s.queries, s.provider, c, false); err != nil {
		return nil, err
	}
	defer c.secrets.zero()
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if lockErr := lockOrganization(ctx, qtx, resource.WorkspaceID); lockErr != nil {
			return lockErr
		}
		if lockErr := lockWorkspaceEnvironments(ctx, qtx, resource.WorkspaceID); lockErr != nil {
			return lockErr
		}
		revision, lockErr := lockEnvironment(ctx, qtx, c.target.ID)
		if lockErr != nil {
			return lockErr
		}
		copied, copyErr := copySettings(ctx, qtx, s.counts, c, revision)
		if copyErr != nil {
			return copyErr
		}
		if len(copied) == 0 {
			if refusal := addResourceRefusal(ctx, qtx, resource.ID, c); refusal != nil {
				return refusal
			}
			return fmt.Errorf("copy of resource %s copied nothing", resource.ID)
		}
		if volumeErr := s.addVolumes(ctx, qtx, copied, c); volumeErr != nil {
			return volumeErr
		}
		return audit.Record(ctx, qtx, audit.Action{
			ID:            c.auditID,
			Name:          audit.ResourceUpdated,
			EnvironmentID: new(c.target.ID),
			WorkspaceID:   new(resource.WorkspaceID),
			Target:        audit.Target{Type: events.SubjectResource, ID: new(resource.ID)},
			Data:          map[string]any{events.FieldFrom: c.source.ID},
		})
	})
	if err != nil {
		return nil, err
	}
	return &environmentv1.AddResourceResponse{}, nil
}

// addVolumes gives each copied service and job that uses a volume in the source its own in the target. The caller
// holds the locks of the organization and the workspace's environments.
func (s *EnvironmentServer) addVolumes(
	ctx context.Context, qtx *genDb.Queries, copied []uuid.UUID, c settingsCopy,
) error {
	mounts, err := qtx.ListMountedVolumes(ctx, copied)
	if err != nil {
		return fmt.Errorf("list mounted volumes: %w", err)
	}
	mounts = slices.DeleteFunc(mounts, func(mount genDb.ListMountedVolumesRow) bool {
		return mount.EnvironmentID != c.source.ID
	})
	if len(mounts) == 0 {
		return nil
	}
	volumeIDs := make([]uuid.UUID, 0, len(mounts))
	for _, mount := range mounts {
		volumeIDs = append(volumeIDs, mount.VolumeID)
	}
	if _, err = lockResources(ctx, qtx, volumeIDs); err != nil {
		return err
	}
	stored, err := qtx.ListEnvironmentVolumes(ctx, genDb.ListEnvironmentVolumesParams{
		EnvironmentID: c.source.ID, SilentAfterSeconds: s.placer.clusterSilentAfter.Seconds(),
	})
	if err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}
	var regions []string
	for _, volume := range stored {
		if slices.Contains(volumeIDs, volume.ID) {
			regions = append(regions, volume.Region)
		}
	}
	if err = s.placer.lockVolumeRooms(ctx, qtx, regions); err != nil {
		return err
	}
	for _, mount := range mounts {
		if err = s.addVolume(ctx, qtx, mount.ResourceID, mount.VolumeID, c); err != nil {
			return err
		}
	}
	return nil
}

// addVolume gives the copied service or job the volume it has in the source, as the target has it or new and
// empty. The caller holds the volume's lock.
func (s *EnvironmentServer) addVolume(
	ctx context.Context, qtx *genDb.Queries, resourceID, volumeID uuid.UUID, c settingsCopy,
) error {
	source, err := storedRun(ctx, qtx, resourceID, c.source.ID)
	if err != nil {
		return err
	}
	volume, err := lockVolume(ctx, qtx, volumeID, c.target.ID, s.placer.clusterSilentAfter)
	switch {
	case errors.Is(err, errVolumeMissing):
		err = s.createEmptyVolume(ctx, qtx, volumeID, c)
	case err == nil && volume.VolumeDeleteAfter != nil:
		err = errVolumeDeleting.Detail("%s", volume.Slug)
	}
	if err != nil {
		return err
	}
	if err = recordRunSettings(ctx, qtx, resourceID, c.target.ID, source); err != nil {
		return err
	}
	return checkVolumeSettings(ctx, qtx, resourceID, c.target.ID, s.placer.defaults)
}

// createEmptyVolume creates the volume in the target with the region and size it has in the source.
func (s *EnvironmentServer) createEmptyVolume(
	ctx context.Context, qtx *genDb.Queries, volumeID uuid.UUID, c settingsCopy,
) error {
	source, err := lockVolume(ctx, qtx, volumeID, c.source.ID, s.placer.clusterSilentAfter)
	if err != nil {
		return err
	}
	spec := &deploymentv1.VolumeSpec{Region: source.spec.GetRegion(), SizeGib: source.spec.GetSizeGib()}
	stored, err := deploymentSpecJSON(spec)
	if err != nil {
		return err
	}
	resource, err := qtx.GetResourceByID(ctx, volumeID)
	if err != nil {
		return fmt.Errorf("get volume resource: %w", err)
	}
	if _, err = qtx.UpsertResourceEnvironment(ctx, genDb.UpsertResourceEnvironmentParams{
		ResourceID: volumeID, EnvironmentID: c.target.ID, WorkspaceID: resource.WorkspaceID,
		Spec: stored, SpecVersion: specVersion,
	}); err != nil {
		return fmt.Errorf("create volume settings: %w", err)
	}
	_, err = s.placer.createVolume(ctx, qtx, resource, c.target.ID, spec)
	return err
}

// workspaceEnvironment is the environment id of the workspace, or NotFound.
func workspaceEnvironment(
	ctx context.Context,
	q genDb.Querier,
	id, workspaceID uuid.UUID,
) (genDb.Environment, error) {
	env, err := q.GetEnvironmentByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Environment{}, ErrEnvironmentNotFound
	}
	if err != nil {
		return genDb.Environment{}, fmt.Errorf("get environment: %w", err)
	}
	if env.WorkspaceID != workspaceID {
		return genDb.Environment{}, ErrEnvironmentNotFound
	}
	return env, nil
}

// addResourceRefusal is why a copy of one resource copies nothing: the target already has its
// settings, or the source has none. It is nil when the copy can run.
func addResourceRefusal(ctx context.Context, q genDb.Querier, resourceID uuid.UUID, c settingsCopy) error {
	configured := func(environmentID uuid.UUID) (bool, error) {
		_, err := q.GetResourceEnvironment(ctx, genDb.GetResourceEnvironmentParams{
			ResourceID: resourceID, EnvironmentID: environmentID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("get resource environment: %w", err)
		}
		return true, nil
	}
	inTarget, err := configured(c.target.ID)
	if err != nil {
		return err
	}
	if inTarget {
		return errAddResourceConfigured
	}
	inSource, err := configured(c.source.ID)
	if err != nil {
		return err
	}
	if !inSource {
		return errAddResourceUnconfigured
	}
	return nil
}

// settingsCopy copies the settings of services and jobs from one environment into another: one
// resource's, or every one's when resource is nil. auditID is the record of the action the copy is
// part of.
type settingsCopy struct {
	source   genDb.Environment
	target   genDb.Environment
	resource *uuid.UUID
	auditID  uuid.UUID
	secrets  secretCopy
}

// secretCopy holds the data keys of both environments, unwrapped before the transaction, and the
// names of the secrets the copied resources read. read is every secret name their variables referred
// to before the transaction, names those of them the copy carries. newKey is the target's key to
// store, for a target the copy creates. The zero value copies no secret.
type secretCopy struct {
	read      []string
	names     []string
	sourceKey []byte
	targetKey []byte
	sourceDEK []byte
	targetDEK []byte
	newKey    *genDb.InsertEnvironmentKeyParams
	auditID   uuid.UUID
}

func (c secretCopy) zero() {
	secretkeys.Zero(c.sourceDEK)
	secretkeys.Zero(c.targetDEK)
}

// prepareSecretCopy reads the secrets the stored variables of the resources in the source read,
// and unwraps the data keys to copy them with: one key provider call per environment, before any
// lock is taken. A target environment the copy creates gets a new data key, wrapped here.
func prepareSecretCopy(
	ctx context.Context,
	q genDb.Querier,
	provider secretkeys.Provider,
	c settingsCopy,
	createsTarget bool,
) (secretCopy, error) {
	names, err := storedSecretNames(ctx, q, c.resource, c.source.ID)
	if err != nil {
		return secretCopy{}, err
	}
	if len(names) == 0 {
		return secretCopy{}, nil
	}
	source, err := q.GetEnvironmentKey(ctx, c.source.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return secretCopy{read: names}, nil
	}
	if err != nil {
		return secretCopy{}, fmt.Errorf("get environment key: %w", err)
	}
	sourceDEK, err := unwrapEnvironmentKey(ctx, provider, source)
	if err != nil {
		return secretCopy{}, keyProviderUnavailable(err)
	}
	result := secretCopy{
		read: names, names: names, sourceKey: source.WrappedDek, sourceDEK: sourceDEK, auditID: uuid.Must(uuid.NewV7()),
	}
	if createsTarget {
		result.targetDEK = secretkeys.NewDEK()
		wrapped, wrapErr := provider.Wrap(ctx, result.targetDEK, secretkeys.DEKAAD(c.target.ID.String()))
		if wrapErr != nil {
			result.zero()
			return secretCopy{}, keyProviderUnavailable(wrapErr)
		}
		result.targetKey = wrapped.Bytes
		result.newKey = &genDb.InsertEnvironmentKeyParams{
			EnvironmentID: c.target.ID, Provider: wrapped.Provider, KekID: wrapped.KeyID,
			WrappedDek: wrapped.Bytes, FormatVersion: secretFormatVersion,
		}
		return result, nil
	}
	target, targetDEK, err := environmentDEK(ctx, q, provider, c.target.ID)
	if err != nil {
		result.zero()
		return secretCopy{}, err
	}
	result.targetKey, result.targetDEK = target.WrappedDek, targetDEK
	return result, nil
}

// copySettings copies the settings and GitHub sources of the resources the target lacks settings
// for, and the secrets they read that the target lacks, and returns the resources it copied. The
// caller holds the target environment's lock, at revision.
func copySettings(
	ctx context.Context,
	qtx *genDb.Queries,
	counts *configv1.CountLimits,
	c settingsCopy,
	revision int64,
) ([]uuid.UUID, error) {
	copied, err := copyResourceEnvironments(ctx, qtx, c)
	if err != nil {
		return nil, fmt.Errorf("copy settings: %w", err)
	}
	if len(copied) == 0 {
		return nil, nil
	}
	// The source's variables can change between preparing the secrets and this copy of them.
	copiedNames, err := storedSecretNames(ctx, qtx, c.resource, c.target.ID)
	if err != nil {
		return nil, err
	}
	for _, name := range copiedNames {
		if _, prepared := slices.BinarySearch(c.secrets.read, name); !prepared {
			return nil, errCopyVariablesChanged
		}
	}
	if err = qtx.CopyGitHubSources(ctx, genDb.CopyGitHubSourcesParams{
		TargetEnvironmentID: c.target.ID, SourceEnvironmentID: c.source.ID, ResourceIds: copied,
	}); err != nil {
		return nil, fmt.Errorf("copy GitHub sources: %w", err)
	}
	// A plan computed before the copy must not apply over it.
	if err = bumpEnvironmentRevision(ctx, qtx, c.target.ID); err != nil {
		return nil, err
	}
	if err = copySecrets(ctx, qtx, counts, c, revision+1); err != nil {
		return nil, err
	}
	return copied, nil
}

// copySecrets re-encrypts the secrets the copy reads that the target lacks under the target's
// data key, in the target at revision. Both keys are held in environment order against a rewrap,
// and must be the ones the copy unwrapped.
func copySecrets(
	ctx context.Context,
	qtx *genDb.Queries,
	counts *configv1.CountLimits,
	c settingsCopy,
	revision int64,
) error {
	s := c.secrets
	if len(s.names) == 0 {
		return nil
	}
	if s.newKey != nil {
		if _, err := qtx.InsertEnvironmentKey(ctx, *s.newKey); err != nil {
			return fmt.Errorf("store environment key: %w", err)
		}
	}
	keys, err := qtx.ShareEnvironmentKeys(ctx, []uuid.UUID{c.source.ID, c.target.ID})
	if err != nil {
		return fmt.Errorf("lock environment keys: %w", err)
	}
	unwrapped := map[uuid.UUID][]byte{c.source.ID: s.sourceKey, c.target.ID: s.targetKey}
	if len(keys) != len(unwrapped) {
		return errCopyKeyChanged
	}
	for _, key := range keys {
		if !bytes.Equal(key.WrappedDek, unwrapped[key.EnvironmentID]) {
			return errCopyKeyChanged
		}
	}
	params, err := sealCopiedSecrets(ctx, qtx, c)
	if err != nil || len(params.Names) == 0 {
		return err
	}
	count, err := qtx.CountSecrets(ctx, c.target.ID)
	if err != nil {
		return fmt.Errorf("count secrets: %w", err)
	}
	if err = checkWorkspaceOrgLimit(ctx, qtx, counts, limits.SecretsPerEnvironment, c.target.WorkspaceID, count,
		int64(len(params.Names))); err != nil {
		return err
	}
	if err = qtx.UpsertSecrets(ctx, params); err != nil {
		return fmt.Errorf("store secrets: %w", err)
	}
	action := secretTarget{env: c.target}.action(audit.SecretSet, params.Names, revision)
	action.ID = s.auditID
	action.Data[events.FieldFrom] = c.source.ID
	return audit.Record(ctx, qtx, action)
}

// sealCopiedSecrets seals, under the target's data key, the people-set secrets of the source the
// copy reads that the target has no secret of the same name for. A target's own value is kept.
func sealCopiedSecrets(ctx context.Context, qtx *genDb.Queries, c settingsCopy) (genDb.UpsertSecretsParams, error) {
	s := c.secrets
	params := genDb.UpsertSecretsParams{EnvironmentID: c.target.ID, AuditID: s.auditID}
	present, err := qtx.ListSecretCiphertexts(ctx, genDb.ListSecretCiphertextsParams{
		EnvironmentID: c.target.ID, Names: s.names,
	})
	if err != nil {
		return params, fmt.Errorf("list secrets: %w", err)
	}
	rows, err := qtx.ListSecretCiphertexts(ctx, genDb.ListSecretCiphertextsParams{
		EnvironmentID: c.source.ID, Names: s.names,
	})
	if err != nil {
		return params, fmt.Errorf("list secrets: %w", err)
	}
	from, to := secretTarget{env: c.source}, secretTarget{env: c.target}
	const version = 1
	for _, row := range rows {
		kept := slices.ContainsFunc(present, func(p genDb.ListSecretCiphertextsRow) bool { return p.Name == row.Name })
		if row.ResourceID != nil || kept {
			continue
		}
		plaintext, openErr := openSecret(s.sourceDEK, from, row)
		if openErr != nil {
			return params, openErr
		}
		nonce, ciphertext, sealErr := secretkeys.Seal(s.targetDEK, plaintext, to.aad(row.Name, version))
		secretkeys.Zero(plaintext)
		if sealErr != nil {
			return params, fmt.Errorf("seal %s: %w", row.Name, sealErr)
		}
		params.Names = append(params.Names, row.Name)
		params.Versions = append(params.Versions, version)
		params.Nonces = append(params.Nonces, nonce)
		params.Ciphertexts = append(params.Ciphertexts, ciphertext)
		params.FormatVersions = append(params.FormatVersions, secretFormatVersion)
	}
	return params, nil
}

// storedSecretNames is the sorted names of the secrets the variables stored for the resource, or
// every service and job without one, in the environment refer to. One resource and a whole
// environment are separate statements, so neither runs on a plan made for the other.
func storedSecretNames(
	ctx context.Context,
	q genDb.Querier,
	resourceID *uuid.UUID,
	environmentID uuid.UUID,
) ([]string, error) {
	var stored [][]byte
	var err error
	if resourceID == nil {
		stored, err = q.ListEnvironmentStoredEnvs(ctx, environmentID)
	} else {
		stored, err = q.GetResourceStoredEnv(ctx, genDb.GetResourceStoredEnvParams{
			ResourceID: *resourceID, EnvironmentID: environmentID,
		})
	}
	if err != nil {
		return nil, fmt.Errorf("list stored variables: %w", err)
	}
	var names []string
	for _, data := range stored {
		var env map[string]string
		if err = json.Unmarshal(data, &env); err != nil {
			return nil, fmt.Errorf("decode stored variables: %w", err)
		}
		names = append(names, varref.SecretNames(env)...)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// copyResourceEnvironments copies the settings of the copied resources, as storedSecretNames reads them.
func copyResourceEnvironments(ctx context.Context, qtx *genDb.Queries, c settingsCopy) ([]uuid.UUID, error) {
	if c.resource == nil {
		return qtx.CopyEnvironmentResourceEnvironments(ctx, genDb.CopyEnvironmentResourceEnvironmentsParams{
			TargetEnvironmentID: c.target.ID, AuditID: c.auditID, SourceEnvironmentID: c.source.ID,
		})
	}
	return qtx.CopyResourceEnvironment(ctx, genDb.CopyResourceEnvironmentParams{
		TargetEnvironmentID: c.target.ID, AuditID: c.auditID, SourceEnvironmentID: c.source.ID,
		ResourceID: *c.resource,
	})
}
