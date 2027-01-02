package service

import (
	"context"
	"fmt"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

// GetPreferences reads the caller's own settings for their account and the scopes the request names.
func (s *UserServer) GetPreferences(
	ctx context.Context,
	req *userv1.GetPreferencesRequest,
) (*userv1.GetPreferencesResponse, error) {
	scope, err := s.preferencesScope(ctx, req)
	if err != nil {
		return nil, err
	}
	rows, err := s.queries.GetUserPreferences(ctx, genDb.GetUserPreferencesParams{
		UserID: scope.userID, WorkspaceID: scope.workspaceID, EnvironmentID: scope.environmentID,
	})
	if err != nil {
		return nil, fmt.Errorf("get preferences: %w", err)
	}

	account := &userv1.AccountPreferences{}
	workspace := &userv1.WorkspacePreferences{}
	environment := &userv1.EnvironmentPreferences{}
	for _, row := range rows {
		var stored proto.Message = account
		switch {
		case row.WorkspaceID != nil:
			stored = workspace
		case row.EnvironmentID != nil:
			stored = environment
		}
		// During a rollout another replica may store a setting this one does not know.
		if err = (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(row.Settings, stored); err != nil {
			return nil, fmt.Errorf("decode preferences: %w", err)
		}
	}

	fillDefaults(account, defaultAccountPreferences())
	resp := &userv1.GetPreferencesResponse{Account: account}
	if scope.workspaceID != nil {
		fillDefaults(workspace, defaultWorkspacePreferences())
		resp.Workspace = workspace
	}
	if scope.environmentID != nil {
		fillDefaults(environment, defaultEnvironmentPreferences(s.deploymentMode))
		resp.Environment = environment
		resp.WidgetDefaults = defaultWidgets(s.deploymentMode)
	}
	return resp, nil
}

// errNoPreferences refuses an update that changes nothing. The JSON codec drops a setting or value it
// does not know, so this is also the answer to an unknown one.
var errNoPreferences = rpcerr.NewCoded(connect.CodeInvalidArgument, "set at least one known setting")

// UpdatePreferences changes the caller's own settings the request sets, all of them or none.
func (s *UserServer) UpdatePreferences(
	ctx context.Context,
	req *userv1.UpdatePreferencesRequest,
) (*userv1.UpdatePreferencesResponse, error) {
	scope, err := s.preferencesScope(ctx, req)
	if err != nil {
		return nil, err
	}
	var patches []genDb.MergeUserPreferencesParams
	for _, patch := range []struct {
		workspaceID, environmentID *uuid.UUID
		changed                    proto.Message
	}{
		{changed: req.GetAccount()},
		{workspaceID: scope.workspaceID, changed: req.GetWorkspace()},
		{environmentID: scope.environmentID, changed: req.GetEnvironment()},
	} {
		if !patch.changed.ProtoReflect().IsValid() {
			continue
		}
		if proto.Size(patch.changed) == 0 {
			return nil, errNoPreferences
		}
		settings, encodeErr := protojson.Marshal(patch.changed)
		if encodeErr != nil {
			return nil, fmt.Errorf("encode preferences: %w", encodeErr)
		}
		patches = append(patches, genDb.MergeUserPreferencesParams{
			UserID:        scope.userID,
			WorkspaceID:   patch.workspaceID,
			EnvironmentID: patch.environmentID,
			Settings:      settings,
		})
	}
	if req.GetResetDashboard() {
		patches = append(patches, genDb.MergeUserPreferencesParams{
			UserID: scope.userID, EnvironmentID: scope.environmentID, Settings: []byte(`{"dashboard": null}`),
		})
	}
	if len(patches) == 0 {
		return nil, errNoPreferences
	}

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		for _, patch := range patches {
			if mergeErr := mergePreferences(ctx, qtx, patch); mergeErr != nil {
				return mergeErr
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &userv1.UpdatePreferencesResponse{}, nil
}

// preferencesScope is whose settings a request touches: the person, and the workspace and
// environment it names, nil when it names none.
type preferencesScope struct {
	userID        uuid.UUID
	workspaceID   *uuid.UUID
	environmentID *uuid.UUID
}

// preferencesScope authorizes the scopes a request names. A workspace needs read on it or on one of
// its resources, whose readers use its Observability pages. An environment needs read on its workspace.
func (s *UserServer) preferencesScope(ctx context.Context, req interface {
	GetWorkspaceId() string
	GetEnvironmentId() string
},
) (preferencesScope, error) {
	principal, err := requireSession(ctx)
	if err != nil {
		return preferencesScope{}, err
	}
	scope := preferencesScope{userID: principal.UserID}
	if req.GetWorkspaceId() != "" {
		id := uuid.MustParse(req.GetWorkspaceId())
		if _, err = readableWorkspaceResources(ctx, s.authz, s.queries, id); err != nil {
			return preferencesScope{}, err
		}
		scope.workspaceID = &id
	}
	if req.GetEnvironmentId() != "" {
		id := uuid.MustParse(req.GetEnvironmentId())
		env, envErr := visibleEnvironment(ctx, s.queries, s.authz, id, actions.GetEnvironment)
		if envErr != nil {
			return preferencesScope{}, envErr
		}
		if scope.workspaceID != nil && env.WorkspaceID != *scope.workspaceID {
			return preferencesScope{}, ErrEnvironmentNotFound
		}
		scope.environmentID = &id
	}
	return scope, nil
}

func mergePreferences(ctx context.Context, qtx *genDb.Queries, params genDb.MergeUserPreferencesParams) error {
	err := qtx.MergeUserPreferences(ctx, params)
	switch pgForeignKeyConstraint(err) {
	case "user_preferences_workspace_id_fkey":
		return ErrWorkspaceNotFound
	case "user_preferences_environment_id_fkey":
		return ErrEnvironmentNotFound
	}
	if err != nil {
		return fmt.Errorf("store preferences: %w", err)
	}
	return nil
}

// fillDefaults sets each setting stored leaves unset to its value in defaults.
func fillDefaults(stored, defaults proto.Message) {
	settings := stored.ProtoReflect()
	defaults.ProtoReflect().Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if !settings.Has(field) {
			settings.Set(field, value)
		}
		return true
	})
}

func defaultAccountPreferences() *userv1.AccountPreferences {
	return &userv1.AccountPreferences{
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
}

func defaultWorkspacePreferences() *userv1.WorkspacePreferences {
	return &userv1.WorkspacePreferences{
		PinnedLogs:    &userv1.PinnedQueries{},
		PinnedMetrics: &userv1.PinnedQueries{},
		PinnedTraces:  &userv1.PinnedQueries{},
		PinnedEvents:  &userv1.PinnedQueries{},
	}
}

// defaultEnvironmentPreferences lays the dashboard out with every widget that answers what is
// happening in the environment without choosing a resource or a query first.
func defaultEnvironmentPreferences(mode configv1.DeploymentMode) *userv1.EnvironmentPreferences {
	widgets := slices.DeleteFunc(defaultWidgets(mode), addedByHand)
	return &userv1.EnvironmentPreferences{Dashboard: &userv1.DashboardLayout{Widgets: widgets}}
}

// addedByHand reports whether a widget appears on a dashboard only once the person adds it.
func addedByHand(widget *userv1.DashboardWidget) bool {
	switch widget.GetSettings().(type) {
	case *userv1.DashboardWidget_Latency, *userv1.DashboardWidget_ResourceChart, *userv1.DashboardWidget_Logs,
		*userv1.DashboardWidget_Volumes:
		return true
	default:
		return false
	}
}

// quarterGrid is a quarter of the dashboard's 24 columns.
const quarterGrid = 6

// defaultWidgets is one widget of each kind the installation has, in the order Customize lists them,
// its id naming its kind. The widgets of a new dashboard are placed; those added by hand start at 0, 0.
// Spend exists only where organizations share the installation.
func defaultWidgets(mode configv1.DeploymentMode) []*userv1.DashboardWidget {
	widgets := []*userv1.DashboardWidget{
		{Id: "requests", Width: 5, Height: 5, Settings: &userv1.DashboardWidget_Requests{
			Requests: &userv1.RequestsWidget{},
		}},
		{Id: "errors", X: 5, Width: 5, Height: 5, Settings: &userv1.DashboardWidget_Errors{
			Errors: &userv1.ErrorsWidget{Statuses: userv1.ErrorStatuses_ERROR_STATUSES_SERVER},
		}},
		{Id: "latency", Width: 6, Height: 5, Settings: &userv1.DashboardWidget_Latency{
			Latency: &userv1.LatencyWidget{Percentile: userv1.LatencyPercentile_LATENCY_PERCENTILE_P95},
		}},
		{Id: "bandwidth-out", X: 10, Width: 5, Height: 5, Settings: &userv1.DashboardWidget_BandwidthOut{
			BandwidthOut: &userv1.BandwidthOutWidget{},
		}},
		{
			Id:       "spend",
			X:        15,
			Width:    5,
			Height:   5,
			Settings: &userv1.DashboardWidget_Spend{Spend: &userv1.SpendWidget{}},
		},
		{Id: "allocated", X: 20, Width: 4, Height: 5, Settings: &userv1.DashboardWidget_Allocated{
			Allocated: &userv1.AllocatedWidget{},
		}},
		{Id: "service-map", Y: 5, Width: 14, Height: 9, Settings: &userv1.DashboardWidget_ServiceMap{
			ServiceMap: &userv1.ServiceMapWidget{},
		}},
		{Id: "error-events", X: 14, Y: 5, Width: 10, Height: 9, Settings: &userv1.DashboardWidget_ErrorEvents{
			ErrorEvents: &userv1.ErrorEventsWidget{},
		}},
		{Id: "deployments", Y: 14, Width: 24, Height: 14, Settings: &userv1.DashboardWidget_Deployments{
			Deployments: &userv1.DeploymentsWidget{
				Filter: userv1.DeploymentsFilter_DEPLOYMENTS_FILTER_ALL,
			},
		}},
		{Id: "builds", Y: 28, Width: 12, Height: 9, Settings: &userv1.DashboardWidget_Builds{
			Builds: &userv1.BuildsWidget{},
		}},
		{Id: "jobs", X: 12, Y: 28, Width: 12, Height: 9, Settings: &userv1.DashboardWidget_Jobs{
			Jobs: &userv1.JobsWidget{},
		}},
		{Id: "resource-chart", Width: 12, Height: 9, Settings: &userv1.DashboardWidget_ResourceChart{
			ResourceChart: &userv1.ResourceChartWidget{Metric: userv1.ResourceMetric_RESOURCE_METRIC_CPU},
		}},
		{Id: "logs", Width: 12, Height: 9, Settings: &userv1.DashboardWidget_Logs{
			Logs: &userv1.LogsWidget{},
		}},
		{Id: "volumes", Width: 12, Height: 9, Settings: &userv1.DashboardWidget_Volumes{
			Volumes: &userv1.VolumesWidget{},
		}},
	}
	if mode == configv1.DeploymentMode_DEPLOYMENT_MODE_MULTI_TENANT {
		return widgets
	}
	widgets = slices.DeleteFunc(widgets, func(widget *userv1.DashboardWidget) bool { return widget.GetSpend() != nil })
	// The four tiles left share the row.
	var x int32
	for _, widget := range widgets {
		switch widget.GetId() {
		case "requests", "errors", "bandwidth-out", "allocated":
			widget.X, widget.Width = x, quarterGrid
			x += quarterGrid
		}
	}
	return widgets
}
