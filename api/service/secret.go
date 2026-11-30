package service

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/varref"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	ErrSecretValueTooLarge = errors.New("secret value exceeds the size limit")
	ErrSecretNotFound      = rpcerr.NewCoded(connect.CodeNotFound, "secret not found")
	ErrKeyProvider         = errors.New("secrets key provider unavailable")
	ErrSecretLockTimeout   = rpcerr.NewCoded(
		connect.CodeAborted,
		"secrets of the environment are locked by another operation",
	)
	ErrSecretKeyChanging = errors.New("environment key changed during the write, retry")
	ErrSecretInUse       = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"secret is read by the latest deployment of a resource; remove the reference and deploy first",
	)
	ErrPlacementSecretsLarge = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the secret values a placement reads exceed the size limit",
	)
	ErrUnknownSecretFormat = errors.New("secret has a format version this binary does not know")

	ErrNewDEKNeedsEnvironment = errors.New("a new data key requires an environment id")
	ErrNoEnvironmentKey       = errors.New("environment has no secrets key")

	errKeyChanged = errors.New("environment key changed under the lock")
)

const secretFormatVersion int16 = 1

const setSecretsAttempts = 3

type rewrapOutcome int

const (
	rewrapCurrent rewrapOutcome = iota
	rewrapDone
	rewrapSkipped
)

// SecretConfig holds the size limits SetSecrets enforces and how long a secret operation waits
// for the environment's key row lock.
type SecretConfig struct {
	MaxValueBytes     int32
	MaxPlacementBytes int32
	LockTimeout       time.Duration
}

// SecretServer implements the SecretService.
type SecretServer struct {
	db       *pgxpool.Pool
	queries  genDb.Querier
	authz    *authz.Authorizer
	provider secretkeys.Provider
	config   SecretConfig
	counts   *configv1.CountLimits
}

// NewSecretServer creates a SecretServer.
func NewSecretServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	provider secretkeys.Provider,
	config SecretConfig,
	counts *configv1.CountLimits,
) *SecretServer {
	return &SecretServer{
		db:       db,
		queries:  queries,
		authz:    authz.New(queries),
		provider: provider,
		config:   config,
		counts:   counts,
	}
}

// secretTarget is the environment a secret operation addresses.
type secretTarget struct {
	env genDb.Environment
}

func (s *SecretServer) authorizeTarget(
	ctx context.Context,
	environmentID string,
	action actions.Action,
) (secretTarget, error) {
	parsedEnvironmentID, err := parseID("environment_id", environmentID)
	if err != nil {
		return secretTarget{}, err
	}
	env, err := s.queries.GetEnvironmentByID(ctx, parsedEnvironmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return secretTarget{}, ErrEnvironmentNotFound
	}
	if err != nil {
		return secretTarget{}, fmt.Errorf("get environment: %w", err)
	}
	if err = authorizeVisible(
		ctx, s.authz, actions.New(action, env.WorkspaceID), ErrEnvironmentNotFound,
	); err != nil {
		return secretTarget{}, err
	}
	return secretTarget{env: env}, nil
}

func (t secretTarget) aad(name string, version int32) []byte {
	return secretkeys.SecretAAD(t.env.WorkspaceID.String(), t.env.ID.String(), name, version)
}

// SetSecrets encrypts each value under the environment's data key and stores it. A value equal
// to the stored one changes nothing.
func (s *SecretServer) SetSecrets(
	ctx context.Context,
	req *secretv1.SetSecretsRequest,
) (*secretv1.SetSecretsResponse, error) {
	target, err := s.authorizeTarget(ctx, req.GetEnvironmentId(), actions.SetSecrets)
	if err != nil {
		return nil, err
	}
	if _, err = principalFrom(ctx); err != nil {
		return nil, err
	}
	values := req.GetValues()
	if limitErr := s.checkRequestSize(ctx, target, len(values)); limitErr != nil {
		return nil, limitErr
	}
	names := slices.Sorted(maps.Keys(values))
	for _, name := range names {
		if int64(len(values[name])) > int64(s.config.MaxValueBytes) {
			tooLarge := fmt.Errorf("%w: %s", ErrSecretValueTooLarge, name)
			return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidRequest).WithCause(tooLarge)
		}
	}

	for range setSecretsAttempts {
		response, setErr := s.setSecretsOnce(ctx, target, names, values)
		if errors.Is(setErr, errKeyChanged) {
			continue
		}
		if setErr != nil {
			return nil, setErr
		}
		return response, nil
	}
	return nil, rpcerr.New(connect.CodeAborted, ErrSecretKeyChanging)
}

// checkRequestSize refuses a request naming more secrets than an environment can hold, so an
// oversized batch fails before any database work on its names.
func (s *SecretServer) checkRequestSize(ctx context.Context, target secretTarget, entries int) error {
	return checkWorkspaceOrgLimit(
		ctx,
		s.queries,
		s.counts,
		limits.SecretsPerEnvironment,
		target.env.WorkspaceID,
		0,
		int64(entries),
	)
}

func (s *SecretServer) setSecretsOnce(
	ctx context.Context,
	target secretTarget,
	names []string,
	values map[string]string,
) (*secretv1.SetSecretsResponse, error) {
	key, dek, err := s.environmentDEK(ctx, target.env.ID)
	if err != nil {
		return nil, err
	}
	defer secretkeys.Zero(dek)

	response := &secretv1.SetSecretsResponse{Versions: make([]*secretv1.SecretVersion, 0, len(names))}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		locked, revision, lockErr := s.lockTarget(ctx, qtx, target)
		if lockErr != nil {
			return lockErr
		}
		if !bytes.Equal(locked.WrappedDek, key.WrappedDek) {
			return errKeyChanged
		}
		existing, listErr := qtx.ListSecretCiphertexts(ctx, genDb.ListSecretCiphertextsParams{
			EnvironmentID: target.env.ID, Names: names,
		})
		if listErr != nil {
			return fmt.Errorf("list secret ciphertexts: %w", listErr)
		}
		current := make(map[string]genDb.ListSecretCiphertextsRow, len(existing))
		for _, row := range existing {
			current[row.Name] = row
		}

		params := genDb.UpsertSecretsParams{
			EnvironmentID: target.env.ID,
			AuditID:       uuid.Must(uuid.NewV7()),
		}
		added := int64(0)
		for _, name := range names {
			row, found := current[name]
			if found {
				same, sameErr := storedValueEquals(dek, target, row, values[name])
				if sameErr != nil {
					return sameErr
				}
				if same {
					response.Versions = append(
						response.Versions,
						&secretv1.SecretVersion{Name: name, Version: row.Version},
					)
					continue
				}
			}
			if !found {
				added++
			}
			version := row.Version + 1
			nonce, ciphertext, sealErr := secretkeys.Seal(dek, []byte(values[name]), target.aad(name, version))
			if sealErr != nil {
				return fmt.Errorf("seal %s: %w", name, sealErr)
			}
			params.Names = append(params.Names, name)
			params.Versions = append(params.Versions, version)
			params.Nonces = append(params.Nonces, nonce)
			params.Ciphertexts = append(params.Ciphertexts, ciphertext)
			params.FormatVersions = append(params.FormatVersions, secretFormatVersion)
			response.Versions = append(response.Versions, &secretv1.SecretVersion{Name: name, Version: version})
		}

		if len(params.Names) == 0 {
			response.Revision = revision
			return nil
		}
		users, usersErr := secretUsers(ctx, qtx, target.env)
		if usersErr != nil {
			return usersErr
		}
		response.UsedBy = usersOf(users, params.Names)
		return s.writeSecrets(ctx, qtx, target, revision, params, added, response)
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

func (s *SecretServer) writeSecrets(
	ctx context.Context,
	qtx *genDb.Queries,
	target secretTarget,
	lockedRevision int64,
	params genDb.UpsertSecretsParams,
	added int64,
	response *secretv1.SetSecretsResponse,
) error {
	count, countErr := qtx.CountSecrets(ctx, target.env.ID)
	if countErr != nil {
		return fmt.Errorf("count secrets: %w", countErr)
	}
	if limitErr := checkWorkspaceOrgLimit(
		ctx,
		qtx,
		s.counts,
		limits.SecretsPerEnvironment,
		target.env.WorkspaceID,
		count,
		added,
	); limitErr != nil {
		return limitErr
	}
	if upsertErr := qtx.UpsertSecrets(ctx, params); upsertErr != nil {
		return fmt.Errorf("upsert secrets: %w", upsertErr)
	}
	if sizeErr := s.checkPlacementSizes(ctx, qtx, target.env.ID, params.Names); sizeErr != nil {
		return sizeErr
	}
	if bumpErr := bumpEnvironmentRevision(ctx, qtx, target.env.ID); bumpErr != nil {
		return bumpErr
	}
	revision := lockedRevision + 1
	response.Revision = revision
	action := target.action(audit.SecretSet, params.Names, revision)
	action.ID = params.AuditID
	action.Changes = secretChanges(params)
	return audit.Record(ctx, qtx, action)
}

// secretChanges pairs each written secret's version before and after, its value masked; a new
// secret has no version before.
func secretChanges(params genDb.UpsertSecretsParams) map[string]audit.Change {
	changes := make(map[string]audit.Change, len(params.Names))
	for i, name := range params.Names {
		version := params.Versions[i]
		change := audit.Change{After: secretVersion{Version: version, Value: audit.Masked}}
		if version > 1 {
			change.Before = secretVersion{Version: version - 1, Value: audit.Masked}
		}
		changes[name] = change
	}
	return changes
}

// secretVersion is one side of a secret's change in secret.set.
type secretVersion struct {
	Version int32  `json:"version"`
	Value   string `json:"value"`
}

// checkPlacementSizes refuses values that make the secrets a placement reads too large.
func (s *SecretServer) checkPlacementSizes(
	ctx context.Context,
	qtx *genDb.Queries,
	environmentID uuid.UUID,
	changed []string,
) error {
	placements, err := qtx.ListPlacementSecretEnvs(ctx, environmentID)
	if err != nil {
		return fmt.Errorf("list placement secret envs: %w", err)
	}
	sizes, err := listSecretSizes(ctx, qtx, environmentID)
	if err != nil {
		return err
	}
	for _, placement := range placements {
		read := varref.SecretNames(placement.SecretEnv)
		if !slices.ContainsFunc(changed, func(name string) bool { return slices.Contains(read, name) }) {
			continue
		}
		if total := varref.SecretBytes(placement.SecretEnv, sizes); total > int64(s.config.MaxPlacementBytes) {
			return ErrPlacementSecretsLarge.Detail("placement %s holds %d bytes", placement.ID, total)
		}
	}
	return nil
}

func (t secretTarget) action(name string, names []string, revision int64) audit.Action {
	return audit.Action{
		Name:          name,
		EnvironmentID: new(t.env.ID),
		WorkspaceID:   new(t.env.WorkspaceID),
		Target:        audit.Target{Type: events.SubjectEnvironment, ID: new(t.env.ID), Name: t.env.Name},
		Data: map[string]any{
			events.FieldNames:         names,
			events.FieldEnvironmentID: t.env.ID,
			events.FieldRevision:      revision,
		},
	}
}

// secretUser is a resource with the secrets its latest deployment in an environment reads.
type secretUser struct {
	id      uuid.UUID
	slug    string
	secrets []string
}

func secretUsers(ctx context.Context, q genDb.Querier, env genDb.Environment) ([]secretUser, error) {
	targets, err := listEnvironmentTargets(ctx, q, env.WorkspaceID, env.ID)
	if err != nil {
		return nil, err
	}
	users := make([]secretUser, 0, len(targets))
	for _, target := range targets {
		if names := varref.SecretNames(target.secretEnv); len(names) > 0 {
			users = append(users, secretUser{id: target.id, slug: target.slug, secrets: names})
		}
	}
	return users, nil
}

// usersOf lists the users that read any of names.
func usersOf(users []secretUser, names []string) []*secretv1.SecretUser {
	out := []*secretv1.SecretUser{}
	for _, user := range users {
		if slices.ContainsFunc(names, func(name string) bool { return slices.Contains(user.secrets, name) }) {
			out = append(out, &secretv1.SecretUser{ResourceId: user.id.String(), ResourceSlug: user.slug})
		}
	}
	return out
}

func storedValueEquals(
	dek []byte,
	target secretTarget,
	row genDb.ListSecretCiphertextsRow,
	value string,
) (bool, error) {
	plaintext, err := openSecret(dek, target, row)
	if err != nil {
		return false, err
	}
	defer secretkeys.Zero(plaintext)
	return subtle.ConstantTimeCompare(plaintext, []byte(value)) == 1, nil
}

func openSecret(dek []byte, target secretTarget, row genDb.ListSecretCiphertextsRow) ([]byte, error) {
	if row.FormatVersion != secretFormatVersion {
		return nil, fmt.Errorf("%w: %s has %d", ErrUnknownSecretFormat, row.Name, row.FormatVersion)
	}
	plaintext, err := secretkeys.Open(dek, row.Nonce, row.Ciphertext, target.aad(row.Name, row.Version))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", row.Name, err)
	}
	return plaintext, nil
}

// lockEnvironmentKey bounds lock waits by the secrets lock timeout until the caller runs ResetLockTimeout.
func (s *SecretServer) lockEnvironmentKey(
	ctx context.Context,
	qtx *genDb.Queries,
	env genDb.Environment,
) (genDb.EnvironmentKey, int64, error) {
	timeoutMillis := strconv.FormatInt(s.config.LockTimeout.Milliseconds(), 10)
	if err := qtx.SetLockTimeout(ctx, timeoutMillis); err != nil {
		return genDb.EnvironmentKey{}, 0, fmt.Errorf("set lock timeout: %w", err)
	}
	revision, err := lockEnvironment(ctx, qtx, env.ID)
	if isPgLockNotAvailable(err) {
		return genDb.EnvironmentKey{}, 0, ErrSecretLockTimeout
	}
	if err != nil {
		return genDb.EnvironmentKey{}, 0, err
	}
	key, err := qtx.LockEnvironmentKey(ctx, env.ID)
	if isPgLockNotAvailable(err) {
		return genDb.EnvironmentKey{}, 0, ErrSecretLockTimeout
	}
	if err != nil {
		return genDb.EnvironmentKey{}, 0, fmt.Errorf("lock environment key: %w", err)
	}
	return key, revision, nil
}

func (s *SecretServer) lockTarget(
	ctx context.Context,
	qtx *genDb.Queries,
	target secretTarget,
) (genDb.EnvironmentKey, int64, error) {
	key, revision, err := s.lockEnvironmentKey(ctx, qtx, target.env)
	if err != nil {
		return genDb.EnvironmentKey{}, 0, err
	}
	if err = qtx.ResetLockTimeout(ctx); err != nil {
		return genDb.EnvironmentKey{}, 0, fmt.Errorf("reset lock timeout: %w", err)
	}
	return key, revision, nil
}

// DeleteSecrets removes names from an environment, refusing names a resource's latest deployment
// reads.
func (s *SecretServer) DeleteSecrets(
	ctx context.Context,
	req *secretv1.DeleteSecretsRequest,
) (*secretv1.DeleteSecretsResponse, error) {
	target, err := s.authorizeTarget(ctx, req.GetEnvironmentId(), actions.DeleteSecrets)
	if err != nil {
		return nil, err
	}
	if limitErr := s.checkRequestSize(ctx, target, len(req.GetNames())); limitErr != nil {
		return nil, limitErr
	}
	names := slices.Sorted(slices.Values(req.GetNames()))
	var revision int64
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		_, lockedRevision, lockErr := s.lockTarget(ctx, qtx, target)
		if lockErr != nil {
			if errors.Is(lockErr, pgx.ErrNoRows) {
				return ErrSecretNotFound.Detail("%s", names[0])
			}
			return lockErr
		}
		users, usersErr := secretUsers(ctx, qtx, target.env)
		if usersErr != nil {
			return usersErr
		}
		if blocking := usersOf(users, names); len(blocking) > 0 {
			slugs := make([]string, 0, len(blocking))
			for _, user := range blocking {
				slugs = append(slugs, user.GetResourceSlug())
			}
			return ErrSecretInUse.Detail("%s", strings.Join(slugs, ", "))
		}
		deleted, deleteErr := qtx.DeleteSecrets(ctx, genDb.DeleteSecretsParams{
			EnvironmentID: target.env.ID, Names: names,
		})
		if deleteErr != nil {
			return fmt.Errorf("delete secrets: %w", deleteErr)
		}
		if len(deleted) != len(names) {
			slices.Sort(deleted)
			for _, name := range names {
				if _, found := slices.BinarySearch(deleted, name); !found {
					return ErrSecretNotFound.Detail("%s", name)
				}
			}
		}
		if bumpErr := bumpEnvironmentRevision(ctx, qtx, target.env.ID); bumpErr != nil {
			return bumpErr
		}
		revision = lockedRevision + 1
		return audit.Record(ctx, qtx, target.action(audit.SecretDeleted, names, revision))
	})
	if err != nil {
		return nil, err
	}
	return &secretv1.DeleteSecretsResponse{Revision: revision}, nil
}

// ListSecrets lists the secrets of an environment with the resources that read each; it never
// returns a value.
func (s *SecretServer) ListSecrets(
	ctx context.Context,
	req *secretv1.ListSecretsRequest,
) (*secretv1.ListSecretsResponse, error) {
	target, err := s.authorizeTarget(ctx, req.GetEnvironmentId(), actions.ListSecrets)
	if err != nil {
		return nil, err
	}
	rows, err := s.queries.ListSecrets(ctx, target.env.ID)
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	users, err := secretUsers(ctx, s.queries, target.env)
	if err != nil {
		return nil, err
	}
	secrets := make([]*secretv1.Secret, 0, len(rows))
	for _, row := range rows {
		secrets = append(secrets, &secretv1.Secret{
			Name:          row.Name,
			Version:       row.Version,
			UpdatedByType: row.UpdatedByType,
			UpdatedById:   row.UpdatedByID.String(),
			CreatedAt:     timestamppb.New(row.CreatedAt),
			UpdatedAt:     timestamppb.New(row.UpdatedAt),
			UsedBy:        usersOf(users, []string{row.Name}),
		})
	}
	return &secretv1.ListSecretsResponse{Secrets: secrets}, nil
}

// RewrapEnvironmentKeys rewraps environment data keys under the provider's current key. An empty
// environment id selects every environment. With new_dek it replaces the environment's data key and
// re-encrypts every value under it, keeping each version.
func (s *SecretServer) RewrapEnvironmentKeys(
	ctx context.Context,
	req *secretv1.RewrapEnvironmentKeysRequest,
) (*secretv1.RewrapEnvironmentKeysResponse, error) {
	if err := authorizeSystem(ctx, s.authz, actions.RewrapEnvironmentKeys); err != nil {
		return nil, err
	}
	if req.GetNewDek() && req.GetEnvironmentId() == "" {
		return nil, rpcerr.New(connect.CodeInvalidArgument, ErrNewDEKNeedsEnvironment)
	}
	environmentIDs, err := s.rewrapTargets(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	response := &secretv1.RewrapEnvironmentKeysResponse{}
	for _, environmentID := range environmentIDs {
		outcome, rewrapErr := s.rewrapEnvironment(ctx, environmentID, req.GetNewDek())
		if rewrapErr != nil {
			return nil, rewrapErr
		}
		switch outcome {
		case rewrapCurrent:
		case rewrapDone:
			response.Rewrapped++
		case rewrapSkipped:
			response.Skipped++
			response.SkippedEnvironmentIds = append(response.SkippedEnvironmentIds, environmentID.String())
		}
	}
	return response, nil
}

func (s *SecretServer) rewrapTargets(ctx context.Context, environmentID string) ([]uuid.UUID, error) {
	if environmentID != "" {
		key, err := s.queries.GetEnvironmentKey(ctx, uuid.MustParse(environmentID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, rpcerr.New(connect.CodeNotFound, ErrNoEnvironmentKey)
		}
		if err != nil {
			return nil, fmt.Errorf("get environment key: %w", err)
		}
		return []uuid.UUID{key.EnvironmentID}, nil
	}
	keys, err := s.queries.ListEnvironmentKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("list environment keys: %w", err)
	}
	environmentIDs := make([]uuid.UUID, 0, len(keys))
	for _, key := range keys {
		environmentIDs = append(environmentIDs, key.EnvironmentID)
	}
	return environmentIDs, nil
}

func (s *SecretServer) rewrapEnvironment(
	ctx context.Context,
	environmentID uuid.UUID,
	newDEK bool,
) (rewrapOutcome, error) {
	for range setSecretsAttempts {
		key, err := s.queries.GetEnvironmentKey(ctx, environmentID)
		if err != nil {
			return rewrapSkipped, fmt.Errorf("get environment %s key: %w", environmentID, err)
		}
		outcome, err := s.rewrapEnvironmentKey(ctx, key, newDEK)
		if errors.Is(err, errKeyChanged) {
			continue
		}
		return outcome, err
	}
	return rewrapSkipped, rpcerr.New(connect.CodeAborted, ErrSecretKeyChanging)
}

func (s *SecretServer) rewrapEnvironmentKey(
	ctx context.Context,
	key genDb.EnvironmentKey,
	newDEK bool,
) (rewrapOutcome, error) {
	current, err := s.provider.KeyID(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "failed to read the current key id", "error", err)
		return rewrapSkipped, keyProviderUnavailable(err)
	}
	if key.Provider != s.provider.Name() {
		slog.WarnContext(ctx, "environment key belongs to another provider",
			"environmentId", key.EnvironmentID, "provider", key.Provider)
		return rewrapSkipped, nil
	}
	if !newDEK && key.KekID == current {
		return rewrapCurrent, nil
	}
	if key.FormatVersion != secretFormatVersion {
		return rewrapSkipped, fmt.Errorf(
			"%w: environment %s key has %d",
			ErrUnknownSecretFormat,
			key.EnvironmentID,
			key.FormatVersion,
		)
	}
	dek, err := unwrapEnvironmentKey(ctx, s.provider, key)
	if err != nil {
		slog.WarnContext(ctx, "cannot unwrap environment key",
			"environmentId", key.EnvironmentID, "kekId", key.KekID, "error", err)
		return rewrapSkipped, nil
	}
	defer secretkeys.Zero(dek)
	replacement := dek
	if newDEK {
		replacement, err = secretkeys.NewDEK()
		if err != nil {
			return rewrapSkipped, fmt.Errorf("generate a data key: %w", err)
		}
		defer secretkeys.Zero(replacement)
	}
	aad := secretkeys.DEKAAD(key.EnvironmentID.String())
	rewrapped, err := s.provider.Wrap(ctx, replacement, aad)
	if err != nil {
		slog.ErrorContext(ctx, "failed to wrap environment key", "environmentId", key.EnvironmentID, "error", err)
		return rewrapSkipped, keyProviderUnavailable(err)
	}
	env, err := s.queries.GetEnvironmentByID(ctx, key.EnvironmentID)
	if err != nil {
		return rewrapSkipped, fmt.Errorf("get environment %s: %w", key.EnvironmentID, err)
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		locked, _, lockErr := s.lockEnvironmentKey(ctx, qtx, env)
		if lockErr != nil {
			return lockErr
		}
		if resetErr := qtx.ResetLockTimeout(ctx); resetErr != nil {
			return fmt.Errorf("reset lock timeout: %w", resetErr)
		}
		if !bytes.Equal(locked.WrappedDek, key.WrappedDek) {
			return errKeyChanged
		}
		if newDEK {
			if reencryptErr := reencryptSecrets(ctx, qtx, env, dek, replacement); reencryptErr != nil {
				return reencryptErr
			}
		}
		if _, updateErr := qtx.RewrapEnvironmentKey(ctx, genDb.RewrapEnvironmentKeyParams{
			EnvironmentID:      env.ID,
			Provider:           rewrapped.Provider,
			KekID:              rewrapped.KeyID,
			WrappedDek:         rewrapped.Bytes,
			PreviousWrappedDek: key.WrappedDek,
		}); updateErr != nil {
			return fmt.Errorf("rewrap environment key: %w", updateErr)
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:          audit.SecretKeyRewrapped,
			EnvironmentID: new(env.ID),
			WorkspaceID:   new(env.WorkspaceID),
			Target:        audit.Target{Type: events.SubjectEnvironment, ID: new(env.ID)},
			Data: map[string]any{
				events.FieldEnvironmentID: env.ID,
				events.FieldKekID:         rewrapped.KeyID,
				events.FieldNewDEK:        newDEK,
			},
		})
	})
	if err != nil {
		return rewrapSkipped, err
	}
	return rewrapDone, nil
}

func reencryptSecrets(
	ctx context.Context,
	qtx *genDb.Queries,
	env genDb.Environment,
	oldDEK []byte,
	newDEK []byte,
) error {
	rows, err := qtx.ListEnvironmentSecretCiphertexts(ctx, env.ID)
	if err != nil {
		return fmt.Errorf("list environment secret ciphertexts: %w", err)
	}
	params := genDb.ReencryptSecretsParams{EnvironmentID: env.ID}
	target := secretTarget{env: env}
	for _, row := range rows {
		plaintext, openErr := openSecret(oldDEK, target, genDb.ListSecretCiphertextsRow(row))
		if openErr != nil {
			return openErr
		}
		nonce, ciphertext, sealErr := secretkeys.Seal(newDEK, plaintext, target.aad(row.Name, row.Version))
		secretkeys.Zero(plaintext)
		if sealErr != nil {
			return fmt.Errorf("seal %s: %w", row.Name, sealErr)
		}
		params.Names = append(params.Names, row.Name)
		params.Nonces = append(params.Nonces, nonce)
		params.Ciphertexts = append(params.Ciphertexts, ciphertext)
	}
	updated, err := qtx.ReencryptSecrets(ctx, params)
	if err != nil {
		return fmt.Errorf("re-encrypt secrets: %w", err)
	}
	if updated != int64(len(rows)) {
		return fmt.Errorf("re-encrypted %d of %d secrets of environment %s", updated, len(rows), env.ID)
	}
	return reencryptSecretSnapshots(ctx, qtx, env, oldDEK, newDEK)
}

// reencryptSecretSnapshots re-encrypts the secret values the environment's cron versions keep.
func reencryptSecretSnapshots(
	ctx context.Context,
	qtx *genDb.Queries,
	env genDb.Environment,
	oldDEK []byte,
	newDEK []byte,
) error {
	rows, err := qtx.ListEnvironmentSecretSnapshots(ctx, env.ID)
	if err != nil {
		return fmt.Errorf("list secret snapshots: %w", err)
	}
	params := genDb.ReencryptSecretSnapshotsParams{}
	target := secretTarget{env: env}
	for _, row := range rows {
		plaintext, openErr := openSecret(oldDEK, target, genDb.ListSecretCiphertextsRow{
			Name: row.Name, Version: row.Version, Nonce: row.Nonce, Ciphertext: row.Ciphertext,
			FormatVersion: row.FormatVersion,
		})
		if openErr != nil {
			return openErr
		}
		nonce, ciphertext, sealErr := secretkeys.Seal(newDEK, plaintext, target.aad(row.Name, row.Version))
		secretkeys.Zero(plaintext)
		if sealErr != nil {
			return fmt.Errorf("seal %s: %w", row.Name, sealErr)
		}
		params.DeploymentIds = append(params.DeploymentIds, row.DeploymentID)
		params.Names = append(params.Names, row.Name)
		params.Nonces = append(params.Nonces, nonce)
		params.Ciphertexts = append(params.Ciphertexts, ciphertext)
	}
	updated, err := qtx.ReencryptSecretSnapshots(ctx, params)
	if err != nil {
		return fmt.Errorf("re-encrypt secret snapshots: %w", err)
	}
	if updated != int64(len(rows)) {
		return fmt.Errorf("re-encrypted %d of %d secret snapshots of environment %s", updated, len(rows), env.ID)
	}
	return nil
}

func (s *SecretServer) environmentDEK(
	ctx context.Context,
	environmentID uuid.UUID,
) (genDb.EnvironmentKey, []byte, error) {
	aad := secretkeys.DEKAAD(environmentID.String())
	key, err := s.queries.GetEnvironmentKey(ctx, environmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		key, err = s.createEnvironmentKey(ctx, environmentID, aad)
	}
	if err != nil {
		return genDb.EnvironmentKey{}, nil, err
	}
	if key.FormatVersion != secretFormatVersion {
		return genDb.EnvironmentKey{}, nil, fmt.Errorf(
			"%w: environment %s key has %d",
			ErrUnknownSecretFormat,
			environmentID,
			key.FormatVersion,
		)
	}
	dek, err := unwrapEnvironmentKey(ctx, s.provider, key)
	if err != nil {
		slog.ErrorContext(ctx, "failed to unwrap environment key", "environmentId", environmentID, "error", err)
		return genDb.EnvironmentKey{}, nil, keyProviderUnavailable(err)
	}
	return key, dek, nil
}

func unwrapEnvironmentKey(ctx context.Context, provider secretkeys.Provider, key genDb.EnvironmentKey) ([]byte, error) {
	aad := secretkeys.DEKAAD(key.EnvironmentID.String())
	wrapped := secretkeys.WrappedKey{Provider: key.Provider, KeyID: key.KekID, Bytes: key.WrappedDek}
	return provider.Unwrap(ctx, wrapped, aad)
}

func (s *SecretServer) createEnvironmentKey(
	ctx context.Context,
	environmentID uuid.UUID,
	aad []byte,
) (genDb.EnvironmentKey, error) {
	dek, err := secretkeys.NewDEK()
	if err != nil {
		return genDb.EnvironmentKey{}, fmt.Errorf("generate a data key: %w", err)
	}
	defer secretkeys.Zero(dek)
	wrapped, err := s.provider.Wrap(ctx, dek, aad)
	if err != nil {
		slog.ErrorContext(ctx, "failed to wrap a data key", "environmentId", environmentID, "error", err)
		return genDb.EnvironmentKey{}, keyProviderUnavailable(err)
	}
	key, err := s.queries.InsertEnvironmentKey(ctx, genDb.InsertEnvironmentKeyParams{
		EnvironmentID: environmentID,
		Provider:      wrapped.Provider,
		KekID:         wrapped.KeyID,
		WrappedDek:    wrapped.Bytes,
		FormatVersion: secretFormatVersion,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		key, err = s.queries.GetEnvironmentKey(ctx, environmentID)
	}
	if err != nil {
		return genDb.EnvironmentKey{}, fmt.Errorf("store environment %s key: %w", environmentID, err)
	}
	return key, nil
}

// keyProviderUnavailable reports a key provider failure the client can retry; err stays private.
func keyProviderUnavailable(err error) *connect.Error {
	return connect.NewError(connect.CodeUnavailable, ErrKeyProvider.Error()).WithCause(err)
}
