package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	previewv1 "github.com/team-loco/loco/gen/go/loco/preview/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

// defaultPreviewTTL is how long a preview lives after it was last created or refreshed when
// its file's previews block sets no ttlHours.
const defaultPreviewTTL = 72 * time.Hour

// refSlugHashLength is how many hex digits of the ref's hash a branch preview's slug keeps.
const refSlugHashLength = 6

var (
	errNoPreviews = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the file has no previews block naming the environment previews copy",
	)
	errPreviewBase = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"previews.base must name a standard environment of the workspace",
	)
	errNotPreview = rpcerr.NewCoded(connect.CodeFailedPrecondition, "the environment is not a preview")
)

// PreviewServer implements the PreviewService.
type PreviewServer struct {
	db      *pgxpool.Pool
	queries genDb.Querier
	authz   *authz.Authorizer
	counts  *configv1.CountLimits
	secrets *SecretServer
}

// NewPreviewServer creates a PreviewServer; secrets copies the base environment's secrets.
func NewPreviewServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	counts *configv1.CountLimits,
	secrets *SecretServer,
) *PreviewServer {
	return &PreviewServer{db: db, queries: queries, authz: authz.New(queries), counts: counts, secrets: secrets}
}

// refPreviewSlug is the slug of the preview of a branch or tag: ref- and the first hex digits of
// the ref's hash, so the same ref always names the same preview.
func refPreviewSlug(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return "ref-" + hex.EncodeToString(sum[:])[:refSlugHashLength]
}

// CreatePreview makes or refreshes the preview of a ref.
func (s *PreviewServer) CreatePreview(
	ctx context.Context,
	req *previewv1.CreatePreviewRequest,
) (*previewv1.CreatePreviewResponse, error) {
	workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.CreateEnvironment, workspaceID)); err != nil {
		return nil, err
	}
	file, err := locofile.Parse(req.GetFile())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidLocofile).WithCause(err)
	}
	if file.Previews == nil {
		return nil, errNoPreviews
	}
	env, preview, base, err := s.ensurePreview(ctx, previewTarget{
		workspaceID: workspaceID,
		settings:    file.Previews,
		slug:        refPreviewSlug(req.GetRef()),
		ref:         req.GetRef(),
		createdBy:   p.ActorID,
	})
	if err != nil {
		return nil, err
	}
	return &previewv1.CreatePreviewResponse{Preview: previewToProto(preview, env.Slug, base.Slug)}, nil
}

// previewTarget is the preview ensurePreview makes or refreshes: its workspace, the file's
// previews settings, its slug, and the ref, and for a pull request the repository and number, it
// deploys.
type previewTarget struct {
	workspaceID uuid.UUID
	settings    *locofile.Previews
	slug        string
	ref         string
	repository  string
	pullRequest *int32
	createdBy   uuid.UUID
}

// sameAs reports whether preview is the target's: the same pull request, whatever its branch is
// called now, or for a preview from the CLI the same ref.
func (t previewTarget) sameAs(preview genDb.PreviewEnvironment) bool {
	return previewOf(t.repository, t.pullRequest, t.ref) ==
		previewOf(preview.Repository, preview.PullRequest, preview.GitRef)
}

// previewOf names what a preview deploys: a pull request, or the ref of a preview from the CLI.
func previewOf(repository string, pullRequest *int32, ref string) string {
	if pullRequest == nil {
		return "ref " + ref
	}
	return pullRequestKey(repository, *pullRequest)
}

// ensurePreview makes the target's preview, or refreshes the one that exists, and copies the
// listed secrets of its base into it. It returns the preview's environment and row, and its base.
func (s *PreviewServer) ensurePreview(
	ctx context.Context,
	t previewTarget,
) (genDb.Environment, genDb.PreviewEnvironment, genDb.Environment, error) {
	var env genDb.Environment
	var preview genDb.PreviewEnvironment
	base, err := s.queries.GetEnvironmentBySlug(ctx, genDb.GetEnvironmentBySlugParams{
		WorkspaceID: t.workspaceID, Slug: t.settings.Base,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return env, preview, base, errPreviewBase.Detail("%s", t.settings.Base)
	}
	if err != nil {
		return env, preview, base, fmt.Errorf("get base environment: %w", err)
	}
	if isPreview(base) {
		return env, preview, base, errPreviewBase.Detail("%s", t.settings.Base)
	}
	// Read before the preview exists, so a secret the base lacks makes no preview.
	values, err := s.secrets.readSecrets(ctx, base, t.settings.Secrets)
	if err != nil {
		return env, preview, base, err
	}
	ttl := defaultPreviewTTL
	if hours := t.settings.TTLHours; hours != nil {
		ttl = time.Duration(*hours) * time.Hour
	}
	expiresAt := time.Now().Add(ttl)

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if lockErr := lockWorkspaceEnvironments(ctx, qtx, t.workspaceID); lockErr != nil {
			return lockErr
		}
		// The base may have been deleted since it was read; the lock now keeps it.
		if _, baseErr := qtx.GetEnvironmentByID(ctx, base.ID); errors.Is(baseErr, pgx.ErrNoRows) {
			return errPreviewBase.Detail("%s", base.Slug)
		} else if baseErr != nil {
			return fmt.Errorf("get base environment: %w", baseErr)
		}
		existing, getErr := qtx.GetEnvironmentBySlug(ctx, genDb.GetEnvironmentBySlugParams{
			WorkspaceID: t.workspaceID, Slug: t.slug,
		})
		if getErr == nil {
			env = existing
			return refreshPreview(ctx, qtx, env, base, t, expiresAt, &preview)
		}
		if !errors.Is(getErr, pgx.ErrNoRows) {
			return fmt.Errorf("get preview environment: %w", getErr)
		}
		if limitErr := checkWorkspaceLimit(
			ctx, qtx, s.counts, limits.PreviewsPerWorkspace, t.workspaceID, qtx.CountWorkspacePreviews,
		); limitErr != nil {
			return limitErr
		}
		created, createErr := qtx.CreatePreviewEnvironment(ctx, genDb.CreatePreviewEnvironmentParams{
			WorkspaceID: t.workspaceID, Slug: t.slug, Name: t.slug, CreatedBy: t.createdBy,
		})
		if keyErr := environmentKeyConflict(createErr, t.slug, t.slug); keyErr != nil {
			return keyErr
		}
		if createErr != nil {
			return fmt.Errorf("insert preview environment: %w", createErr)
		}
		env = created
		preview, createErr = qtx.InsertPreview(ctx, genDb.InsertPreviewParams{
			EnvironmentID:     env.ID,
			WorkspaceID:       t.workspaceID,
			BaseEnvironmentID: base.ID,
			Repository:        t.repository,
			GitRef:            t.ref,
			PullRequest:       t.pullRequest,
			ExpiresAt:         expiresAt,
		})
		if createErr != nil {
			return fmt.Errorf("insert preview: %w", createErr)
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:          audit.EnvironmentCreated,
			EnvironmentID: new(env.ID),
			WorkspaceID:   new(t.workspaceID),
			Target:        audit.Target{Type: events.SubjectEnvironment, ID: new(env.ID)},
			Data:          map[string]any{events.FieldName: env.Name, events.FieldExpiresAt: expiresAt},
		})
	})
	if err != nil {
		return env, preview, base, err
	}
	if err = s.secrets.writeSecretValues(ctx, env, values); err != nil {
		return env, preview, base, err
	}
	return env, preview, base, s.secrets.deleteSecretsExcept(ctx, env, t.settings.Secrets)
}

// refreshPreview points the existing preview of t at base and moves its expiry to expiresAt
// unless it is later already.
// Another ref's preview that holds the slug, from a ref whose hash is the same or a pull request
// of another repository with the same number, is refused rather than deployed over.
func refreshPreview(
	ctx context.Context,
	qtx *genDb.Queries,
	env, base genDb.Environment,
	t previewTarget,
	expiresAt time.Time,
	preview *genDb.PreviewEnvironment,
) error {
	if !isPreview(env) {
		return errStandardHoldsPreviewSlug.Detail("%s", env.Slug)
	}
	before, err := qtx.GetPreview(ctx, env.ID)
	if err != nil {
		return fmt.Errorf("get preview: %w", err)
	}
	if !t.sameAs(before) {
		return errPreviewSlugTaken.Detail("%s is the preview of %s", env.Slug, cmp.Or(before.Repository, before.GitRef))
	}
	*preview, err = qtx.RefreshPreview(ctx, genDb.RefreshPreviewParams{
		EnvironmentID: env.ID, BaseEnvironmentID: base.ID, GitRef: t.ref, ExpiresAt: expiresAt,
	})
	if err != nil {
		return fmt.Errorf("refresh preview: %w", err)
	}
	return recordExpiry(ctx, qtx, env, before.ExpiresAt, preview.ExpiresAt)
}

// ListPreviews lists a workspace's previews.
func (s *PreviewServer) ListPreviews(
	ctx context.Context,
	req *previewv1.ListPreviewsRequest,
) (*previewv1.ListPreviewsResponse, error) {
	workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.ListEnvironments, workspaceID)); err != nil {
		return nil, err
	}
	rows, err := s.queries.ListWorkspacePreviews(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list previews: %w", err)
	}
	previews := make([]*previewv1.Preview, 0, len(rows))
	for _, row := range rows {
		previews = append(previews, previewToProto(row.PreviewEnvironment, row.Slug, row.BaseSlug))
	}
	return &previewv1.ListPreviewsResponse{Previews: previews}, nil
}

// ExtendPreview moves a preview's expiry later.
func (s *PreviewServer) ExtendPreview(
	ctx context.Context,
	req *previewv1.ExtendPreviewRequest,
) (*previewv1.ExtendPreviewResponse, error) {
	environmentID, err := parseID("environment_id", req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	env, err := visibleEnvironment(ctx, s.queries, s.authz, environmentID, actions.UpdateEnvironment)
	if err != nil {
		return nil, err
	}
	if !isPreview(env) {
		return nil, errNotPreview
	}
	var preview genDb.PreviewEnvironment
	var baseSlug string
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		// The expiry sweeper holds this lock while it reads the expiry and tears the preview down.
		if _, lockErr := lockEnvironment(ctx, qtx, env.ID); lockErr != nil {
			return lockErr
		}
		before, getErr := qtx.GetPreview(ctx, env.ID)
		if errors.Is(getErr, pgx.ErrNoRows) {
			return ErrEnvironmentNotFound
		}
		if getErr != nil {
			return fmt.Errorf("get preview: %w", getErr)
		}
		var extendErr error
		preview, extendErr = qtx.ExtendPreview(ctx, genDb.ExtendPreviewParams{
			EnvironmentID: env.ID,
			ExpiresAt:     time.Now().Add(time.Duration(req.GetHours()) * time.Hour),
		})
		if extendErr != nil {
			return fmt.Errorf("extend preview: %w", extendErr)
		}
		base, baseErr := qtx.GetEnvironmentByID(ctx, preview.BaseEnvironmentID)
		if baseErr != nil {
			return fmt.Errorf("get base environment: %w", baseErr)
		}
		baseSlug = base.Slug
		return recordExpiry(ctx, qtx, env, before.ExpiresAt, preview.ExpiresAt)
	})
	if err != nil {
		return nil, err
	}
	return &previewv1.ExtendPreviewResponse{Preview: previewToProto(preview, env.Slug, baseSlug)}, nil
}

// recordExpiry audits a change of a preview's expiry.
func recordExpiry(ctx context.Context, qtx *genDb.Queries, env genDb.Environment, before, after time.Time) error {
	return audit.Record(ctx, qtx, audit.Action{
		Name:          audit.EnvironmentUpdated,
		EnvironmentID: new(env.ID),
		WorkspaceID:   new(env.WorkspaceID),
		Target:        audit.Target{Type: events.SubjectEnvironment, ID: new(env.ID), Name: env.Name},
		Changes:       map[string]audit.Change{events.FieldExpiresAt: {Before: before, After: after}},
		Data:          map[string]any{events.FieldName: env.Name},
	})
}

func previewToProto(preview genDb.PreviewEnvironment, slug, baseSlug string) *previewv1.Preview {
	return &previewv1.Preview{
		EnvironmentId:     preview.EnvironmentID.String(),
		Slug:              slug,
		BaseEnvironmentId: preview.BaseEnvironmentID.String(),
		BaseSlug:          baseSlug,
		Repository:        preview.Repository,
		Ref:               preview.GitRef,
		PullRequest:       preview.PullRequest,
		ExpiresAt:         timestamppb.New(preview.ExpiresAt),
		CreatedAt:         timestamppb.New(preview.CreatedAt),
	}
}

// readSecrets returns the values of the named secrets of env. A name env does not hold fails it.
func (s *SecretServer) readSecrets(
	ctx context.Context,
	env genDb.Environment,
	names []string,
) (map[string]string, error) {
	values := make(map[string]string, len(names))
	if len(names) == 0 {
		return values, nil
	}
	for _, name := range names {
		if strings.HasPrefix(name, bucketSecretPrefix) {
			return nil, errSecretPrefixReserved.Detail("%s", name)
		}
	}
	_, dek, err := environmentDEK(ctx, s.queries, s.provider, env.ID)
	if err != nil {
		return nil, err
	}
	defer secretkeys.Zero(dek)
	rows, err := s.queries.ListSecretCiphertexts(ctx, genDb.ListSecretCiphertextsParams{
		EnvironmentID: env.ID, Names: names,
	})
	if err != nil {
		return nil, fmt.Errorf("list secret ciphertexts: %w", err)
	}
	for _, row := range rows {
		plaintext, openErr := openSecret(dek, secretTarget{env: env}, row)
		if openErr != nil {
			return nil, openErr
		}
		values[row.Name] = string(plaintext)
		secretkeys.Zero(plaintext)
	}
	for _, name := range names {
		if _, found := values[name]; !found {
			return nil, errPreviewSecretMissing.Detail("%s", name)
		}
	}
	return values, nil
}

// writeSecretValues sets values in env, each encrypted under env's key.
func (s *SecretServer) writeSecretValues(ctx context.Context, env genDb.Environment, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(values))
	for range setSecretsAttempts {
		_, err := s.setSecretsOnce(ctx, secretTarget{env: env}, names, values)
		if !errors.Is(err, errKeyChanged) {
			return err
		}
	}
	return rpcerr.New(connect.CodeAborted, ErrSecretKeyChanging)
}

// deleteSecretsExcept deletes env's own secrets whose names are not in keep.
func (s *SecretServer) deleteSecretsExcept(ctx context.Context, env genDb.Environment, keep []string) error {
	target := secretTarget{env: env}
	return withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		_, revision, err := s.lockTarget(ctx, qtx, target)
		if errors.Is(err, pgx.ErrNoRows) {
			// An environment without a key holds no secrets.
			return nil
		}
		if err != nil {
			return err
		}
		deleted, err := qtx.DeleteSecretsExcept(ctx, genDb.DeleteSecretsExceptParams{
			EnvironmentID: env.ID, Keep: append([]string{}, keep...),
		})
		if err != nil {
			return fmt.Errorf("delete unlisted secrets: %w", err)
		}
		if len(deleted) == 0 {
			return nil
		}
		if err = bumpEnvironmentRevision(ctx, qtx, env.ID); err != nil {
			return err
		}
		slices.Sort(deleted)
		return audit.Record(ctx, qtx, target.action(audit.SecretDeleted, deleted, revision+1))
	})
}

var errPreviewSlugTaken = rpcerr.NewCoded(
	connect.CodeAlreadyExists,
	"another ref's preview has the same name; deploy this ref's preview after deleting that one",
)

var errStandardHoldsPreviewSlug = rpcerr.NewCoded(
	connect.CodeAlreadyExists,
	"a standard environment of the workspace has the preview's slug",
)

var errPreviewDomain = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"a preview environment takes its domains from its base environment through loco.yaml",
)

var errPreviewSecretMissing = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"previews.secrets names a secret the base environment does not have",
)
