package service

import (
	"context"
	"errors"
	"fmt"
	netmail "net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/team-loco/loco/api/audit"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	ErrInvalidInviteEmail = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"email must be a plain address like name@example.com",
	)
	ErrAlreadyOrgMember = rpcerr.NewCoded(
		connect.CodeAlreadyExists,
		"that email already belongs to a member of the organization",
	)
	ErrInvitationExists = rpcerr.NewCoded(
		connect.CodeAlreadyExists,
		"that email already has an open invitation to the organization",
	)
	ErrInvitationNotFound = rpcerr.NewCoded(connect.CodeNotFound, "invitation not found")
	ErrInvitationClaimed  = rpcerr.NewCoded(connect.CodeFailedPrecondition, "invitation was already claimed")
	ErrInvitationNotOpen  = rpcerr.NewCoded(connect.CodeFailedPrecondition, "invitation is no longer open")
)

type InvitationConfig struct {
	TTL    time.Duration
	WebURL string
}

func (c InvitationConfig) link(email string) string {
	return strings.TrimSuffix(c.WebURL, "/") + "/login?login_hint=" + url.QueryEscape(email)
}

func (s *OrgServer) InviteOrgMember(
	ctx context.Context,
	req *orgv1.InviteOrgMemberRequest,
) (*orgv1.InviteOrgMemberResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.InviteOrgMember, orgID)); err != nil {
		return nil, err
	}
	address, err := netmail.ParseAddress(req.GetEmail())
	if err != nil || address.Name != "" || address.Address != strings.TrimSpace(req.GetEmail()) {
		return nil, ErrInvalidInviteEmail
	}
	email := strings.ToLower(address.Address)
	role := genDb.OrgRoleMember
	if req.GetRole() == orgv1.OrgRole_ORG_ROLE_ADMIN {
		role = genDb.OrgRoleAdmin
	}
	inviterID := p.UserID
	if inviterID == uuid.Nil {
		inviterID = p.ActorID
	}

	var result *orgv1.Invitation
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx)
		if lockErr != nil {
			return lockErr
		}
		if lockErr = lockOrgMembership(lockedCtx, qtx, orgID, actions.InviteOrgMember); lockErr != nil {
			return lockErr
		}
		isMember, memberErr := qtx.IsOrgMemberEmail(lockedCtx, genDb.IsOrgMemberEmailParams{OrgID: orgID, Email: email})
		if memberErr != nil {
			return fmt.Errorf("check organization membership: %w", memberErr)
		}
		if isMember {
			return ErrAlreadyOrgMember
		}
		if revokeErr := revokeExpiredInvitations(lockedCtx, qtx, orgID, email); revokeErr != nil {
			return revokeErr
		}
		if limitErr := s.checkInvitationLimits(lockedCtx, qtx, orgID); limitErr != nil {
			return limitErr
		}
		created, createErr := qtx.CreateInvitation(lockedCtx, genDb.CreateInvitationParams{
			OrgID:     orgID,
			Email:     email,
			Role:      role,
			InvitedBy: inviterID,
			ExpiresAt: time.Now().Add(s.invitations.TTL),
		})
		if isUniqueViolation(createErr, pgOpenInvitationUnique) {
			return ErrInvitationExists
		}
		if createErr != nil {
			return fmt.Errorf("insert invitation: %w", createErr)
		}
		var recordErr error
		result, recordErr = s.recordInvitationEvent(lockedCtx, qtx, created, audit.InvitationCreated)
		return recordErr
	})
	if err != nil {
		return nil, err
	}

	return &orgv1.InviteOrgMemberResponse{Invitation: result}, nil
}

// checkInvitationLimits refuses an invitation when the organization's open invitations or its
// members are at their limit, since the claim of one more could not add a member.
func (s *OrgServer) checkInvitationLimits(ctx context.Context, qtx *genDb.Queries, orgID uuid.UUID) error {
	effective, err := limits.ForOrg(ctx, qtx, s.counts, orgID)
	if err != nil {
		return err
	}
	open, err := qtx.CountOpenOrgInvitations(ctx, orgID)
	if err != nil {
		return fmt.Errorf("count invitations: %w", err)
	}
	if err = limits.InvitationsPerOrg.Check(effective, open, 1); err != nil {
		return err
	}
	members, err := qtx.CountOrgMembers(ctx, orgID)
	if err != nil {
		return fmt.Errorf("count members: %w", err)
	}
	return limits.MembersPerOrg.Check(effective, members, 1)
}

func revokeExpiredInvitations(ctx context.Context, qtx *genDb.Queries, orgID uuid.UUID, email string) error {
	expired, err := qtx.RevokeExpiredInvitations(ctx, genDb.RevokeExpiredInvitationsParams{OrgID: orgID, Email: email})
	if err != nil {
		return fmt.Errorf("revoke expired invitations: %w", err)
	}
	for _, invitation := range expired {
		if eventErr := audit.Record(ctx, qtx, audit.Action{
			Name:   audit.InvitationRevoked,
			OrgID:  new(invitation.OrgID),
			Target: audit.Target{Type: events.SubjectInvitation, ID: new(invitation.ID)},
			Data:   map[string]any{events.FieldEmail: invitation.Email},
		}); eventErr != nil {
			return eventErr
		}
	}
	return nil
}

func (s *OrgServer) ListInvitations(
	ctx context.Context,
	req *orgv1.ListInvitationsRequest,
) (*orgv1.ListInvitationsResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.ListInvitations, orgID); err != nil {
		return nil, err
	}
	pageSize := normalizePageSize(req.GetPageSize())
	cursor, cursorErr := decodePositionCursor(req.GetPageToken())
	if cursorErr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(cursorErr)
	}
	rows, err := s.queries.ListOrgInvitations(ctx, genDb.ListOrgInvitationsParams{
		OrgID:         orgID,
		Limit:         pageSize + 1,
		PageToken:     cursor.ID,
		PageCreatedAt: cursor.CreatedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("list invitations: %w", err)
	}
	rows, token := trimPage(rows, pageSize, func(i genDb.Invitation) (uuid.UUID, time.Time) {
		return i.ID, i.CreatedAt
	})
	inviters := map[uuid.UUID]genDb.User{}
	invitations := make([]*orgv1.Invitation, len(rows))
	for i, row := range rows {
		inviter, known := inviters[row.InvitedBy]
		if !known {
			inviter, err = invitationInviter(ctx, s.queries, row.InvitedBy)
			if err != nil {
				return nil, fmt.Errorf("get inviter: %w", err)
			}
			inviters[row.InvitedBy] = inviter
		}
		invitations[i] = s.invitationProto(row, inviter)
	}
	return &orgv1.ListInvitationsResponse{Invitations: invitations, NextPageToken: token}, nil
}

func (s *OrgServer) RevokeInvitation(
	ctx context.Context,
	req *orgv1.RevokeInvitationRequest,
) (*orgv1.RevokeInvitationResponse, error) {
	invitation, err := s.adminInvitation(ctx, actions.RevokeInvitation, req.GetId())
	if err != nil {
		return nil, err
	}
	if invitation.ClaimedAt != nil {
		return nil, ErrInvitationClaimed
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx)
		if lockErr != nil {
			return lockErr
		}
		if lockErr = lockOrgMembership(lockedCtx, qtx, invitation.OrgID, actions.RevokeInvitation); lockErr != nil {
			return lockErr
		}
		revoked, revokeErr := qtx.RevokeInvitation(lockedCtx, invitation.ID)
		if errors.Is(revokeErr, pgx.ErrNoRows) {
			return ErrInvitationNotOpen
		}
		if revokeErr != nil {
			return fmt.Errorf("revoke invitation: %w", revokeErr)
		}
		return audit.Record(lockedCtx, qtx, audit.Action{
			Name:   audit.InvitationRevoked,
			OrgID:  new(revoked.OrgID),
			Target: audit.Target{Type: events.SubjectInvitation, ID: new(revoked.ID)},
			Data:   map[string]any{events.FieldEmail: revoked.Email},
		})
	})
	if err != nil {
		return nil, err
	}
	return &orgv1.RevokeInvitationResponse{}, nil
}

func (s *OrgServer) ResendInvitation(
	ctx context.Context,
	req *orgv1.ResendInvitationRequest,
) (*orgv1.ResendInvitationResponse, error) {
	invitation, err := s.adminInvitation(ctx, actions.ResendInvitation, req.GetId())
	if err != nil {
		return nil, err
	}
	var result *orgv1.Invitation
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx)
		if lockErr != nil {
			return lockErr
		}
		if lockErr = lockOrgMembership(lockedCtx, qtx, invitation.OrgID, actions.ResendInvitation); lockErr != nil {
			return lockErr
		}
		extended, extendErr := qtx.ExtendInvitation(lockedCtx, genDb.ExtendInvitationParams{
			ID: invitation.ID, ExpiresAt: time.Now().Add(s.invitations.TTL),
		})
		if errors.Is(extendErr, pgx.ErrNoRows) {
			return ErrInvitationNotOpen
		}
		if extendErr != nil {
			return fmt.Errorf("extend invitation: %w", extendErr)
		}
		var recordErr error
		result, recordErr = s.recordInvitationEvent(lockedCtx, qtx, extended, audit.InvitationResent)
		return recordErr
	})
	if err != nil {
		return nil, err
	}
	return &orgv1.ResendInvitationResponse{Invitation: result}, nil
}

func (s *OrgServer) adminInvitation(ctx context.Context, action actions.Action, id string) (genDb.Invitation, error) {
	invitationID, err := parseID("invitation_id", id)
	if err != nil {
		return genDb.Invitation{}, err
	}
	invitation, err := s.queries.GetInvitation(ctx, invitationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Invitation{}, ErrInvitationNotFound
	}
	if err != nil {
		return genDb.Invitation{}, fmt.Errorf("get invitation: %w", err)
	}
	required := actions.New(action, invitation.OrgID)
	if authErr := authorizeVisible(ctx, s.authz, required, ErrInvitationNotFound); authErr != nil {
		return genDb.Invitation{}, authErr
	}
	return invitation, nil
}

func (s *OrgServer) recordInvitationEvent(
	ctx context.Context, qtx *genDb.Queries, invitation genDb.Invitation, eventType string,
) (*orgv1.Invitation, error) {
	org, err := qtx.GetOrgByID(ctx, invitation.OrgID)
	if err != nil {
		return nil, fmt.Errorf("get invitation organization: %w", err)
	}
	inviter, err := invitationInviter(ctx, qtx, invitation.InvitedBy)
	if err != nil {
		return nil, fmt.Errorf("get inviter: %w", err)
	}
	result := s.invitationProto(invitation, inviter)
	if err := audit.Record(ctx, qtx, audit.Action{
		Name:   eventType,
		OrgID:  new(invitation.OrgID),
		Target: audit.Target{Type: events.SubjectInvitation, ID: new(invitation.ID), Name: invitation.Email},
		Data: map[string]any{
			events.FieldEmail:        invitation.Email,
			events.FieldOrgName:      org.Name,
			events.FieldInviterName:  derefString(inviter.Name),
			events.FieldInviterEmail: inviter.Email,
			events.FieldExpiresAt:    invitation.ExpiresAt.UTC().Format(time.RFC3339),
			events.FieldLink:         result.GetLink(),
		},
	}); err != nil {
		return nil, err
	}
	return result, nil
}

func invitationInviter(ctx context.Context, q genDb.Querier, id uuid.UUID) (genDb.User, error) {
	user, err := q.GetUserByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.User{ID: id, Name: new("Unavailable inviter")}, nil
	}
	return user, err
}

func (s *OrgServer) invitationProto(invitation genDb.Invitation, inviter genDb.User) *orgv1.Invitation {
	role := orgv1.OrgRole_ORG_ROLE_MEMBER
	if invitation.Role == genDb.OrgRoleAdmin {
		role = orgv1.OrgRole_ORG_ROLE_ADMIN
	}
	return &orgv1.Invitation{
		Role:  role,
		Id:    invitation.ID.String(),
		OrgId: invitation.OrgID.String(),
		Email: invitation.Email,
		InvitedBy: &orgv1.User{
			Id: inviter.ID.String(), Email: inviter.Email, Name: derefString(inviter.Name),
			AvatarUrl: derefString(inviter.AvatarUrl),
		},
		CreatedAt: timestamppb.New(invitation.CreatedAt),
		ExpiresAt: timestamppb.New(invitation.ExpiresAt),
		Link:      s.invitations.link(invitation.Email),
	}
}
