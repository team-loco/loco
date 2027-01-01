package apps

import (
	"testing"

	"google.golang.org/protobuf/proto"

	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
)

func TestPreferencesFollowTheSignedInPerson(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const email = "preferences@test.local"
	person := inviteLifecycleUser(t, p.User, w.OrgID, email)
	grantLifecycleWorkspace(t, w.ID, person.id, "read")
	environments, err := person.session.Environment.ListEnvironments(t.Context(),
		&environmentv1.ListEnvironmentsRequest{WorkspaceId: w.ID})
	if err != nil || len(environments.GetEnvironments()) == 0 {
		t.Fatalf("list environments = %v, %v", environments, err)
	}
	environment := environments.GetEnvironments()[0].GetId()

	layout := &userv1.DashboardLayout{Widgets: []*userv1.DashboardWidget{{
		Id: "requests", X: 6, Width: 12, Height: 5, RangeSeconds: new(int32(3600)),
		Settings: &userv1.DashboardWidget_Requests{Requests: &userv1.RequestsWidget{}},
	}}}
	if _, err = person.session.User.UpdatePreferences(t.Context(), &userv1.UpdatePreferencesRequest{
		Account:       &userv1.AccountPreferences{ColorMode: userv1.ColorMode_COLOR_MODE_DARK.Enum()},
		EnvironmentId: environment,
		Environment:   &userv1.EnvironmentPreferences{Dashboard: layout},
	}); err != nil {
		t.Fatal(err)
	}

	// A second sign-in of the same person reads what the first saved.
	second := signInLifecycleUser(t, email)
	got, err := second.session.User.GetPreferences(
		t.Context(),
		&userv1.GetPreferencesRequest{EnvironmentId: environment},
	)
	if err != nil {
		t.Fatal(err)
	}
	if mode := got.GetAccount().GetColorMode(); mode != userv1.ColorMode_COLOR_MODE_DARK {
		t.Errorf("color mode = %v", mode)
	}
	if saved := got.GetEnvironment().GetDashboard(); !proto.Equal(saved, layout) {
		t.Errorf("dashboard = %v, want %v", saved, layout)
	}
}
