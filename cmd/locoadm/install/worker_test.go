package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	ociname "github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/team-loco/loco/cmd/internal/clitest"
	"github.com/team-loco/loco/cmd/internal/install"
	"github.com/team-loco/loco/cmd/internal/keychain"
	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/gen/go/loco/cluster/v1/clusterv1connect"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
	"github.com/team-loco/loco/gen/go/loco/user/v1/userv1connect"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/gen/go/loco/workspace/v1/workspacev1connect"
	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	testContext = "worker"
	testCode    = "TEST-CODE"
	testAccount = "member@example.test"
	testID      = "00000000-0000-7000-8000-000000000001"
	tokenKey    = "token"
	valueRegion = "region"
	kubeVersion = "apiVersion"
	kubeKind    = "kind"
	freshToken  = "signed-in"
	joinToken   = "loco_j_test"
	testRegion  = "us-ca-1"
	laterRegion = "us-ca-3"
	webHost     = "app.example.test"
	gatewayIP   = "203.0.113.10"
	appsHost    = "*.apps.example.test"
)

// fakeAPI serves a device sign-in and one new cluster registration.
type fakeAPI struct {
	authv1connect.UnimplementedAuthServiceHandler
	configv1connect.UnimplementedConfigServiceHandler
	userv1connect.UnimplementedUserServiceHandler
	orgv1connect.UnimplementedOrgServiceHandler
	workspacev1connect.UnimplementedWorkspaceServiceHandler
	clusterv1connect.UnimplementedClusterAdminServiceHandler
	clusterv1connect.UnimplementedRegionAdminServiceHandler
	clusters []*clusterv1.Cluster
	accepted string
	// denied refuses every cluster request, as the API does for an account without the system admin role.
	denied  bool
	signIns int
	created int
}

func (f *fakeAPI) register(server *connect.Server) {
	authv1connect.RegisterAuthServiceHandler(server, f)
	configv1connect.RegisterConfigServiceHandler(server, f)
	userv1connect.RegisterUserServiceHandler(server, f)
	orgv1connect.RegisterOrgServiceHandler(server, f)
	workspacev1connect.RegisterWorkspaceServiceHandler(server, f)
	clusterv1connect.RegisterClusterAdminServiceHandler(server, f)
	clusterv1connect.RegisterRegionAdminServiceHandler(server, f)
}

func (*fakeAPI) GetConfig(context.Context, *configv1.GetConfigRequest) (*configv1.GetConfigResponse, error) {
	return &configv1.GetConfigResponse{WebAuthEnabled: true}, nil
}

func (f *fakeAPI) StartDeviceLogin(
	context.Context, *authv1.StartDeviceLoginRequest,
) (*authv1.StartDeviceLoginResponse, error) {
	f.signIns++
	return &authv1.StartDeviceLoginResponse{
		DeviceCode: "device", UserCode: testCode, ExpiresIn: 60, VerificationUri: "https://app.example.test/device",
	}, nil
}

func (f *fakeAPI) PollDeviceLogin(
	context.Context, *authv1.PollDeviceLoginRequest,
) (*authv1.PollDeviceLoginResponse, error) {
	f.accepted = freshToken
	return &authv1.PollDeviceLoginResponse{Tokens: &authv1.CLITokens{AccessToken: freshToken, ExpiresIn: 7200}}, nil
}

func (f *fakeAPI) WhoAmI(ctx context.Context, _ *userv1.WhoAmIRequest) (*userv1.WhoAmIResponse, error) {
	info, ok := connect.CallInfoForServerContext(ctx)
	if !ok || info.RequestHeader().Get("Authorization") != "Bearer "+f.accepted {
		return nil, connect.NewError(connect.CodeUnauthenticated, "session is revoked")
	}
	return &userv1.WhoAmIResponse{User: &userv1.User{Id: "user", Email: testAccount}}, nil
}

func (*fakeAPI) ListUserOrgs(context.Context, *orgv1.ListUserOrgsRequest) (*orgv1.ListUserOrgsResponse, error) {
	return &orgv1.ListUserOrgsResponse{Orgs: []*orgv1.Organization{{Id: "org", Name: "Example"}}}, nil
}

func (*fakeAPI) ListOrgWorkspaces(
	context.Context, *workspacev1.ListOrgWorkspacesRequest,
) (*workspacev1.ListOrgWorkspacesResponse, error) {
	return &workspacev1.ListOrgWorkspacesResponse{Workspaces: []*workspacev1.Workspace{{Id: "ws", Name: "Main"}}}, nil
}

func (f *fakeAPI) ListClusters(
	context.Context, *clusterv1.ListClustersRequest,
) (*clusterv1.ListClustersResponse, error) {
	if f.denied {
		return nil, connect.NewError(connect.CodePermissionDenied, "permission denied")
	}
	return &clusterv1.ListClustersResponse{Clusters: f.clusters}, nil
}

func (*fakeAPI) IssueJoinToken(
	_ context.Context, req *clusterv1.IssueJoinTokenRequest,
) (*clusterv1.IssueJoinTokenResponse, error) {
	return &clusterv1.IssueJoinTokenResponse{
		ClusterId: req.GetClusterId(), JoinToken: &clusterv1.JoinToken{Token: joinToken},
	}, nil
}

func (*fakeAPI) ListRegions(context.Context, *clusterv1.ListRegionsRequest) (*clusterv1.ListRegionsResponse, error) {
	return &clusterv1.ListRegionsResponse{}, nil
}

func (f *fakeAPI) CreateCluster(
	_ context.Context, req *clusterv1.CreateClusterRequest,
) (*clusterv1.CreateClusterResponse, error) {
	f.created++
	return &clusterv1.CreateClusterResponse{
		ClusterId: req.GetRequestId(), Name: req.GetName(), Region: testRegion,
		JoinToken: &clusterv1.JoinToken{Token: joinToken},
	}, nil
}

// fakeKubernetes holds one Gateway, the kube-system UID and what the command wrote.
type fakeKubernetes struct {
	hostnames, addresses []string
	writes               atomic.Int32
	// controlPlane has Helm record an installed control plane.
	controlPlane bool
	// secrets holds the data of every Secret written, by path.
	secrets sync.Map
	// listFailures is how many Gateway lists fail before one succeeds.
	listFailures atomic.Int32
}

func (f *fakeKubernetes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		f.writes.Add(1)
		var secret corev1.Secret
		if err := json.NewDecoder(r.Body).Decode(&secret); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.secrets.Store(r.URL.Path, string(secret.Data[tokenKey]))
		fmt.Fprint(w, `{"kind":"Secret","apiVersion":"v1"}`)
		return
	}
	switch r.URL.Path {
	case "/api/v1/namespaces/kube-system":
		fmt.Fprint(
			w,
			`{"kind":"Namespace","apiVersion":"v1","metadata":{"uid":"11111111-1111-4111-8111-111111111111"}}`,
		)
	case "/apis/gateway.networking.k8s.io/v1/gateways":
		if f.listFailures.Add(-1) >= 0 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		listeners, addresses := []any{}, []any{}
		for _, hostname := range f.hostnames {
			listeners = append(listeners, map[string]any{"hostname": hostname})
		}
		for _, address := range f.addresses {
			addresses = append(addresses, map[string]any{"value": address})
		}
		//nolint:errcheck,errchkjson // the client under test reports a broken response
		_ = json.NewEncoder(w).Encode(map[string]any{
			kubeKind: "GatewayList", kubeVersion: "gateway.networking.k8s.io/v1",
			"items": []any{map[string]any{
				kubeKind: "Gateway", kubeVersion: "gateway.networking.k8s.io/v1",
				"spec":   map[string]any{"listeners": listeners},
				"status": map[string]any{"addresses": addresses},
			}},
		})
	case "/api":
		fmt.Fprint(w, `{"kind":"APIVersions","versions":["v1"]}`)
	case "/api/v1":
		fmt.Fprint(w, `{"kind":"APIResourceList","groupVersion":"v1","resources":[]}`)
	case "/apis":
		fmt.Fprint(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`)
	case "/version":
		fmt.Fprint(w, `{"major":"1","minor":"37","gitVersion":"v1.37.0"}`)
	case "/apis/apps/v1/deployments":
		fmt.Fprint(w, `{"kind":"DeploymentList","apiVersion":"apps/v1","items":[]}`)
	case "/api/v1/namespaces/loco-system/secrets",
		"/api/v1/namespaces/cert-manager/secrets",
		"/api/v1/namespaces/cnpg-system/secrets":
		items := []any{}
		if f.controlPlane {
			items = append(items, helmRecord())
		}
		//nolint:errcheck,errchkjson // the client under test reports a broken response
		_ = json.NewEncoder(w).Encode(map[string]any{kubeKind: "SecretList", kubeVersion: "v1", "items": items})
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":404,"reason":"NotFound"}`)
	}
}

// helmRecord is the Secret Helm keeps for an installed control plane.
func helmRecord() map[string]any {
	record := &bytes.Buffer{}
	compressed := gzip.NewWriter(record)
	fmt.Fprintf(compressed, `{"name":%q,"version":1,"info":{"status":"deployed"}}`, install.ControlPlane)
	if err := compressed.Close(); err != nil {
		panic(err)
	}
	return map[string]any{
		"metadata": map[string]any{
			"name": "sh.helm.release.v1." + install.ControlPlane + ".v1",
			"labels": map[string]any{
				"owner":   "helm",
				"name":    install.ControlPlane,
				"version": "1",
				"status":  "deployed",
			},
		},
		"data": map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(record.Bytes()))},
	}
}

func connectTo(t *testing.T, kubernetes http.Handler) *install.Cluster {
	t.Helper()
	server := httptest.NewServer(kubernetes)
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "config")
	if err := clientcmd.WriteToFile(clientcmdapi.Config{
		Clusters:  map[string]*clientcmdapi.Cluster{testContext: {Server: server.URL}},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{testContext: {}},
		Contexts:  map[string]*clientcmdapi.Context{testContext: {Cluster: testContext, AuthInfo: testContext}},
	}, path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	cluster, err := install.Connect(testContext)
	if err != nil {
		t.Fatal(err)
	}
	return cluster
}

func testCommand(t *testing.T, ctx context.Context) (*cobra.Command, *bytes.Buffer) {
	t.Helper()
	command := Command()
	if err := command.ParseFlags([]string{"./us-ca-1", "--kube-context", testContext}); err != nil {
		t.Fatal(err)
	}
	command.SetContext(ctx)
	output := &bytes.Buffer{}
	command.SetOut(output)
	return command, output
}

func workerDirectory(api, region string) install.Directory {
	return install.Directory{Name: testRegion, Values: map[string]map[string]any{install.Worker: {
		"env":    map[string]any{"CONTROL_PLANE_URL": api},
		"agent":  map[string]any{"joinToken": map[string]any{"existingSecret": "worker-token", "secretKey": tokenKey}},
		"global": map[string]any{valueRegion: region, "domain": map[string]any{"apps": []any{"apps.example.test"}}},
	}}}
}

func singleCluster(api string, publishDNS bool) install.Directory {
	directory := workerDirectory(api, testRegion)
	directory.Values[install.ControlPlane] = map[string]any{
		"dns": map[string]any{"enabled": publishDNS}, "platformTelemetry": map[string]any{valueRegion: testRegion},
	}
	return directory
}

// controlPlaneDirectory installs only a control plane, at appsHost.
func controlPlaneDirectory(publishDNS bool) install.Directory {
	directory := singleCluster("", publishDNS)
	delete(directory.Values, install.Worker)
	directory.Values[install.ControlPlane]["controlPlaneHostname"] = appsHost
	return directory
}

// captureStdout returns what run prints to the process's stdout, where the sign-in writes.
func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	stdout := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = stdout }()
	run()
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestWorkerRegistersAfterSigningIn(t *testing.T) {
	for name, signedOut := range map[string]bool{"no session": true, "session the API revoked": false} {
		t.Run(name, func(t *testing.T) {
			api, kubernetes := &fakeAPI{}, &fakeKubernetes{}
			endpoint, _ := clitest.Endpoint(t, api.register)
			if signedOut {
				store, err := keychain.ForCurrentUser()
				if err != nil {
					t.Fatal(err)
				}
				if err = store.Delete(); err != nil {
					t.Fatal(err)
				}
			}
			cluster := connectTo(t, kubernetes)
			command, output := testCommand(t, t.Context())
			directory := workerDirectory(endpoint, testRegion)
			printed := captureStdout(t, func() {
				if err := checkWorker(command, cluster, directory, directory.Name); err != nil {
					t.Fatal(err)
				}
			})
			if want := "or open https://app.example.test/device and enter the code " + testCode; !strings.Contains(
				printed,
				want,
			) {
				t.Fatalf("sign-in printed %q, want %q", printed, want)
			}
			if api.created != 0 || kubernetes.writes.Load() != 0 {
				t.Fatal("the check registered or changed the worker")
			}
			if err := registerWorker(command, cluster, directory, directory.Name); err != nil {
				t.Fatal(err)
			}
			if api.signIns != 1 {
				t.Fatalf("signed in %d times, want once", api.signIns)
			}
			if api.created != 1 || kubernetes.writes.Load() != 1 {
				t.Fatalf("registrations %d, writes %d; want one each", api.created, kubernetes.writes.Load())
			}
			delivered, _ := kubernetes.secrets.Load("/api/v1/namespaces/loco-system/secrets/worker-token")
			if delivered != joinToken {
				t.Fatalf("the Secret the chart mounts holds %v, want the join token", delivered)
			}
			if strings.Contains(output.String(), joinToken) ||
				!strings.Contains(output.String(), "delivered its join token") {
				t.Fatalf("output = %q", output)
			}
		})
	}
}

func TestWorkerWhoseAgentReadsNoTokenIsRefused(t *testing.T) {
	api, kubernetes := &fakeAPI{}, &fakeKubernetes{}
	endpoint, session := clitest.Endpoint(t, api.register)
	api.accepted = session
	cluster := connectTo(t, kubernetes)
	for name, directory := range map[string]install.Directory{
		"worker": workerDirectory(endpoint, testRegion), "fresh single cluster": singleCluster(endpoint, false),
	} {
		delete(directory.Values[install.Worker], "agent")
		command, _ := testCommand(t, t.Context())
		if err := checkWorker(command, cluster, directory, directory.Name); !errors.Is(err, errNoTokenSecret) {
			t.Errorf("%s: err = %v, want %v", name, err, errNoTokenSecret)
		}
	}
}

func TestDeniedAccountIsNamedWithTheWayToSignInAgain(t *testing.T) {
	api := &fakeAPI{denied: true}
	endpoint, session := clitest.Endpoint(t, api.register)
	api.accepted = session
	cluster, single := connectTo(t, &fakeKubernetes{}), singleCluster(endpoint, false)
	single.Values[install.ControlPlane]["api"] = map[string]any{"env": map[string]any{"WEB_URL": "https://" + webHost}}
	for login, directory := range map[string]install.Directory{
		"locoadm login,": workerDirectory(endpoint, testRegion),
		"locoadm login --api " + endpoint + " --web https://" + webHost + ",": single,
	} {
		command, _ := testCommand(t, t.Context())
		_, err := planWorker(command, cluster, directory, directory.Name)
		if err == nil {
			t.Fatal("an account the API denies got a plan")
		}
		for _, want := range []string{testAccount, login} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to name %q", err, want)
			}
		}
	}
}

func TestPausedWorkerIsRegisteredAndNamed(t *testing.T) {
	for name, active := range map[string]bool{"paused": false, "active": true} {
		t.Run(name, func(t *testing.T) {
			api := &fakeAPI{clusters: []*clusterv1.Cluster{
				{Id: testID, Name: testRegion, Region: testRegion, IsActive: active},
			}}
			endpoint, session := clitest.Endpoint(t, api.register)
			api.accepted = session
			directory := workerDirectory(endpoint, testRegion)
			command, output := testCommand(t, t.Context())
			if err := registerWorker(command, connectTo(t, &fakeKubernetes{}), directory, directory.Name); err != nil {
				t.Fatal(err)
			}
			if named := strings.Contains(output.String(), "locoadm cluster resume "+testID); named == active {
				t.Fatalf("active %t, output = %q", active, output)
			}
		})
	}
}

// testRelease publishes charts without objects to a registry of its own.
func testRelease(t *testing.T) install.Release {
	t.Helper()
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	release := install.Release{Version: "v0.0.1", Artifacts: map[string]string{}, Images: map[string]string{}}
	for _, image := range platformrelease.Images {
		release.Images[image] = "registry.example.test/" + image + "@sha256:" + strings.Repeat("a", 64)
	}
	artifacts := map[string]string{}
	for _, name := range platformrelease.CRDs {
		artifacts[name] = "crd.yaml"
	}
	for _, chart := range platformrelease.Charts {
		artifacts[chart.Artifact] = chart.Release + "/Chart.yaml"
	}
	for artifact, file := range artifacts {
		content := fmt.Sprintf("apiVersion: v2\nname: %s\nversion: 1.0.0\n", filepath.Dir(file))
		if slices.Contains(platformrelease.CRDs, artifact) {
			content = fmt.Sprintf(
				"apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: %s}\n", artifact,
			)
		}
		data := &bytes.Buffer{}
		compressed := gzip.NewWriter(data)
		archive := tar.NewWriter(compressed)
		if err := archive.WriteHeader(&tar.Header{Name: file, Mode: 0600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(archive, content)
		if err := errors.Join(archive.Close(), compressed.Close()); err != nil {
			t.Fatal(err)
		}
		image, err := mutate.AppendLayers(empty.Image, static.NewLayer(data.Bytes(), types.OCILayer))
		if err != nil {
			t.Fatal(err)
		}
		digest, err := image.Digest()
		if err != nil {
			t.Fatal(err)
		}
		reference, err := ociname.NewDigest(
			strings.TrimPrefix(server.URL, "http://") + "/" + artifact + "@" + digest.String(),
		)
		if err != nil {
			t.Fatal(err)
		}
		if err = remote.Write(reference, image); err != nil {
			t.Fatal(err)
		}
		release.Artifacts[artifact] = reference.String()
	}
	return release
}

func TestRefusedWorkerLeavesTheClusterUnchanged(t *testing.T) {
	api, kubernetes := &fakeAPI{}, &fakeKubernetes{}
	endpoint, session := clitest.Endpoint(t, api.register)
	api.accepted = session
	command, _ := testCommand(t, t.Context())
	directory := workerDirectory(endpoint, laterRegion)
	err := run(command, connectTo(t, kubernetes), directory, testRelease(t), directory.Name)
	if err == nil || !strings.Contains(err.Error(), "global.region") {
		t.Fatalf("err = %v, want the region's setting", err)
	}
	if writes := kubernetes.writes.Load(); writes != 0 {
		t.Fatalf("the refused installation wrote to the cluster %d times", writes)
	}
}

func TestInstallChecksTheNodesBeforeItChangesTheCluster(t *testing.T) {
	kubernetes := &fakeKubernetes{}
	cluster := connectTo(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"kind":"NodeList","apiVersion":"v1","items":[{"metadata":{"name":"worker-1"}}]}`)
		case "/api/v1/namespaces/default/pods":
			w.WriteHeader(http.StatusForbidden)
		default:
			kubernetes.ServeHTTP(w, r)
		}
	}))
	command, _ := testCommand(t, t.Context())
	directory := singleCluster("https://api.example.test", false)
	err := run(command, cluster, directory, testRelease(t), directory.Name)
	if err == nil || !strings.Contains(err.Error(), "create a test Pod") {
		t.Fatalf("err = %v, want the refused test Pod", err)
	}
	if writes := kubernetes.writes.Load(); writes != 0 {
		t.Fatalf("the installation wrote to the cluster %d times before the check", writes)
	}
}

func TestSingleClusterWorkerWaitsForTheAPI(t *testing.T) {
	api := &fakeAPI{}
	endpoint, session := clitest.Endpoint(t, api.register)
	api.accepted = session
	var asked atomic.Int32
	public := serveAPI(t, endpoint, func() bool { return asked.Add(1) > 1 })
	store, err := keychain.ForCurrentUser()
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Set(
		keychain.UserToken{Host: public, Token: session, ExpiresAt: time.Now().Add(time.Hour)},
	); err != nil {
		t.Fatal(err)
	}
	command, output := testCommand(t, t.Context())
	directory := singleCluster(public, false)
	if err = prepareWorker(command, connectTo(t, &fakeKubernetes{}), directory, directory.Name); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Waiting for "+public) || api.created != 1 {
		t.Fatalf("registrations %d, output = %q", api.created, output)
	}
}

// serveAPI puts a readiness URL in front of the API at endpoint and returns the public URL.
func serveAPI(t *testing.T, endpoint string, ready func() bool) string {
	t.Helper()
	backend, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	rpcs := httputil.NewSingleHostReverseProxy(backend)
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/readyz":
			rpcs.ServeHTTP(w, r)
		case !ready():
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(public.Close)
	return public.URL
}

func TestSingleClusterCheckAsksOnlyAnAPIThatAnswers(t *testing.T) {
	for _, tc := range []struct {
		name              string
		installed, answer bool
		region, want      string
	}{
		{name: "API answers", installed: true, answer: true, region: laterRegion, want: "platformTelemetry.region"},
		{name: "API is down", installed: true, region: laterRegion},
		{name: "no control plane", region: laterRegion},
		{name: "another installation answers", answer: true, region: laterRegion},
		{name: "no control plane and no region code", region: "california", want: "platformTelemetry.region"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, kubernetes := &fakeAPI{}, &fakeKubernetes{controlPlane: tc.installed}
			endpoint, _ := clitest.Endpoint(t, api.register)
			directory := singleCluster(serveAPI(t, endpoint, func() bool { return tc.answer }), false)
			directory.Values[install.Worker]["global"] = map[string]any{valueRegion: tc.region}
			command, _ := testCommand(t, t.Context())
			err := checkWorker(command, connectTo(t, kubernetes), directory, directory.Name)
			if (tc.want == "") != (err == nil) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
			if err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
			if asked := api.signIns > 0; asked != (tc.installed && tc.answer) {
				t.Fatalf("asked the API: %t, want %t", asked, !asked)
			}
			if kubernetes.writes.Load() != 0 {
				t.Fatal("the check changed the cluster")
			}
		})
	}
}

func TestRegionErrorNamesEveryValuesFile(t *testing.T) {
	directory := singleCluster("https://api.example.test", false)
	settings := target(directory, "one").RegionSettings
	for _, want := range []string{
		"global.region in loco-worker.yaml", "platformTelemetry.region in loco-control-plane.yaml",
	} {
		if !strings.Contains(settings, want) {
			t.Errorf("region settings %q lack %q", settings, want)
		}
	}
}

func TestAwaitControlPlanePrintsRecordsUntilTheAPIAnswers(t *testing.T) {
	for name, publishDNS := range map[string]bool{"operator creates records": false, "Loco publishes records": true} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/readyz" || asked.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}))
			defer api.Close()
			cluster := connectTo(t, &fakeKubernetes{
				hostnames: []string{"127.0.0.1", webHost, webHost},
				addresses: []string{gatewayIP, "2001:db8::1"},
			})
			command, output := testCommand(t, t.Context())
			if err := awaitControlPlane(command, cluster, singleCluster(api.URL, publishDNS)); err != nil {
				t.Fatal(err)
			}
			rows := strings.Count(output.String(), "app.example.test")
			if publishDNS {
				if rows != 0 {
					t.Fatalf("printed records Loco publishes: %s", output)
				}
				return
			}
			if rows != 2 {
				t.Fatalf("records = %s, want one per address of %s", output, webHost)
			}
			for _, want := range []string{webHost + "  A     " + gatewayIP, webHost + "  AAAA  2001:db8::1"} {
				if !strings.Contains(output.String(), want) {
					t.Errorf("records %s lack %q", output, want)
				}
			}
		})
	}
}

func TestInterruptedWaitNamesTheCommandToRerun(t *testing.T) {
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		interrupt()
	}))
	defer api.Close()
	command, _ := testCommand(t, ctx)
	if err := errors.Join(
		command.Flags().Set("device", "true"), command.Flags().Set("release", "my release.json"),
	); err != nil {
		t.Fatal(err)
	}
	cluster, want := connectTo(
		t,
		&fakeKubernetes{},
	), "install ./us-ca-1 --kube-context worker --release 'my release.json' --device"
	err := awaitControlPlane(command, cluster, singleCluster(api.URL, false))
	if err == nil || !strings.Contains(err.Error(), "run "+want) {
		t.Fatalf("err = %v, want the command to rerun", err)
	}
	err = showRecords(command, cluster, workerDirectory("", ""), time.Minute)
	if err == nil || !strings.Contains(err.Error(), "run "+want) {
		t.Fatalf("err = %v, want the command to rerun", err)
	}
}

func TestAwaitControlPlaneOutlastsGatewayProblems(t *testing.T) {
	var asked atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer api.Close()
	kubernetes := &fakeKubernetes{hostnames: []string{webHost}, addresses: []string{gatewayIP}}
	kubernetes.listFailures.Store(1)
	command, output := testCommand(t, t.Context())
	if err := awaitControlPlane(command, connectTo(t, kubernetes), singleCluster(api.URL, false)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"list Gateways", "no Gateway on this cluster serves 127.0.0.1"} {
		want = "it answers HTTP 503; " + want
		if !strings.Contains(output.String(), want) {
			t.Errorf("output %q lacks %q", output, want)
		}
	}
}

func TestRecordsOfAFinishedInstallation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		addresses []string
		directory install.Directory
		want      string
		failures  int32
	}{
		{"load balancer hostname", []string{"lb.example.net"}, workerDirectory("", ""),
			appsHost + "  CNAME  lb.example.net", 0},
		{"late address", []string{gatewayIP}, workerDirectory("", ""), appsHost + "  A  " + gatewayIP, 1},
		{"no address yet", nil, workerDirectory("", ""), "the Gateway of " + appsHost + " has no address; to print them", 0},
		{"control plane", []string{gatewayIP}, controlPlaneDirectory(false), appsHost + "  A  " + gatewayIP, 1},
		{"control plane published by Loco", []string{gatewayIP}, controlPlaneDirectory(true), "", 0},
		{"published by Loco", []string{gatewayIP}, singleCluster("", true), "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kubernetes := &fakeKubernetes{hostnames: []string{appsHost}, addresses: tc.addresses}
			kubernetes.listFailures.Store(tc.failures)
			cluster := connectTo(t, kubernetes)
			command, output := testCommand(t, t.Context())
			if err := showRecords(command, cluster, tc.directory, 3*time.Second); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), tc.want) || (tc.want == "") != (output.Len() == 0) {
				t.Fatalf("output = %q, want %q", output, tc.want)
			}
		})
	}
}
