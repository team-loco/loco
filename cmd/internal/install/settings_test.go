package install

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"

	"github.com/team-loco/loco/cmd/internal/starter"
)

func TestCheckListsEverySettingInitLeavesUnset(t *testing.T) {
	cluster, release := connect(t), locoRelease(t)
	path := initialize(t, true)
	directory, err := ReadDirectory(path)
	require.NoError(t, err)

	err = cluster.Check(t.Context(), directory, release)
	require.EqualError(t, err, `set these values before installing:
loco-control-plane.yaml: api.env.WEB_URL holds an example.com hostname
loco-control-plane.yaml: api.registry.service holds an example.com hostname
loco-control-plane.yaml: api.systemAdmins[0] holds an example.com hostname
loco-control-plane.yaml: certManager.issuer.email holds an example.com hostname
loco-control-plane.yaml: controlPlaneHostname holds an example.com hostname
loco-control-plane.yaml: obsProxy.ingest.hostname holds an example.com hostname
loco-control-plane.yaml: ui.hostname holds an example.com hostname
loco-control-plane.yaml: platformTelemetry.region is empty
loco-control-plane.yaml: certManager.issuer.solvers is empty; see `+starter.SolversURL+`
loco-worker.yaml: env.CONTROL_PLANE_URL holds an example.com hostname
loco-worker.yaml: global.domain.apps[0] holds an example.com hostname
loco-worker.yaml: global.exporter.endpoint holds an example.com hostname
loco-worker.yaml: global.region is empty
secrets/api-env.yaml: AUTH_ISSUERS holds an example.com hostname
secrets/api-env.yaml: DATABASE_URL holds an example.com hostname
secrets/api-env.yaml: LOCO_REGISTRY_HOST holds an example.com hostname`)

	replaceIn(t, filepath.Join(path, "secrets", "api-env.yaml"), "example.com", "loco.test")
	directory, err = ReadDirectory(path)
	require.NoError(t, err)
	err = cluster.Check(t.Context(), directory, release)
	require.ErrorContains(t, err, "secrets/api-env.yaml: AUTH_ISSUERS holds the placeholder CLIENT_ID\n"+
		"secrets/api-env.yaml: DATABASE_URL holds the placeholder PASSWORD")
	require.NotContains(t, err.Error(), "loco.test")

	directory = fillIn(t, path)
	require.NoError(t, cluster.Check(t.Context(), directory, release))

	directory.Values[ControlPlane]["platformTelemetry"] = map[string]any{enabledValue: false, regionKey: ""}
	require.NoError(t, cluster.Check(t.Context(), directory, release), "no telemetry needs no region")
	delete(directory.Values[ControlPlane], "platformTelemetry")
	require.ErrorContains(
		t, cluster.Check(t.Context(), directory, release), "loco-control-plane.yaml: platformTelemetry.region is empty")

	directory = fillIn(t, path)
	directory.Values[ControlPlane] = loader.MergeMaps(
		directory.Values[ControlPlane], map[string]any{"ui": map[string]any{replicaCount: "two"}})
	require.ErrorContains(t, cluster.Check(t.Context(), directory, release), replicaCount)
}

func TestCheckListsTheHostnamesAnOperatorRemoves(t *testing.T) {
	cluster, release := connect(t), locoRelease(t)
	directory := fillIn(t, initialize(t, true))
	delete(directory.Values[ControlPlane], "controlPlaneHostname")
	delete(directory.Values[ControlPlane], "ui")
	directory.Values[Worker] = loader.MergeMaps(directory.Values[Worker], map[string]any{
		"certManager": map[string]any{
			"additionalDNSNames": []any{"*.edge.apps.loco.test"},
			"issuer":             map[string]any{"create": true, "email": "ops@loco.test", "solvers": []any{}},
		},
		globalKey: map[string]any{"domain": map[string]any{"apps": []any{}}},
	})

	require.EqualError(t, cluster.Check(t.Context(), directory, release), `set these values before installing:
loco-control-plane.yaml: controlPlaneHostname is empty
loco-control-plane.yaml: ui.hostname is empty
loco-worker.yaml: global.domain.apps is empty
loco-worker.yaml: certManager.issuer.solvers is empty; see `+starter.SolversURL)

	directory.Values[ControlPlane]["ui"] = map[string]any{enabledValue: false}
	require.NotContains(t, cluster.Check(t.Context(), directory, release).Error(), "ui.hostname")
}

func TestCheckListsTheSettingsOfAWorkerOnItsOwnCluster(t *testing.T) {
	path := initialize(t, false)
	directory, err := ReadDirectory(filepath.Join(filepath.Dir(path), workerDirectory))
	require.NoError(t, err)

	err = connect(t).Check(t.Context(), directory, locoRelease(t))
	require.ErrorContains(t, err, "loco-worker.yaml: global.region is empty")
	require.ErrorContains(t, err, "loco-worker.yaml: certManager.issuer.solvers is empty; see "+starter.SolversURL)
}

func TestCheckComparesTheSettingsBothChartsHold(t *testing.T) {
	cluster, release := connect(t), locoRelease(t)
	for name, test := range map[string]struct{ worker, want string }{
		"API": {
			"env: {CONTROL_PLANE_URL: 'https://api.other.test'}",
			"controlPlaneHostname is api.loco.test, and env.CONTROL_PLANE_URL in loco-worker.yaml is https://api.other.test",
		},
		"ingest": {
			"global: {exporter: {endpoint: 'https://ingest.other.test'}}",
			"obsProxy.ingest.hostname is ingest.loco.test, and global.exporter.endpoint in loco-worker.yaml is " +
				"https://ingest.other.test",
		},
		"region": {
			"global: {region: us-ca-2}",
			"platformTelemetry.region is us-ca-1, and global.region in loco-worker.yaml is us-ca-2",
		},
		"registry": {
			"registry: {auth: static}",
			"api.registry.auth is token, and registry.auth in loco-worker.yaml is static",
		},
		"registry left to the chart": {
			"registry: null",
			"api.registry.auth is token, and registry.auth in loco-worker.yaml is static",
		},
		"public host that contains svc": {
			"env: {CONTROL_PLANE_URL: 'https://api.svc-eu.loco.test'}",
			"controlPlaneHostname is api.loco.test, and env.CONTROL_PLANE_URL in loco-worker.yaml is " +
				"https://api.svc-eu.loco.test",
		},
		"Service":                {"global: {exporter: {endpoint: 'http://ingest:4318'}}", ""},
		"Service in a namespace": {"global: {exporter: {endpoint: 'http://ingest.loco-system.svc:4318'}}", ""},
		"Service's full hostname": {
			"{env: {CONTROL_PLANE_URL: 'http://api.loco-system.svc.cluster.local'}, agent: {controlPlaneAddress: ''}}", "",
		},
		"API below a path": {"env: {CONTROL_PLANE_URL: 'https://api.loco.test/api'}", ""},
	} {
		t.Run(name, func(t *testing.T) {
			directory := fillIn(t, initialize(t, true))
			values, err := loader.LoadValues(strings.NewReader(test.worker))
			require.NoError(t, err)
			directory.Values[Worker] = loader.MergeMaps(directory.Values[Worker], values)
			maps.DeleteFunc(directory.Values[Worker], func(_ string, value any) bool { return value == nil })

			err = cluster.Check(t.Context(), directory, release)
			if test.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err,
				"make these values agree before installing:\nloco-control-plane.yaml: "+test.want)
		})
	}
}

func TestCheckRefusesAnAgentAddressTheGatewayDoesNotServe(t *testing.T) {
	cluster, release := connect(t), locoRelease(t)
	const (
		service = "loco-control-plane.loco-system.svc:443"
		remove  = "; remove agent.controlPlaneAddress from loco-worker.yaml"
		proxied = "{gateway: {proxyProtocol: {mode: optional, trustedCIDRs: [192.0.2.0/24]}}}"
	)
	for name, test := range map[string]struct{ controlPlane, address, want string }{
		"gateway's Service":     {"{}", service, ""},
		"Service's full name":   {"{}", "loco-control-plane.loco-system.svc.cluster.local:443", ""},
		"no address":            {proxied, "", ""},
		"address outside":       {proxied, "192.0.2.10:443", ""},
		"Service's name is set": {"{gateway: {service: {name: edge}}}", "edge.loco-system.svc:443", ""},
		"another gateway":       {"{gateway: {create: false}}", "edge.gateways.svc:443", ""},
		"another Service": {
			"{gateway: {service: {name: edge}}}", service, "loco-worker.yaml: agent.controlPlaneAddress is " + service +
				", and the gateway of loco-control-plane.yaml is at edge.loco-system.svc:443",
		},
		"another namespace": {
			"{gatewayNamespace: edge}", service, "loco-worker.yaml: agent.controlPlaneAddress is " + service +
				", and the gateway of loco-control-plane.yaml is at loco-control-plane.edge.svc:443",
		},
		"another port": {
			"{}", "loco-control-plane.loco-system.svc:8443", "loco-worker.yaml: agent.controlPlaneAddress is " +
				"loco-control-plane.loco-system.svc:8443, and the gateway of loco-control-plane.yaml is at " + service,
		},
		"no gateway": {
			"{gateway: {create: false}}", service, "loco-control-plane.yaml: gateway.create is false" + remove,
		},
		"no TLS": {
			"{certManager: {enabled: false}}", service, "loco-control-plane.yaml: the gateway serves no TLS, with " +
				"certManager.enabled false and gateway.tlsSecretName empty" + remove,
		},
		"PROXY protocol": {
			proxied, service, "loco-control-plane.yaml: gateway.proxyProtocol.mode is optional, which admits only the " +
				"load balancer to the gateway" + remove,
		},
	} {
		t.Run(name, func(t *testing.T) {
			directory := fillIn(t, initialize(t, true))
			values, err := loader.LoadValues(strings.NewReader(test.controlPlane))
			require.NoError(t, err)
			directory.Values[ControlPlane] = loader.MergeMaps(directory.Values[ControlPlane], values)
			directory.Values[Worker] = loader.MergeMaps(
				directory.Values[Worker], map[string]any{"agent": map[string]any{"controlPlaneAddress": test.address}})

			err = cluster.Check(t.Context(), directory, release)
			if test.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, "make these values agree before installing:\n"+test.want)
		})
	}
}

func TestSingleClusterAgentConnectsToTheGatewaysService(t *testing.T) {
	charts, release := NewCharts(), locoRelease(t)
	directory := fillIn(t, initialize(t, true))
	var host, port, address string
	for _, step := range Steps() {
		if step.Release != ControlPlane && step.Release != Worker {
			continue
		}
		manifest, err := charts.render(t.Context(), step, directory.Values[step.Release], release)
		require.NoError(t, err)
		objects, err := decodeObjects([]byte(manifest))
		require.NoError(t, err)
		for _, object := range objects {
			switch {
			case step.Release == ControlPlane && object.GetKind() == "EnvoyProxy":
				_, named, err := unstructured.NestedString(
					object.Object, "spec", "provider", "kubernetes", "envoyService", "name")
				require.NoError(t, err)
				require.False(t, named, "the Service has a name of its own")
			case step.Release == ControlPlane && object.GetKind() == "Gateway":
				// In GatewayNamespace mode, Envoy Gateway gives the Service the Gateway's name and namespace.
				host = object.GetName() + "." + object.GetNamespace() + ".svc"
				listeners, _, err := unstructured.NestedSlice(object.Object, "spec", "listeners")
				require.NoError(t, err)
				for _, item := range listeners {
					listener, ok := item.(map[string]any)
					require.True(t, ok)
					if listener["hostname"] == "api.loco.test" {
						port = fmt.Sprint(listener["port"])
					}
				}
			case object.GetKind() == "Deployment" && object.GetName() == Worker+"-agent":
				var agent appsv1.Deployment
				require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &agent))
				for _, variable := range agent.Spec.Template.Spec.Containers[0].Env {
					if variable.Name == "LOCO_CONTROL_PLANE_ADDRESS" {
						address = variable.Value
					}
				}
			}
		}
	}
	require.Equal(t, "loco-control-plane.loco-system.svc:443", address)
	require.Equal(t, host+":"+port, address)
}

func TestPlaceholdersNameThePathOfEachHostname(t *testing.T) {
	t.Parallel()
	require.Equal(
		t,
		[]string{"admins[1]", "nested.url"},
		placeholders("", map[string]any{
			"admins": []any{"admin@loco.test", "admin@example.com"},
			"nested": map[string]any{"url": "https://api.example.com/v1", "other": "example.community"},
			"port":   443,
			"prefix": "myexample.com",
		}),
	)
}

func TestCredentialPlaceholdersAreWholeWords(t *testing.T) {
	t.Parallel()
	for value, placeholder := range map[string]string{
		"postgres://loco:PASSWORD@db.loco.test/loco": "PASSWORD",
		`{"audience": "CLIENT_ID"}`:                  "CLIENT_ID",
		"SECRET_ACCESS_KEY":                          "SECRET_ACCESS_KEY",
		"MyPASSWORD!":                                "",
		"OLD_PASSWORD":                               "",
	} {
		require.Equal(t, placeholder, placeholderCredential.FindString(value), value)
	}
}

// initialize returns the path of the control plane's directory that locoadm init writes, which with single also holds
// the worker.
func initialize(t *testing.T, single bool) string {
	t.Helper()
	output := filepath.Join(t.TempDir(), "installation")
	require.NoError(t, starter.Init(starter.Options{Output: output, SingleCluster: single, Name: "west"}))
	if single {
		return filepath.Join(output, "west")
	}
	return filepath.Join(output, controlPlaneDirectory)
}

// fillIn edits the starter files at path the way an operator does, and reads them.
func fillIn(t *testing.T, path string) Directory {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(path, "*.yaml"))
	require.NoError(t, err)
	for _, file := range append(files, filepath.Join(path, "secrets", "api-env.yaml")) {
		replaceIn(t, file, "example.com", "loco.test", "PASSWORD", "hunter2", "CLIENT_ID", "loco",
			`region: ""`, "region: us-ca-1",
			"solvers: []", "solvers: [{dns01: {webhook: {groupName: acme.test, solverName: check}}}]")
	}
	directory, err := ReadDirectory(path)
	require.NoError(t, err)
	return directory
}

func replaceIn(t *testing.T, file string, replacements ...string) {
	t.Helper()
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	edited := strings.NewReplacer(replacements...).Replace(string(data))
	require.NoError(t, os.WriteFile(file, []byte(edited), 0600))
}

// locoRelease is a release holding this checkout's Loco charts, and small charts for the rest.
func locoRelease(t *testing.T) Release {
	t.Helper()
	release := publish(t, firstVersion, nil)
	server := registryServer(t)
	tag := map[string]any{"tag": "sha-test"}
	image := map[string]any{imageKey: tag}
	defaults := map[string]map[string]any{
		ControlPlane: {"api": image, "ui": image, "obsProxy": image},
		Worker: {
			"agent": image, "controller": image, "builds": map[string]any{"builderImage": tag},
			"gateway-helm": map[string]any{enabledValue: false},
		},
	}
	for _, name := range []string{ControlPlane, Worker} {
		chart, err := loader.LoadDir(filepath.Join("..", "..", "..", "charts", name))
		require.NoError(t, err)
		values, err := yaml.Marshal(loader.MergeMaps(chart.Values, defaults[name]))
		require.NoError(t, err)
		for _, file := range chart.Raw {
			if file.Name == "values.yaml" {
				file.Data = values
			}
		}
		file, err := chartutil.Save(chart, t.TempDir())
		require.NoError(t, err)
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		release.Artifacts[name] = push(t, server, name, data)
	}
	return release
}

func TestCheckDirectoriesComparesWorkersWithTheirControlPlane(t *testing.T) {
	const shared = "shared"
	charts, release := NewCharts(), locoRelease(t)
	installation := filepath.Dir(initialize(t, false))
	fillIn(t, filepath.Join(installation, controlPlaneDirectory))
	replaceIn(t, filepath.Join(installation, workerDirectory, Worker+".yaml"), "example.com", "loco.test",
		`region: ""`, "region: us-ca-1",
		"solvers: []", "solvers: [{dns01: {webhook: {groupName: acme.test, solverName: check}}}]")
	directories, err := FindDirectories(installation)
	require.NoError(t, err)
	require.NoError(t, charts.CheckDirectories(t.Context(), directories, release))

	workerValues := filepath.Join(installation, workerDirectory, Worker+".yaml")
	replaceIn(t, workerValues, "https://api.loco.test", "https://api.other.test", "region: us-ca-1", "region: us-ca-2")
	directories, err = FindDirectories(installation)
	require.NoError(t, err)
	require.EqualError(t, charts.CheckDirectories(t.Context(), directories, release),
		"make these values agree before installing:\n"+
			"control-plane/loco-control-plane.yaml: controlPlaneHostname is api.loco.test, and env.CONTROL_PLANE_URL in "+
			"worker/loco-worker.yaml is https://api.other.test",
		"a worker on its own cluster has its own region")

	single := fillIn(t, initialize(t, true))
	single.Values[Worker] = loader.MergeMaps(
		single.Values[Worker], map[string]any{globalKey: map[string]any{regionKey: "us-ca-2"}})
	err = charts.CheckDirectories(t.Context(), map[string]Directory{shared: single}, release)
	require.EqualError(t, err, "make these values agree before installing:\n"+
		"shared/loco-control-plane.yaml: platformTelemetry.region is us-ca-1, and global.region in "+
		"shared/loco-worker.yaml is us-ca-2")

	refused := fillIn(t, initialize(t, true))
	refused.Values[ControlPlane] = loader.MergeMaps(
		refused.Values[ControlPlane], map[string]any{"ui": map[string]any{replicaCount: "two"}})
	require.NoError(t, charts.CheckDirectories(t.Context(), map[string]Directory{shared: refused}, release))
	err = charts.CheckRender(t.Context(), map[string]Directory{shared: refused}, release)
	require.ErrorContains(t, err, "shared/loco-control-plane.yaml: loco-control-plane cannot be installed")
	require.ErrorContains(t, err, replicaCount)

	directories["other"] = single
	delete(single.Values, Worker)
	require.ErrorContains(t, charts.CheckDirectories(t.Context(), directories, release),
		"the directories control-plane, other hold one control plane each")
}

func TestCheckDirectoriesNamesEachFileItsPathUnder(t *testing.T) {
	directories, err := FindDirectories(filepath.Join(examples, "gitops"))
	require.NoError(t, err)
	err = NewCharts().CheckDirectories(t.Context(), directories, locoRelease(t))
	require.ErrorContains(t, err, "set these values before installing:\n"+
		"control-plane/loco-control-plane.yaml: api.env.WEB_URL holds an example.com hostname\n")
	require.ErrorContains(
		t,
		err,
		"control-plane/secrets/api-env.yaml: LOCO_REGISTRY_HOST holds an example.com hostname\n"+
			"worker/loco-worker.yaml: certManager.issuer.email holds an example.com hostname\n",
	)
	require.NotContains(t, err.Error(), "make these values agree")
}
