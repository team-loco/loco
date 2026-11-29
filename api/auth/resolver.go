package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
)

var ErrResolve = errors.New("could not resolve the signed-in user")

type ClaimedOrg struct {
	OrgID       uuid.UUID
	OrgName     string
	InviterName string
}

type Resolver struct {
	pool                   *pgxpool.Pool
	queries                *genDb.Queries
	policy                 SignupPolicy
	systemRoles            SystemRoles
	counts                 *configv1.CountLimits
	lastUsedUpdateInterval time.Duration
}

type ResolverOption func(*Resolver)

// WithSystemRoles gives the first verified sign-in with each listed email its installation role.
func WithSystemRoles(roles SystemRoles) ResolverOption {
	return func(r *Resolver) {
		r.systemRoles = roles
	}
}

// NewResolver creates a Resolver; counts caps the members an invitation claim may add.
func NewResolver(
	pool *pgxpool.Pool,
	policy SignupPolicy,
	counts *configv1.CountLimits,
	lastUsedUpdateInterval time.Duration,
	opts ...ResolverOption,
) *Resolver {
	r := &Resolver{
		pool:                   pool,
		queries:                genDb.New(pool),
		policy:                 policy,
		counts:                 counts,
		lastUsedUpdateInterval: lastUsedUpdateInterval,
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

func (r *Resolver) Resolve(ctx context.Context, id Identity) (genDb.User, []ClaimedOrg, error) {
	user, claimed, err := r.existing(ctx, id)
	if err == nil {
		return user, claimed, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return genDb.User{}, nil, err
	}

	user, claimed, err = r.provision(ctx, id)
	if !isUniqueViolation(err) && !errors.Is(err, ErrEmailTaken) {
		return user, claimed, err
	}
	// A concurrent sign-in of this identity may have created the account since the lookup above.
	user, claimed, err = r.existing(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.User{}, nil, ErrEmailTaken
	}
	return user, claimed, err
}

func (r *Resolver) existing(ctx context.Context, id Identity) (genDb.User, []ClaimedOrg, error) {
	row, err := r.queries.GetUserByIdentity(ctx, genDb.GetUserByIdentityParams{
		Issuer:  id.Issuer,
		Subject: id.Subject,
	})
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return genDb.User{}, nil, fmt.Errorf("%w: look up identity: %w", ErrResolve, err)
		}
		return genDb.User{}, nil, err
	}
	user := row.User
	email := nullableString(id.Email)
	storedVerified := row.Identity.EmailVerified && row.Identity.Email != nil && *row.Identity.Email == id.Email
	if id.EmailVerified && email != nil && !storedVerified {
		user, err = r.recordVerifiedEmail(ctx, user, id)
		if err != nil {
			return genDb.User{}, nil, err
		}
	} else if time.Since(row.Identity.LastLoginAt) >= r.lastUsedUpdateInterval ||
		row.Identity.EmailVerified != id.EmailVerified || !equalEmail(row.Identity.Email, email) {
		if touchErr := r.queries.TouchIdentity(ctx, genDb.TouchIdentityParams{
			Issuer:        id.Issuer,
			Subject:       id.Subject,
			Email:         email,
			EmailVerified: id.EmailVerified,
		}); touchErr != nil {
			slog.WarnContext(ctx, "failed to record identity login", "userId", user.ID, "error", touchErr)
		}
	}
	if !id.EmailVerified || email == nil {
		return user, nil, nil
	}
	if claimErr := r.claimSystemRoleOnSignIn(ctx, user, id); claimErr != nil {
		return genDb.User{}, nil, claimErr
	}
	claimed, err := r.claimOpenInvitations(ctx, user, id.Email)
	if err != nil {
		return genDb.User{}, nil, err
	}
	return user, claimed, nil
}

func (r *Resolver) claimOpenInvitations(ctx context.Context, user genDb.User, email string) ([]ClaimedOrg, error) {
	invitations, err := r.queries.ListOpenInvitationsForEmail(ctx, email)
	if err != nil {
		return nil, fmt.Errorf("%w: look up invitations for user %s: %w", ErrResolve, user.ID, err)
	}
	if len(invitations) == 0 {
		return nil, nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: begin transaction: %w", ErrResolve, err)
	}
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			slog.WarnContext(ctx, "failed to roll back invitation claim", "error", rbErr)
		}
	}()
	claimed, claimErr := claimInvitations(ctx, r.queries.WithTx(tx), r.counts, user, invitations)
	if claimErr != nil {
		return nil, fmt.Errorf("%w: claim invitations for user %s: %w", ErrResolve, user.ID, claimErr)
	}
	if commitErr := tx.Commit(ctx); commitErr != nil {
		return nil, fmt.Errorf("%w: commit invitation claim for user %s: %w", ErrResolve, user.ID, commitErr)
	}
	return claimed, nil
}

func claimInvitations(
	ctx context.Context,
	qtx *genDb.Queries,
	counts *configv1.CountLimits,
	user genDb.User,
	invitations []genDb.Invitation,
) ([]ClaimedOrg, error) {
	var lockErr error
	user, lockErr = lockActiveUser(ctx, qtx, user.ID)
	if lockErr != nil {
		return nil, lockErr
	}
	invitations = slices.Clone(invitations)
	slices.SortFunc(invitations, func(a, b genDb.Invitation) int { return slices.Compare(a.OrgID[:], b.OrgID[:]) })
	var claimedOrgs []ClaimedOrg
	for _, invitation := range invitations {
		full, err := orgFull(ctx, qtx, counts, invitation.OrgID)
		if err != nil {
			return nil, err
		}
		if full {
			// The invitation stays open: the user joins once a member leaves or the limit rises.
			slog.WarnContext(ctx, "organization is at its member limit; invitation left open",
				"org_id", invitation.OrgID, "invitation_id", invitation.ID)
			continue
		}
		claimed, err := qtx.ClaimInvitation(ctx, genDb.ClaimInvitationParams{ID: invitation.ID, UserID: user.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("claim invitation %s: %w", invitation.ID, err)
		}
		roleScopes := authz.OrgRoleScopes(claimed.OrgID, claimed.Role)
		if scopeErr := authz.ApplyRoles(ctx, qtx, user.ID, roleScopes, nil); scopeErr != nil {
			return nil, fmt.Errorf("grant role for invitation %s: %w", claimed.ID, scopeErr)
		}
		if eventErr := audit.RecordUser(ctx, qtx, user.ID, genDb.CredentialTypeSession, audit.Action{
			Name:   audit.OrgMemberAdded,
			OrgID:  new(claimed.OrgID),
			Target: audit.Target{Type: events.SubjectUser, ID: new(user.ID), Name: user.Email},
		}); eventErr != nil {
			return nil, fmt.Errorf("record member added for invitation %s: %w", claimed.ID, eventErr)
		}
		if eventErr := audit.RecordUser(ctx, qtx, user.ID, genDb.CredentialTypeSession, audit.Action{
			Name:   audit.InvitationClaimed,
			OrgID:  new(claimed.OrgID),
			Target: audit.Target{Type: events.SubjectInvitation, ID: new(claimed.ID), Name: claimed.Email},
			Data:   map[string]any{events.FieldEmail: claimed.Email},
		}); eventErr != nil {
			return nil, fmt.Errorf("record invitation %s claimed: %w", claimed.ID, eventErr)
		}
		details, detailsErr := qtx.GetInvitationClaimDetails(ctx, claimed.ID)
		if detailsErr != nil {
			return nil, fmt.Errorf("load invitation %s details: %w", claimed.ID, detailsErr)
		}
		claimedOrgs = append(claimedOrgs, ClaimedOrg{
			OrgID:       claimed.OrgID,
			OrgName:     details.OrgName,
			InviterName: details.InviterName,
		})
	}
	return claimedOrgs, nil
}

// orgFull locks the organization's membership and reports whether it is at its member limit.
func orgFull(ctx context.Context, qtx *genDb.Queries, counts *configv1.CountLimits, orgID uuid.UUID) (bool, error) {
	if _, err := qtx.LockOrgForMembership(ctx, orgID); err != nil {
		return false, fmt.Errorf("lock organization %s: %w", orgID, err)
	}
	effective, err := limits.ForOrg(ctx, qtx, counts, orgID)
	if err != nil {
		return false, err
	}
	members, err := qtx.CountOrgMembers(ctx, orgID)
	if err != nil {
		return false, fmt.Errorf("count members of organization %s: %w", orgID, err)
	}
	return limits.MembersPerOrg.Check(effective, members, 1) != nil, nil
}

func (r *Resolver) recordVerifiedEmail(ctx context.Context, user genDb.User, id Identity) (genDb.User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return genDb.User{}, fmt.Errorf("%w: begin transaction: %w", ErrResolve, err)
	}
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			slog.WarnContext(ctx, "failed to roll back email verification", "error", rbErr)
		}
	}()
	qtx := r.queries.WithTx(tx)
	user, err = lockActiveUser(ctx, qtx, user.ID)
	if err != nil {
		return genDb.User{}, err
	}
	if touchErr := qtx.TouchIdentity(ctx, genDb.TouchIdentityParams{
		Issuer:        id.Issuer,
		Subject:       id.Subject,
		Email:         &id.Email,
		EmailVerified: true,
	}); touchErr != nil {
		return genDb.User{}, fmt.Errorf("%w: record the verified email for user %s: %w", ErrResolve, user.ID, touchErr)
	}
	user, err = moveAccountEmail(ctx, qtx, user, id.Email)
	if err != nil {
		return genDb.User{}, err
	}
	if commitErr := tx.Commit(ctx); commitErr != nil {
		return genDb.User{}, fmt.Errorf("%w: commit the verified email for user %s: %w", ErrResolve, user.ID, commitErr)
	}
	return user, nil
}

func moveAccountEmail(ctx context.Context, qtx *genDb.Queries, user genDb.User, email string) (genDb.User, error) {
	if user.Email == email {
		return user, nil
	}
	holder, err := qtx.GetUserByEmail(ctx, email)
	if err == nil {
		slog.WarnContext(ctx, "kept the account email: the identity's new verified address belongs to another user",
			"userId", user.ID, "otherUserId", holder.ID)
		return user, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return genDb.User{}, fmt.Errorf("%w: look up user by email for user %s: %w", ErrResolve, user.ID, err)
	}
	moved, err := qtx.MoveAccountEmail(ctx, genDb.MoveAccountEmailParams{UserID: user.ID, Email: email})
	if errors.Is(err, pgx.ErrNoRows) {
		return user, nil
	}
	if err != nil {
		return genDb.User{}, fmt.Errorf("%w: move the account email for user %s: %w", ErrResolve, user.ID, err)
	}
	if err := audit.RecordUser(ctx, qtx, user.ID, genDb.CredentialTypeSession, audit.Action{
		Name:    audit.UserUpdated,
		Target:  audit.Target{Type: events.SubjectUser, ID: new(user.ID), Name: email},
		Changes: map[string]audit.Change{events.FieldEmail: {Before: user.Email, After: email}},
		Data:    map[string]any{events.FieldEmail: email},
	}); err != nil {
		return genDb.User{}, fmt.Errorf("%w: record the account email change for user %s: %w", ErrResolve, user.ID, err)
	}
	slog.InfoContext(ctx, "moved the account email to the identity's verified address", "userId", user.ID)
	return moved, nil
}

func (r *Resolver) provision(ctx context.Context, id Identity) (genDb.User, []ClaimedOrg, error) {
	if id.Email == "" {
		return genDb.User{}, nil, ErrEmailMissing
	}
	if !id.EmailVerified {
		return genDb.User{}, nil, ErrEmailUnverified
	}

	policyErr := r.policy.Check()
	if policyErr != nil && r.systemRoles.roleOf(id.Email) == "" {
		return genDb.User{}, nil, policyErr
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return genDb.User{}, nil, fmt.Errorf("%w: begin transaction: %w", ErrResolve, err)
	}
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			slog.WarnContext(ctx, "failed to roll back provisioning", "error", rbErr)
		}
	}()
	qtx := r.queries.WithTx(tx)

	invitations, err := qtx.ListOpenInvitationsForEmail(ctx, id.Email)
	if err != nil {
		return genDb.User{}, nil, fmt.Errorf("%w: look up invitations: %w", ErrResolve, err)
	}

	// Each account signs in through the one identity that created it.
	_, err = qtx.GetUserByEmail(ctx, id.Email)
	if err == nil {
		return genDb.User{}, nil, ErrEmailTaken
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return genDb.User{}, nil, fmt.Errorf("%w: look up user by email: %w", ErrResolve, err)
	}
	user, err := createUser(ctx, qtx, id)
	if err != nil {
		return genDb.User{}, nil, err
	}
	if err = audit.RecordUser(ctx, qtx, user.ID, genDb.CredentialTypeSession, audit.Action{
		Name:   audit.UserCreated,
		Target: audit.Target{Type: events.SubjectUser, ID: new(user.ID), Name: id.Email},
		Data:   map[string]any{events.FieldIssuer: id.Issuer, events.FieldEmail: id.Email},
	}); err != nil {
		return genDb.User{}, nil, fmt.Errorf("%w: record identity event: %w", ErrResolve, err)
	}
	claimedRole, err := r.claimSystemRole(ctx, qtx, user, id)
	if err != nil {
		return genDb.User{}, nil, err
	}
	// Closed signup still lets a listed email create its account to claim the entry.
	if policyErr != nil && !claimedRole {
		return genDb.User{}, nil, policyErr
	}

	if _, err := qtx.CreateIdentity(ctx, genDb.CreateIdentityParams{
		UserID:        user.ID,
		Issuer:        id.Issuer,
		Subject:       id.Subject,
		Email:         nullableString(id.Email),
		EmailVerified: id.EmailVerified,
	}); err != nil {
		if isUniqueViolation(err) {
			return genDb.User{}, nil, err
		}
		return genDb.User{}, nil, fmt.Errorf("%w: create identity for user %s: %w", ErrResolve, user.ID, err)
	}

	claimed, claimErr := claimInvitations(ctx, qtx, r.counts, user, invitations)
	if claimErr != nil {
		return genDb.User{}, nil, fmt.Errorf("%w: claim invitations for user %s: %w", ErrResolve, user.ID, claimErr)
	}

	if err := tx.Commit(ctx); err != nil {
		if isUniqueViolation(err) {
			return genDb.User{}, nil, err
		}
		return genDb.User{}, nil, fmt.Errorf("%w: commit provisioning: %w", ErrResolve, err)
	}
	slog.InfoContext(ctx, "provisioned identity", "userId", user.ID, "issuer", id.Issuer)
	return user, claimed, nil
}

func createUser(ctx context.Context, qtx *genDb.Queries, id Identity) (genDb.User, error) {
	user, err := qtx.CreateUser(ctx, genDb.CreateUserParams{
		Email:     id.Email,
		Name:      nullableString(id.Name),
		AvatarUrl: nullableString(id.AvatarURL),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return genDb.User{}, err
		}
		return genDb.User{}, fmt.Errorf("%w: create user: %w", ErrResolve, err)
	}
	for _, scope := range []genDb.Scope{genDb.ScopeRead, genDb.ScopeWrite, genDb.ScopeAdmin} {
		if err := qtx.AddUserScope(ctx, genDb.AddUserScopeParams{
			UserID:     user.ID,
			EntityType: genDb.EntityTypeUser,
			EntityID:   user.ID,
			Scope:      scope,
		}); err != nil {
			return genDb.User{}, fmt.Errorf("%w: grant user scope for user %s: %w", ErrResolve, user.ID, err)
		}
	}
	return user, nil
}

func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func equalEmail(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}
