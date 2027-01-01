package service

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	genDb "github.com/team-loco/loco/api/gen/db"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
)

func (o *membershipOrg) grantResource(t *testing.T, user membershipUser, resourceID uuid.UUID, scope genDb.Scope) {
	t.Helper()
	if err := o.api.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
		UserID: user.id, EntityType: genDb.EntityTypeResource, EntityID: resourceID, Scope: scope,
	}); err != nil {
		t.Fatalf("grant resource: %v", err)
	}
}

func (u membershipUser) preferences(
	t *testing.T, workspaceID, environmentID string,
) *userv1.GetPreferencesResponse {
	t.Helper()
	got, err := u.clients.User.GetPreferences(t.Context(), &userv1.GetPreferencesRequest{
		WorkspaceId: workspaceID, EnvironmentId: environmentID,
	})
	if err != nil {
		t.Fatalf("get preferences of %s: %v", u.subject, err)
	}
	return got
}

func (u membershipUser) updatePreferences(t *testing.T, req *userv1.UpdatePreferencesRequest) {
	t.Helper()
	if _, err := u.clients.User.UpdatePreferences(t.Context(), req); err != nil {
		t.Fatalf("update preferences of %s: %v", u.subject, err)
	}
}

func pinLogs(workspaceID string, queries ...string) *userv1.UpdatePreferencesRequest {
	return &userv1.UpdatePreferencesRequest{
		WorkspaceId: workspaceID,
		Workspace:   &userv1.WorkspacePreferences{PinnedLogs: &userv1.PinnedQueries{Queries: queries}},
	}
}

func saveWidgets(environmentID string, widgets ...*userv1.DashboardWidget) *userv1.UpdatePreferencesRequest {
	return &userv1.UpdatePreferencesRequest{
		EnvironmentId: environmentID,
		Environment:   &userv1.EnvironmentPreferences{Dashboard: &userv1.DashboardLayout{Widgets: widgets}},
	}
}

func cpuChart(id string, resourceID uuid.UUID) *userv1.DashboardWidget {
	return &userv1.DashboardWidget{
		Id: id, Width: 12, Height: 9, RangeSeconds: new(int32(3600)),
		Settings: &userv1.DashboardWidget_ResourceChart{ResourceChart: &userv1.ResourceChartWidget{
			ResourceId: resourceID.String(), Metric: userv1.ResourceMetric_RESOURCE_METRIC_CPU,
		}},
	}
}

func TestPreferencesReturnDefaultsUntilChanged(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()

	got := o.owner.preferences(t, o.shared, environment)
	want := &userv1.AccountPreferences{
		TimeDisplay:   userv1.TimeDisplay_TIME_DISPLAY_LOCAL.Enum(),
		ClockFormat:   userv1.ClockFormat_CLOCK_FORMAT_24_HOUR.Enum(),
		ColorMode:     userv1.ColorMode_COLOR_MODE_SYSTEM.Enum(),
		ColorTheme:    userv1.ColorTheme_COLOR_THEME_LOCO.Enum(),
		Sounds:        new(true),
		Toasts:        new(true),
		LogParsedJson: new(false),
		LogDetailView: userv1.LogDetailView_LOG_DETAIL_VIEW_ATTRIBUTES.Enum(),
		LogWrapJson:   new(true),
	}
	if !proto.Equal(got.GetAccount(), want) {
		t.Errorf("account defaults = %v, want %v", got.GetAccount(), want)
	}
	if pinned := got.GetWorkspace().GetPinnedLogs(); pinned == nil || len(pinned.GetQueries()) != 0 {
		t.Errorf("default pinned logs = %v, want an empty list", pinned)
	}
	widgets := got.GetEnvironment().GetDashboard().GetWidgets()
	ids := make([]string, len(widgets))
	places := make([][4]int32, len(widgets))
	for i, widget := range widgets {
		ids[i] = widget.GetId()
		places[i] = [4]int32{widget.GetX(), widget.GetY(), widget.GetWidth(), widget.GetHeight()}
	}
	const wantIDs = "requests errors bandwidth-out spend allocated service-map error-events deployments builds jobs"
	if joined := strings.Join(ids, " "); joined != wantIDs {
		t.Errorf("default dashboard = %q, want %q", joined, wantIDs)
	}
	// Five tiles, the map beside the error events, the deployments, then the builds beside the jobs.
	wantPlaces := [][4]int32{
		{0, 0, 5, 5}, {5, 0, 5, 5}, {10, 0, 5, 5}, {15, 0, 5, 5}, {20, 0, 4, 5},
		{0, 5, 14, 9}, {14, 5, 10, 9}, {0, 14, 24, 14}, {0, 28, 12, 9}, {12, 28, 12, 9},
	}
	if !slices.Equal(places, wantPlaces) {
		t.Errorf("default places = %v, want %v", places, wantPlaces)
	}
	// Every default is a layout the API accepts back.
	o.owner.updatePreferences(t, saveWidgets(environment, got.GetWidgetDefaults()...))

	account := o.owner.preferences(t, "", "")
	if alone := (&userv1.GetPreferencesResponse{Account: want}); !proto.Equal(account, alone) {
		t.Errorf("a request naming no workspace or environment returned %v, want %v", account, alone)
	}
}

func TestSpendExistsOnlyOnASharedInstallation(t *testing.T) {
	t.Parallel()
	for mode, want := range map[configv1.DeploymentMode]bool{
		configv1.DeploymentMode_DEPLOYMENT_MODE_MULTI_TENANT: true,
		configv1.DeploymentMode_DEPLOYMENT_MODE_DEDICATED:    false,
		configv1.DeploymentMode_DEPLOYMENT_MODE_SELF_HOSTED:  false,
	} {
		isSpend := func(widget *userv1.DashboardWidget) bool { return widget.GetSpend() != nil }
		layout := defaultEnvironmentPreferences(mode).GetDashboard().GetWidgets()
		if got := slices.ContainsFunc(layout, isSpend); got != want {
			t.Errorf("%s: spend in the default layout = %t, want %t", mode, got, want)
		}
		if got := slices.ContainsFunc(defaultWidgets(mode), isSpend); got != want {
			t.Errorf("%s: spend can be added = %t, want %t", mode, got, want)
		}
	}
}

func TestUpdatePreferencesKeepsTheSettingsItLeavesOut(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	initial := o.owner.preferences(t, "", "").GetAccount()
	const rounds = 20
	var writers sync.WaitGroup
	for _, change := range []*userv1.AccountPreferences{
		{ColorMode: userv1.ColorMode_COLOR_MODE_DARK.Enum()},
		{ClockFormat: userv1.ClockFormat_CLOCK_FORMAT_12_HOUR.Enum()},
		{Sounds: new(false)},
	} {
		writers.Go(func() {
			for range rounds {
				if _, err := o.owner.clients.User.UpdatePreferences(t.Context(),
					&userv1.UpdatePreferencesRequest{Account: change}); err != nil {
					t.Errorf("update %v: %v", change, err)
				}
			}
		})
	}
	writers.Wait()

	account := o.owner.preferences(t, "", "").GetAccount()
	want := proto.CloneOf(initial)
	want.ColorMode = userv1.ColorMode_COLOR_MODE_DARK.Enum()
	want.ClockFormat = userv1.ClockFormat_CLOCK_FORMAT_12_HOUR.Enum()
	want.Sounds = new(false)
	if !proto.Equal(account, want) {
		t.Errorf("after three concurrent writers, account = %v, want %v", account, want)
	}

	o.owner.updatePreferences(t, pinLogs(o.shared, "level:error"))
	o.owner.updatePreferences(t, &userv1.UpdatePreferencesRequest{
		WorkspaceId: o.shared,
		Workspace: &userv1.WorkspacePreferences{
			PinnedTraces: &userv1.PinnedQueries{Queries: []string{"service:api"}},
		},
	})
	workspace := o.owner.preferences(t, o.shared, "").GetWorkspace()
	if got := workspace.GetPinnedLogs().GetQueries(); len(got) != 1 || got[0] != "level:error" {
		t.Errorf("pinned logs after pinning a trace query = %v", got)
	}
	o.owner.updatePreferences(t, pinLogs(o.shared))
	workspace = o.owner.preferences(t, o.shared, "").GetWorkspace()
	if logs, traces := workspace.GetPinnedLogs(), workspace.GetPinnedTraces(); len(logs.GetQueries()) != 0 ||
		len(traces.GetQueries()) != 1 {
		t.Errorf("after unpinning the log query, logs = %v, traces = %v", logs, traces)
	}
	if other := o.owner.preferences(t, o.sibling, "").GetWorkspace(); len(other.GetPinnedTraces().GetQueries()) != 0 {
		t.Errorf("another workspace has the pins of this one: %v", other)
	}
}

func TestDashboardLayoutSavesReplacesAndResets(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	resource := o.sharedResource(t, "svc")
	initial := o.owner.preferences(t, "", environment).GetEnvironment()

	o.owner.updatePreferences(t, saveWidgets(environment, cpuChart("a", resource), cpuChart("b", resource)))
	o.owner.updatePreferences(t, saveWidgets(environment, cpuChart("b", resource)))
	if _, err := o.api.pool.Exec(t.Context(), "DELETE FROM resources WHERE id = $1", resource); err != nil {
		t.Fatal(err)
	}
	want := &userv1.DashboardLayout{Widgets: []*userv1.DashboardWidget{cpuChart("b", resource)}}
	if got := o.owner.preferences(t, "", environment).GetEnvironment().GetDashboard(); !proto.Equal(got, want) {
		t.Errorf("dashboard after its resource was deleted = %v, want %v", got, want)
	}

	o.owner.updatePreferences(t, saveWidgets(environment))
	if got := o.owner.preferences(t, "", environment).GetEnvironment().GetDashboard(); len(got.GetWidgets()) != 0 {
		t.Errorf("dashboard saved with no widgets = %v", got)
	}
	o.owner.updatePreferences(t, &userv1.UpdatePreferencesRequest{EnvironmentId: environment, ResetDashboard: true})
	if got := o.owner.preferences(t, "", environment).GetEnvironment(); !proto.Equal(got, initial) {
		t.Errorf("dashboard after a reset = %v, want the default %v", got, initial)
	}
}

func TestWorkspacePreferencesNeedAReadableResource(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	resource := o.sharedResource(t, "svc")
	sibling := o.sibling

	workspaceReader := o.api.signUp(t, "workspace-reader")
	o.addOrgMember(t, workspaceReader)
	o.grantWorkspace(t, workspaceReader, o.shared)
	resourceReader := o.api.signUp(t, "resource-reader")
	o.grantResource(t, resourceReader, resource, genDb.ScopeRead)
	resourceWriter := o.api.signUp(t, "resource-writer")
	o.grantResource(t, resourceWriter, resource, genDb.ScopeWrite)
	outsider := o.api.signUp(t, "outsider")

	refusal := func(err error) connect.Code {
		if err == nil {
			return 0
		}
		return codeOf(err)
	}
	for _, tc := range []struct {
		user membershipUser
		// The refusal of each scope, 0 when it is allowed.
		workspace, environment connect.Code
	}{
		{user: workspaceReader},
		{user: resourceReader, environment: connect.CodeNotFound},
		{user: resourceWriter, workspace: connect.CodePermissionDenied, environment: connect.CodeNotFound},
		{user: outsider, workspace: connect.CodePermissionDenied, environment: connect.CodeNotFound},
	} {
		users := tc.user.clients.User
		_, readErr := users.GetPreferences(t.Context(), &userv1.GetPreferencesRequest{WorkspaceId: o.shared})
		_, writeErr := users.UpdatePreferences(t.Context(), pinLogs(o.shared, "level:error"))
		if refusal(readErr) != tc.workspace || refusal(writeErr) != tc.workspace {
			t.Errorf(
				"%s in the workspace: read %v, write %v, want %v",
				tc.user.subject,
				readErr,
				writeErr,
				tc.workspace,
			)
		}
		_, readErr = users.GetPreferences(t.Context(), &userv1.GetPreferencesRequest{EnvironmentId: environment})
		_, writeErr = users.UpdatePreferences(t.Context(), saveWidgets(environment))
		if refusal(readErr) != tc.environment || refusal(writeErr) != tc.environment {
			t.Errorf("%s in the environment: read %v, write %v, want %v",
				tc.user.subject, readErr, writeErr, tc.environment)
		}
		if _, err := users.GetPreferences(t.Context(), &userv1.GetPreferencesRequest{WorkspaceId: sibling}); codeOf(
			err) != connect.CodePermissionDenied {
			t.Errorf("%s read preferences in a workspace without a grant: %v", tc.user.subject, err)
		}
	}

	_, hidden := outsider.clients.User.GetPreferences(t.Context(), &userv1.GetPreferencesRequest{WorkspaceId: o.shared})
	_, missing := outsider.clients.User.GetPreferences(t.Context(),
		&userv1.GetPreferencesRequest{WorkspaceId: uuid.NewString()})
	if missing == nil || hidden.Error() != missing.Error() {
		t.Errorf("a hidden workspace answers %v, a missing one %v", hidden, missing)
	}

	if _, err := o.api.pool.Exec(t.Context(),
		"DELETE FROM user_scopes WHERE user_id = $1", resourceReader.id); err != nil {
		t.Fatal(err)
	}
	_, err := resourceReader.clients.User.GetPreferences(t.Context(),
		&userv1.GetPreferencesRequest{WorkspaceId: o.shared})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Errorf("read pins after losing the grant: %v", err)
	}
}

func TestPreferencesBelongToTheSignedInPerson(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	reader := o.api.signUp(t, "reader")
	o.addOrgMember(t, reader)
	o.grantWorkspace(t, reader, o.shared)
	o.owner.updatePreferences(t, pinLogs(o.shared, "level:error"))
	o.owner.updatePreferences(t, &userv1.UpdatePreferencesRequest{
		Account: &userv1.AccountPreferences{Sounds: new(false)},
	})
	got := reader.preferences(t, o.shared, "")
	if len(got.GetWorkspace().GetPinnedLogs().GetQueries()) != 0 || !got.GetAccount().GetSounds() {
		t.Errorf("a colleague reads the owner's preferences: %v", got)
	}

	self := genDb.Entity{Type: genDb.EntityTypeUser, ID: o.owner.id}
	personal, _ := administrativeToken(t, o.api, o.owner, self,
		genDb.EntityScope{EntityType: self.Type, EntityID: self.ID, Scope: genDb.ScopeRead},
		genDb.EntityScope{EntityType: self.Type, EntityID: self.ID, Scope: genDb.ScopeWrite},
	)
	_, err := personal.User.GetPreferences(t.Context(), &userv1.GetPreferencesRequest{})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Errorf("read with an API token: %v", err)
	}
	_, err = personal.User.UpdatePreferences(t.Context(), &userv1.UpdatePreferencesRequest{})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Errorf("update with an API token: %v", err)
	}
}

func TestUpdatePreferencesIsAllOrNothing(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	foreign := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.sibling)).String()
	req := pinLogs(o.shared, "level:error")
	req.Account = &userv1.AccountPreferences{Sounds: new(false)}
	req.EnvironmentId = foreign
	req.Environment = &userv1.EnvironmentPreferences{Dashboard: &userv1.DashboardLayout{}}
	if _, err := o.owner.clients.User.UpdatePreferences(t.Context(), req); codeOf(err) != connect.CodeNotFound {
		t.Fatalf("update naming another workspace's environment: %v", err)
	}

	// The environment is written last, so a failure there must undo the account and the pins.
	req.EnvironmentId = testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	if _, err := o.api.pool.Exec(t.Context(), `ALTER TABLE user_preferences
		ADD CONSTRAINT refuse_environments CHECK (environment_id IS NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := o.owner.clients.User.UpdatePreferences(t.Context(), req); err == nil {
		t.Fatal("update succeeded though its last write is refused")
	}
	got := o.owner.preferences(t, o.shared, "")
	if !got.GetAccount().GetSounds() || len(got.GetWorkspace().GetPinnedLogs().GetQueries()) != 0 {
		t.Errorf("a refused update left part of its changes: %v", got)
	}
}

func TestPreferencesGoWithTheirOwner(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	stored := func() int {
		t.Helper()
		var count int
		if err := o.api.pool.QueryRow(t.Context(), "SELECT count(*) FROM user_preferences").Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	o.owner.updatePreferences(t, &userv1.UpdatePreferencesRequest{
		Account: &userv1.AccountPreferences{Sounds: new(false)},
	})
	o.owner.updatePreferences(t, pinLogs(o.shared, "level:error"))
	o.owner.updatePreferences(t, saveWidgets(environment))
	for i, statement := range []string{
		"DELETE FROM environments WHERE id = '" + environment + "'",
		"DELETE FROM workspaces WHERE id = '" + o.shared + "'",
		"DELETE FROM users WHERE id = '" + o.owner.id.String() + "'",
	} {
		if _, err := o.api.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		if got, want := stored(), 2-i; got != want {
			t.Errorf("%d preference rows after %s, want %d", got, statement, want)
		}
	}
}

func TestUpdatePreferencesRefusesInvalidSettings(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	resource := uuid.New()
	tooMany := make([]*userv1.DashboardWidget, 31)
	for i := range tooMany {
		tooMany[i] = cpuChart(uuid.NewString(), resource)
	}
	narrow := cpuChart("narrow", resource)
	narrow.Width = 3
	short := cpuChart("short", resource)
	short.Height = 3
	outside := cpuChart("outside", resource)
	outside.X = 13
	layoutAndReset := saveWidgets(environment, cpuChart("a", resource))
	layoutAndReset.ResetDashboard = true
	for name, req := range map[string]*userv1.UpdatePreferencesRequest{
		"unknown mode": {Account: &userv1.AccountPreferences{ColorMode: userv1.ColorMode(99).Enum()}},
		"unset theme": {Account: &userv1.AccountPreferences{
			ColorTheme: userv1.ColorTheme_COLOR_THEME_UNSPECIFIED.Enum(),
		}},
		"pins without a workspace":       pinLogs("", "level:error"),
		"the same pin twice":             pinLogs(o.shared, "level:error", "level:error"),
		"layout without an environment":  saveWidgets(""),
		"31 widgets":                     saveWidgets(environment, tooMany...),
		"two widgets with one id":        saveWidgets(environment, cpuChart("a", resource), cpuChart("a", resource)),
		"a widget narrower than 4":       saveWidgets(environment, narrow),
		"a widget shorter than 4":        saveWidgets(environment, short),
		"a widget past the last column":  saveWidgets(environment, outside),
		"a widget of no kind":            saveWidgets(environment, &userv1.DashboardWidget{Id: "a", Width: 6, Height: 5}),
		"reset without an environment":   {ResetDashboard: true},
		"a layout together with a reset": layoutAndReset,
		// What a JSON client's unknown setting or value decodes to.
		"no setting": {Account: &userv1.AccountPreferences{}},
		"no scope":   {},
	} {
		if _, err := o.owner.clients.User.UpdatePreferences(t.Context(), req); codeOf(
			err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want invalid argument", name, err)
		}
	}
}
