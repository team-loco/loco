package upgrade

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/cmd/internal/clitest"
	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/cmd/internal/install"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/gen/go/loco/cluster/v1/clusterv1connect"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
)

const (
	installedVersion = "0.1.0"
	nextMinor        = "0.2.0"
	twoMinors        = "0.3.0"
	hostnameSetting  = "controlPlaneHostname"
)

var errDown = errors.New("down")

type fakeAPI struct {
	clusterv1connect.UnimplementedClusterAdminServiceHandler
	configv1connect.UnimplementedConfigServiceHandler
	version  string
	clusters []*clusterv1.Cluster
	down     bool
	calls    int
}

func (f *fakeAPI) ListClusters(
	context.Context, *clusterv1.ListClustersRequest,
) (*clusterv1.ListClustersResponse, error) {
	f.calls++
	if f.down {
		return nil, errDown
	}
	return &clusterv1.ListClustersResponse{Clusters: f.clusters}, nil
}

func (f *fakeAPI) GetConfig(context.Context, *configv1.GetConfigRequest) (*configv1.GetConfigResponse, error) {
	f.calls++
	if f.down {
		return nil, errDown
	}
	return &configv1.GetConfigResponse{ApiVersion: f.version}, nil
}

// serve signs in to the fake API and returns its address.
func serve(t *testing.T, api *fakeAPI) string {
	t.Helper()
	clitest.Session(t, func(server *connect.Server) {
		clusterv1connect.RegisterClusterAdminServiceHandler(server, api)
		configv1connect.RegisterConfigServiceHandler(server, api)
	})
	return os.Getenv(host.LocoHostEnv)
}

func controlPlane(t *testing.T, address string) install.Installation {
	t.Helper()
	parsed, err := url.Parse(address)
	require.NoError(t, err)
	return install.Installation{
		Versions: map[string]string{install.ControlPlane: installedVersion},
		Values: map[string]map[string]any{
			install.ControlPlane: {hostnameSetting: parsed.Hostname()},
		},
	}
}

func worker(address string) install.Installation {
	return install.Installation{
		Versions: map[string]string{install.Worker: installedVersion},
		Values: map[string]map[string]any{
			install.Worker: {"env": map[string]any{"CONTROL_PLANE_URL": address}},
		},
	}
}

func registered(name, version string) *clusterv1.Cluster {
	return &clusterv1.Cluster{Id: "id-" + name, Name: name, AgentVersion: &version}
}

// check checks an upgrade that keeps the installed settings.
func check(t *testing.T, target string, installed install.Installation) error {
	t.Helper()
	return checkVersions(t.Context(), install.Versions{Target: target}, installed, installed.Values)
}

func TestControlPlaneUpgradeAsksForItsWorkers(t *testing.T) {
	removed := registered("gone", installedVersion)
	removed.RemovedAt = timestamppb.Now()
	pending := &clusterv1.Cluster{Name: "pending"}
	api := &fakeAPI{clusters: []*clusterv1.Cluster{registered("west", nextMinor), removed, pending}}
	installed := controlPlane(t, serve(t, api))

	require.NoError(t, check(t, twoMinors, installed))

	api.clusters = append(api.clusters, registered("east", installedVersion))
	require.ErrorContains(t, check(t, twoMinors, installed),
		"its workers to Loco 0.2 first")
}

func TestControlPlaneUpgradeStopsWhenItsWorkersAreUnknown(t *testing.T) {
	api := &fakeAPI{down: true}
	installed := controlPlane(t, serve(t, api))
	rules := install.Versions{Target: nextMinor, AllowUnknown: true}
	require.ErrorContains(
		t,
		checkVersions(t.Context(), rules, installed, installed.Values),
		"check the versions of the registered workers",
	)

	calls := api.calls
	for web, want := range map[string]string{
		"https://app.other.test": "--api https://api.other.test --web https://app.other.test",
		"https://api.other.test": "--api https://api.other.test/api --web https://api.other.test",
		"":                       "--api https://api.other.test --web DASHBOARD_URL",
	} {
		installed.Values = map[string]map[string]any{install.ControlPlane: {
			hostnameSetting: "api.other.test", "api": map[string]any{"env": map[string]any{"WEB_URL": web}},
		}}
		moved := map[string]map[string]any{install.ControlPlane: {hostnameSetting: "api.new.test"}}
		require.ErrorContains(t, checkVersions(t.Context(), rules, installed, moved),
			"no session for api.other.test; run\nlocoadm login "+want+"\n")
	}
	require.Equal(t, calls, api.calls)
}

func TestPatchesAndSettingsNeedNoAPI(t *testing.T) {
	api := &fakeAPI{down: true}
	address := serve(t, api)
	for _, target := range []string{installedVersion, "0.1.1"} {
		require.NoError(t, check(t, target, controlPlane(t, address)))
	}
	require.NoError(t, check(t, installedVersion, worker(address)))
	require.Zero(t, api.calls)
}

func TestWorkerUpgradeAsksItsControlPlaneWithoutASession(t *testing.T) {
	api := &fakeAPI{version: nextMinor}
	address := serve(t, api)
	t.Setenv("HOME", t.TempDir())
	require.NoError(t, check(t, nextMinor, worker(address)))
	require.ErrorContains(t, check(t, twoMinors, worker(address)),
		"upgrade this worker with locoadm 0.2.0 first")

	moved := worker("http://old.invalid")
	require.NoError(t, checkVersions(t.Context(), install.Versions{Target: nextMinor}, moved, worker(address).Values))
	api.version = "0.0.9"
	require.ErrorContains(t, checkVersions(
		t.Context(), install.Versions{Target: installedVersion}, moved, worker(address).Values,
	), "upgrade the control plane first")

	api.down = true
	require.ErrorContains(t, check(t, nextMinor, worker(address)),
		"read the version of the control plane at "+address)
}

func TestFailedUpgradeSaysWhatStaysUpgraded(t *testing.T) {
	err := stopped([]string{"cert-manager", install.ControlPlane}, install.Release{Version: nextMinor}, errDown)
	require.ErrorIs(t, err, errDown)
	require.ErrorContains(t, err, "left on Loco 0.2.0: cert-manager, loco-control-plane")
	require.ErrorContains(t, err, "run the same command again")
}
