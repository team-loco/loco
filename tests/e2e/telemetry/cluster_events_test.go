package telemetry

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

func TestClusterEventHistorySearchAndSystemRead(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	name := "cluster-events-" + platform.RandomHex(4)
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, locofile.File{
		Partial: name, Services: map[string]locofile.Service{name: platform.ImageService(p.PublicImage)},
	})
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resource := w.ResourceID(t, name)
	web := p.Clients(p.ProviderToken(t, "cluster-events-reader@test.local"))
	code, err := platform.ApproveCLILogin(t.Context(), web)
	if err != nil {
		t.Fatal(err)
	}
	exchanged, err := p.Clients("").Auth.ExchangeCLICode(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	reader := p.Clients(exchanged.GetTokens().GetAccessToken())
	me, err := reader.User.WhoAmI(t.Context(), &userv1.WhoAmIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Admin.SystemRole.GrantSystemRole(t.Context(), &adminv1.GrantSystemRoleRequest{
		UserId: me.GetUser().GetId(), Role: adminv1.SystemRole_SYSTEM_ROLE_READ,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, revokeErr := p.Admin.SystemRole.RevokeSystemRole(context.Background(),
			&adminv1.RevokeSystemRoleRequest{UserId: me.GetUser().GetId()}); revokeErr != nil {
			t.Error(revokeErr)
		}
	})
	request := &adminv1.ListEventsRequest{ClusterId: p.ClusterID,
		Filter: &eventv1.EventFilter{Query: strings.ToUpper(name)}, IncludeTotalCount: true}
	platform.Eventually(
		t,
		telemetryTimeout,
		"deployment events through cluster-scoped search",
		func(ctx context.Context) error {
			response, readErr := reader.EventAdmin.ListEvents(ctx, request)
			if readErr != nil {
				return readErr
			}
			if len(response.GetEvents()) == 0 {
				return fmt.Errorf("no emitted deployment events for %s", name)
			}
			for _, event := range response.GetEvents() {
				if event.GetResourceId() != resource {
					return fmt.Errorf("unrelated resource event: %v", event)
				}
			}
			return nil
		},
	)
	request.ClusterId = uuid.NewString()
	other, err := reader.EventAdmin.ListEvents(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(other.GetEvents()) != 0 || other.GetTotalCount() != 0 {
		t.Fatalf("another cluster saw events: %v", other)
	}
	request.ClusterId = p.ClusterID
	request.Filter.Query = "no-match-" + uuid.NewString()
	missing, err := reader.EventAdmin.ListEvents(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing.GetEvents()) != 0 {
		t.Fatalf("search did not filter events: %v", missing)
	}
	if _, err = p.User.EventAdmin.ListEvents(
		t.Context(),
		request,
	); connect.CodeOf(
		err,
	) != connect.CodePermissionDenied {
		t.Fatalf("workspace owner without system read: %v", err)
	}
}
