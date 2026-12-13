package apps

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
)

// TestCLIOrgMembersLimitsAndInvitations drives the org member, limits and invitation commands
// against the real API as the organization's only member.
func TestCLIOrgMembersLimitsAndInvitations(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	const invitee = "e2e-cli-org@example.com"
	// org runs a loco org subcommand against the tenant's organization.
	org := func(args ...string) string {
		t.Helper()
		return w.MustLoco(t, dir, append([]string{"org"}, append(args, "--org", w.OrgID)...)...).Stdout
	}

	var members orgv1.ListOrgMembersResponse
	memberJSON := org("member", "list", "-o", "json")
	if err := protojson.Unmarshal([]byte(memberJSON), &members); err != nil {
		t.Fatalf("org member list -o json=%q: %v", memberJSON, err)
	}
	if len(members.GetMembers()) != 1 || members.GetMembers()[0].GetUser().GetId() != p.UserID {
		t.Fatalf("org member list -o json = %v", members.GetMembers())
	}
	if text := org("member", "list"); !strings.Contains(text, "admin") {
		t.Errorf("org member list lacks the admin role:\n%s", text)
	}

	if text := org("limits"); !strings.Contains(text, "workspaces_per_org") {
		t.Errorf("org limits lacks workspaces_per_org:\n%s", text)
	}

	org("invitation", "create", invitee)
	list := org("invitation", "list")
	if !strings.Contains(list, invitee) {
		t.Fatalf("org invitation list lacks %q:\n%s", invitee, list)
	}
	var invitations orgv1.ListInvitationsResponse
	invitationJSON := org("invitation", "list", "-o", "json")
	err := protojson.Unmarshal([]byte(invitationJSON), &invitations)
	if err != nil || len(invitations.GetInvitations()) != 1 {
		t.Fatalf("org invitation list -o json=%q: %v", invitationJSON, err)
	}
	id := invitations.GetInvitations()[0].GetId()
	if text := org("invitation", "resend", id); !strings.Contains(text, "resent") {
		t.Errorf("org invitation resend output:\n%s", text)
	}
	org("invitation", "revoke", id)
	if text := org("invitation", "list"); strings.Contains(text, invitee) {
		t.Errorf("org invitation list still has %q after revoke:\n%s", invitee, text)
	}

	remove := []string{"org", "member", "remove", "nobody@example.com", "--yes", "--org", w.OrgID}
	if result := w.Loco(t.Context(), dir, nil, remove...); result.Err == nil {
		t.Error("org member remove of a stranger succeeded")
	}
}
