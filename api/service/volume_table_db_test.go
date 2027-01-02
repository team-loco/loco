package service

import (
	"slices"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// The fixture's volumes beside testVolumeSlug.
const reports, sessions, idle = "reports", "sessions", "idle"

const lastHolder = "zz-worker"

type volumeListFixture struct {
	*volumeFixture
	server *ResourceServer
}

// newVolumeListFixture has four volumes of one environment, whose use orders them by share and by bytes differently:
// pgdata (10 GiB, 20 of 40 bytes used, attached), reports (40 GiB, 90 of 1000, attached), sessions (20 GiB, 50 of 60)
// and idle (5 GiB, never measured).
func newVolumeListFixture(t *testing.T) *volumeListFixture {
	t.Helper()
	telemetry := newTestClickHouse(t)
	f := &volumeListFixture{volumeFixture: newVolumeFixture(t)}
	f.server = NewResourceServer(
		f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter, limits.Defaults(), telemetry, nil, nil, nil,
	)
	f.attach(t)
	create := func(name string, size int32) uuid.UUID {
		id, err := f.createVolume(t, name, size, f.envID)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return id
	}
	reportsID, sessionsID := create(reports, 40), create(sessions, 20)
	create(idle, 5)
	// A second service, whose name sorts after the fixture's, holds reports.
	f.exec(t, "INSERT INTO volume_mounts (resource_id, environment_id, volume_id) VALUES ($1, $2, $3)",
		f.addService(t, lastHolder), f.envID, reportsID)
	for id, sample := range map[uuid.UUID]struct{ used, capacity float64 }{
		f.volumeID: {20, 40}, reportsID: {90, 1000}, sessionsID: {50, 60},
	} {
		for metric, value := range map[string]float64{
			"k8s.volume.capacity": sample.capacity, "k8s.volume.available": sample.capacity - sample.used,
		} {
			if err := telemetry.Conn().Exec(
				t.Context(),
				"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, ?)",
				map[string]string{
					workspaceAttribute: f.workspaceID(t).String(), environmentAttribute: f.envID.String(),
					resourceAttribute: id.String(), retentionAttribute: "30",
				},
				metric, time.Now().UTC().Add(-time.Minute), value,
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

// names reads every page of the order and returns the volumes' names.
func (f *volumeListFixture) names(
	t *testing.T, order resourcev1.VolumeOrder, descending bool, pageSize int32,
) []string {
	t.Helper()
	var names []string
	request := &resourcev1.ListVolumesRequest{
		EnvironmentId: f.envID.String(), OrderBy: order, Descending: descending, PageSize: pageSize,
	}
	for {
		response, err := f.server.ListVolumes(f.as(t, genDb.ScopeRead), request)
		if err != nil {
			t.Fatal(err)
		}
		for _, volume := range response.GetVolumes() {
			names = append(names, volume.GetName())
		}
		request.PageToken = response.GetNextPageToken()
		if request.GetPageToken() == "" {
			return names
		}
	}
}

func TestListVolumesSortsEveryVolumeAcrossPages(t *testing.T) {
	t.Parallel()
	f := newVolumeListFixture(t)
	for _, order := range []struct {
		name       string
		order      resourcev1.VolumeOrder
		descending bool
		want       []string
	}{
		{"fullest first by default", resourcev1.VolumeOrder_VOLUME_ORDER_UNSPECIFIED, false, []string{
			sessions, testVolumeSlug, reports, idle,
		}},
		{"emptiest first", resourcev1.VolumeOrder_VOLUME_ORDER_USAGE, false, []string{
			reports, testVolumeSlug, sessions, idle,
		}},
		{"most used first", resourcev1.VolumeOrder_VOLUME_ORDER_USED, true, []string{
			reports, sessions, testVolumeSlug, idle,
		}},
		{"least used first", resourcev1.VolumeOrder_VOLUME_ORDER_USED, false, []string{
			testVolumeSlug, sessions, reports, idle,
		}},
		{"smallest first", resourcev1.VolumeOrder_VOLUME_ORDER_SIZE, false, []string{
			idle, testVolumeSlug, sessions, reports,
		}},
		{"by name", resourcev1.VolumeOrder_VOLUME_ORDER_NAME, true, []string{
			sessions, reports, testVolumeSlug, idle,
		}},
		{"by holder", resourcev1.VolumeOrder_VOLUME_ORDER_ATTACHED_TO, false, []string{
			testVolumeSlug, reports, idle, sessions,
		}},
		{"by holder, last first", resourcev1.VolumeOrder_VOLUME_ORDER_ATTACHED_TO, true, []string{
			reports, testVolumeSlug, idle, sessions,
		}},
	} {
		for _, pageSize := range []int32{1, 3, 0} {
			got := f.names(t, order.order, order.descending, pageSize)
			if !slices.Equal(got, order.want) {
				t.Errorf("%s in pages of %d = %v, want %v", order.name, pageSize, got, order.want)
			}
		}
	}
}

func TestListVolumesDescribesEachVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeListFixture(t)
	response, err := f.server.ListVolumes(f.as(t, genDb.ScopeRead), &resourcev1.ListVolumesRequest{
		EnvironmentId: f.envID.String(), OrderBy: resourcev1.VolumeOrder_VOLUME_ORDER_NAME,
	})
	if err != nil {
		t.Fatal(err)
	}
	unmeasured, pgdata := response.GetVolumes()[0], response.GetVolumes()[1]
	if unmeasured.GetUsage() != nil || unmeasured.GetUsedBy() != nil || unmeasured.GetSizeGib() != 5 {
		t.Errorf("never measured volume = %v, want 5 GiB with no usage and no holder", unmeasured)
	}
	if pgdata.GetUsedBy().GetResourceId() != f.resourceID.String() || pgdata.GetUsage().GetUsedBytes() != 20 {
		t.Errorf("attached volume = %v, want the service and 20 bytes used", pgdata)
	}
}

func TestListVolumesSaysWhenADeletedVolumeGoes(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	server := NewResourceServer(
		f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter, limits.Defaults(), newTestClickHouse(t),
		nil, nil, nil,
	)
	deleteAfter, err := f.deleteVolume(t, testVolumeSlug, false)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.ListVolumes(f.as(t, genDb.ScopeRead), &resourcev1.ListVolumesRequest{
		EnvironmentId: f.envID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := response.GetVolumes()
	if len(got) != 1 || !got[0].GetDeleteAfter().AsTime().Equal(deleteAfter.Truncate(time.Microsecond)) {
		t.Errorf("volumes = %v, want the deleted one going at %v", got, deleteAfter)
	}
}

func TestListVolumesLeavesOutWhatTheCallerCannotRead(t *testing.T) {
	t.Parallel()
	f := newVolumeListFixture(t)
	scoped := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		UserID: f.userID,
		Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeResource, EntityID: f.volumeID, Scope: genDb.ScopeRead},
		},
		ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb,
	})
	response, err := f.server.ListVolumes(scoped, &resourcev1.ListVolumesRequest{EnvironmentId: f.envID.String()})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.GetVolumes()) != 1 || response.GetVolumes()[0].GetResourceId() != f.volumeID.String() {
		t.Errorf("volumes = %v, want only the one the caller reads", response.GetVolumes())
	}
}

func TestListVolumesPagesPastTheLongestNames(t *testing.T) {
	t.Parallel()
	f := newVolumeListFixture(t)
	// The token holds the volume's name and its holder's, and JSON writes each of these as six bytes.
	f.exec(t, "UPDATE resources SET name = repeat('<', 55) || right(id::text, 8)")
	request := &resourcev1.ListVolumesRequest{
		EnvironmentId: f.envID.String(), OrderBy: resourcev1.VolumeOrder_VOLUME_ORDER_ATTACHED_TO, PageSize: 1,
	}
	first, err := f.server.ListVolumes(f.as(t, genDb.ScopeRead), request)
	if err != nil {
		t.Fatal(err)
	}
	request.PageToken = first.GetNextPageToken()
	if err = protovalidate.Validate(request); err != nil {
		t.Errorf("the next page's request is refused: %v", err)
	}
}

func TestListVolumesRefusesAnotherOrdersPageToken(t *testing.T) {
	t.Parallel()
	f := newVolumeListFixture(t)
	first, err := f.server.ListVolumes(f.as(t, genDb.ScopeRead), &resourcev1.ListVolumesRequest{
		EnvironmentId: f.envID.String(), PageSize: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.server.ListVolumes(f.as(t, genDb.ScopeRead), &resourcev1.ListVolumesRequest{
		EnvironmentId: f.envID.String(), OrderBy: resourcev1.VolumeOrder_VOLUME_ORDER_NAME,
		PageToken: first.GetNextPageToken(),
	})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("error = %v, want InvalidArgument", err)
	}
}
