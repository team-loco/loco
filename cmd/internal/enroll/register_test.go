package enroll

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"

	"github.com/team-loco/loco/cmd/internal/clitest"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/gen/go/loco/cluster/v1/clusterv1connect"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	thisCluster  = "11111111-1111-4111-8111-111111111111"
	otherCluster = "22222222-2222-4222-8222-222222222222"
	workerName   = "worker-a"
	california   = "us-ca-1"
	existingID   = "00000000-0000-7000-8000-000000000001"
	settings     = "global.region in loco-worker.yaml"
	tokenPrefix  = "loco_j_"
)

var target = Target{Name: workerName, Region: california, RegionSettings: settings}

// fakeAPI keeps registrations the way the API does: a request ID is the cluster's ID, a new region is
// numbered after the highest known one, and only the newest token of a registration is valid.
type fakeAPI struct {
	clusterv1connect.UnimplementedClusterAdminServiceHandler
	clusterv1connect.UnimplementedRegionAdminServiceHandler
	clusters []*clusterv1.Cluster
	regions  []string
	tokens   map[string]string
	issued   int
	created  int
	expired  bool
	// beforeCreate runs before a registration, as another operator's request would.
	beforeCreate func()
}

func (f *fakeAPI) token(id string) *clusterv1.JoinToken {
	f.issued++
	f.tokens[id] = fmt.Sprintf("%s%d", tokenPrefix, f.issued)
	expires := time.Now().Add(time.Hour)
	if f.expired {
		expires = time.Now().Add(-time.Minute)
	}
	return &clusterv1.JoinToken{Token: f.tokens[id], ExpiresAt: timestamppb.New(expires)}
}

func (f *fakeAPI) find(id string) *clusterv1.Cluster {
	for _, cluster := range f.clusters {
		if cluster.GetId() == id {
			return cluster
		}
	}
	return nil
}

func (f *fakeAPI) ListClusters(
	context.Context, *clusterv1.ListClustersRequest,
) (*clusterv1.ListClustersResponse, error) {
	return &clusterv1.ListClustersResponse{Clusters: f.clusters}, nil
}

func (f *fakeAPI) ListRegions(context.Context, *clusterv1.ListRegionsRequest) (*clusterv1.ListRegionsResponse, error) {
	response := &clusterv1.ListRegionsResponse{}
	for _, code := range f.regions {
		response.Regions = append(response.Regions, &clusterv1.Region{Code: code})
	}
	return response, nil
}

func (f *fakeAPI) CreateCluster(
	_ context.Context, req *clusterv1.CreateClusterRequest,
) (*clusterv1.CreateClusterResponse, error) {
	if f.beforeCreate != nil {
		f.beforeCreate()
	}
	cluster := f.find(req.GetRequestId())
	if cluster.GetRemovedAt() != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "cluster registration is removed")
	}
	if cluster == nil {
		region := req.GetRegion()
		if spec := req.GetNewRegion(); spec != nil {
			number := 1
			for slices.Contains(f.regions, fmt.Sprintf("%s-%s-%d", spec.GetCountry(), spec.GetSubdivision(), number)) {
				number++
			}
			region = fmt.Sprintf("%s-%s-%d", spec.GetCountry(), spec.GetSubdivision(), number)
			f.regions = append(f.regions, region)
		} else if region != localRegion && !slices.Contains(f.regions, region) {
			return nil, connect.NewError(connect.CodeNotFound, "region has no cluster")
		}
		cluster = &clusterv1.Cluster{Id: req.GetRequestId(), Name: req.GetName(), Region: region, IsActive: true}
		f.clusters = append(f.clusters, cluster)
		f.created++
	}
	return &clusterv1.CreateClusterResponse{
		ClusterId: cluster.GetId(), Name: cluster.GetName(), Region: cluster.GetRegion(),
		JoinToken: f.token(cluster.GetId()),
	}, nil
}

func (f *fakeAPI) IssueJoinToken(
	_ context.Context, req *clusterv1.IssueJoinTokenRequest,
) (*clusterv1.IssueJoinTokenResponse, error) {
	return &clusterv1.IssueJoinTokenResponse{ClusterId: req.GetClusterId(), JoinToken: f.token(req.GetClusterId())}, nil
}

func (f *fakeAPI) PauseCluster(
	_ context.Context, req *clusterv1.PauseClusterRequest,
) (*clusterv1.PauseClusterResponse, error) {
	f.find(req.GetClusterId()).IsActive = false
	return &clusterv1.PauseClusterResponse{}, nil
}

func (f *fakeAPI) RemoveCluster(
	_ context.Context, req *clusterv1.RemoveClusterRequest,
) (*clusterv1.RemoveClusterResponse, error) {
	cluster := f.find(req.GetClusterId())
	if cluster.GetIsActive() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "cluster is not paused")
	}
	cluster.RemovedAt = timestamppb.Now()
	return &clusterv1.RemoveClusterResponse{}, nil
}

// fakeWorker is a Kubernetes API holding the kube-system UID and the Secrets of loco-system.
type fakeWorker struct {
	secrets map[string]map[string][]byte
	// denied answers every Secret write with an error that repeats the submitted token.
	denied bool
}

func (f *fakeWorker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	status := func(code int, reason, message string) {
		w.WriteHeader(code)
		//nolint:errcheck,errchkjson // the client under test reports a broken response
		_ = json.NewEncoder(w).Encode(map[string]any{
			"kind":       "Status",
			"apiVersion": "v1",
			"status":     "Failure",
			"code":       code,
			"reason":     reason,
			"message":    message,
		})
	}
	name, isSecret := strings.CutPrefix(r.URL.Path, "/api/v1/namespaces/loco-system/secrets/")
	switch {
	case r.URL.Path == "/api/v1/namespaces/kube-system":
		fmt.Fprintf(w, `{"kind":"Namespace","apiVersion":"v1","metadata":{"name":"kube-system","uid":%q}}`, thisCluster)
	case isSecret && r.Method == http.MethodPatch:
		var secret corev1.Secret
		if err := json.NewDecoder(r.Body).Decode(&secret); err != nil {
			status(http.StatusBadRequest, "BadRequest", err.Error())
			return
		}
		if f.denied {
			status(http.StatusForbidden, "Forbidden", string(secret.Data[TokenKey]))
			return
		}
		f.secrets[name] = secret.Data
		//nolint:errcheck,errchkjson // the client under test reports a broken response
		_ = json.NewEncoder(w).Encode(secret)
	case isSecret && f.secrets[name] != nil:
		//nolint:errcheck,errchkjson // the client under test reports a broken response
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Secret", "apiVersion": "v1", "data": f.secrets[name]})
	default:
		status(http.StatusNotFound, "NotFound", "not found")
	}
}

type fixture struct {
	api     *fakeAPI
	cluster *fakeWorker
	clients *rpc.Clients
	worker  *Worker
}

func newFixture(t *testing.T, regions []string, clusters ...*clusterv1.Cluster) *fixture {
	t.Helper()
	f := &fixture{
		api:     &fakeAPI{clusters: clusters, regions: regions, tokens: map[string]string{}},
		cluster: &fakeWorker{secrets: map[string]map[string][]byte{}},
	}
	host, token := clitest.Endpoint(t, func(server *connect.Server) {
		clusterv1connect.RegisterClusterAdminServiceHandler(server, f.api)
		clusterv1connect.RegisterRegionAdminServiceHandler(server, f.api)
	})
	f.clients = rpc.ForHost(host, token)
	kubernetes := httptest.NewServer(f.cluster)
	t.Cleanup(kubernetes.Close)
	var err error
	f.worker, err = NewWorker(&rest.Config{Host: kubernetes.URL}, "worker", Namespace, TokenSecret)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) run(t *testing.T) error {
	t.Helper()
	plan, err := Plan(t.Context(), f.clients, f.worker, target)
	if err != nil {
		return err
	}
	_, err = plan.Apply(t.Context())
	return err
}

func (f *fixture) delivered() string {
	return string(f.cluster.secrets[TokenSecret][TokenKey])
}

// storeAgentKey stores a new agent key in the cluster and returns its fingerprint.
func (f *fixture) storeAgentKey(t *testing.T) string {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.cluster.secrets[agentKeySecret] = map[string][]byte{agentPrivateKey: private}
	sum := sha256.Sum256(public)
	return hex.EncodeToString(sum[:])
}

func registered(change func(*clusterv1.Cluster)) *clusterv1.Cluster {
	cluster := &clusterv1.Cluster{Id: existingID, Name: workerName, Region: california, IsActive: true}
	change(cluster)
	return cluster
}

func pending(*clusterv1.Cluster) {}

func TestRerunKeepsOneRegistrationAndDeliversAValidToken(t *testing.T) {
	f := newFixture(t, nil)
	for range 3 {
		if err := f.run(t); err != nil {
			t.Fatal(err)
		}
		if len(f.api.clusters) != 1 || f.api.clusters[0].GetRegion() != california {
			t.Fatalf("registrations = %v, want one in %s", f.api.clusters, california)
		}
		if want := f.api.tokens[f.api.clusters[0].GetId()]; want == "" || f.delivered() != want {
			t.Fatalf("delivered token %q, want the registration's newest %q", f.delivered(), want)
		}
	}
}

func TestRegistrationMadeByHandGetsItsToken(t *testing.T) {
	f := newFixture(t, []string{california}, registered(pending))
	if err := f.run(t); err != nil {
		t.Fatal(err)
	}
	if f.api.created != 0 || f.delivered() == "" || f.delivered() != f.api.tokens[existingID] {
		t.Fatalf("created %d, delivered %q, want a token for the existing registration", f.api.created, f.delivered())
	}
}

func TestAttemptWhoseRegistrationWasNotListedReusesIt(t *testing.T) {
	f := newFixture(t, nil)
	plans := make([]*Registration, 0, 2)
	for range 2 {
		plan, err := Plan(t.Context(), f.clients, f.worker, target)
		if err != nil {
			t.Fatal(err)
		}
		plans = append(plans, plan)
	}
	for _, plan := range plans {
		if _, err := plan.Apply(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if f.api.created != 1 {
		t.Fatalf("two attempts made %d registrations, want 1", f.api.created)
	}
}

func TestEnrolledWorkerGetsNoToken(t *testing.T) {
	cluster := registered(func(c *clusterv1.Cluster) { c.ClusterKey = thisCluster })
	f := newFixture(t, []string{california}, cluster)
	cluster.AgentKeyFingerprint = new(f.storeAgentKey(t))
	if err := f.run(t); err != nil {
		t.Fatal(err)
	}
	if f.api.issued != 0 || f.delivered() != "" {
		t.Fatalf("issued %d tokens to an enrolled worker", f.api.issued)
	}
}

func TestWorkerWithoutItsEnrolledKeyGetsAToken(t *testing.T) {
	for name, stored := range map[string]bool{"key missing": false, "key replaced": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, []string{california}, registered(func(c *clusterv1.Cluster) {
				c.ClusterKey, c.AgentKeyFingerprint = thisCluster, new("enrolled-key")
			}))
			if stored {
				f.storeAgentKey(t)
			}
			if err := f.run(t); err != nil {
				t.Fatal(err)
			}
			if f.api.created != 0 || f.delivered() == "" || f.delivered() != f.api.tokens[existingID] {
				t.Fatalf("created %d, delivered %q", f.api.created, f.delivered())
			}
		})
	}
}

func TestRegistrationStopsBeforeChangingAnything(t *testing.T) {
	regions := []string{california}
	for _, tc := range []struct {
		name     string
		regions  []string
		clusters []*clusterv1.Cluster
		want     []string
	}{
		{
			"name of another Kubernetes cluster", regions,
			[]*clusterv1.Cluster{registered(func(c *clusterv1.Cluster) { c.ClusterKey = otherCluster })},
			[]string{"runs on a different Kubernetes cluster", "cluster remove " + existingID},
		},
		{
			"cluster registered under another name", regions,
			[]*clusterv1.Cluster{registered(func(c *clusterv1.Cluster) { c.ClusterKey, c.Name = thisCluster, "first" })},
			[]string{"already registered as first; pass --name first"},
		},
		{
			"cluster removed", regions,
			[]*clusterv1.Cluster{registered(func(c *clusterv1.Cluster) {
				c.ClusterKey, c.RemovedAt = thisCluster, timestamppb.Now()
			})},
			[]string{"cluster restore " + existingID},
		},
		{
			"two pending registrations", regions,
			[]*clusterv1.Cluster{
				registered(pending),
				registered(func(c *clusterv1.Cluster) { c.Id = otherCluster }),
			},
			[]string{existingID, otherCluster},
		},
		{
			"registered in another region", []string{"us-tx-1"},
			[]*clusterv1.Cluster{registered(func(c *clusterv1.Cluster) { c.Region = "us-tx-1" })},
			[]string{"set " + settings + " to us-tx-1"},
		},
		{
			"region the API would number differently", []string{"us-ca-2"}, nil,
			[]string{"set " + settings + " to us-ca-3"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.regions, tc.clusters...)
			err := f.run(t)
			if err == nil {
				t.Fatal("registration succeeded")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
			if f.api.created+f.api.issued != 0 || len(f.cluster.secrets) != 0 {
				t.Fatal("a refused registration changed the API or the cluster")
			}
		})
	}
}

func TestRegionTakenDuringRegistration(t *testing.T) {
	f := newFixture(t, nil)
	f.api.beforeCreate = func() { f.api.regions = append(f.api.regions, california) }
	err := f.run(t)
	if err == nil || !strings.Contains(err.Error(), "run the same command again to join "+california) ||
		!strings.Contains(err.Error(), "us-ca-2 stays taken") {
		t.Fatalf("err = %v", err)
	}
	if len(f.api.clusters) != 1 || f.api.clusters[0].GetRemovedAt() == nil || f.delivered() != "" {
		t.Fatalf("registrations = %v, want the misplaced one removed and no token delivered", f.api.clusters)
	}
	f.api.beforeCreate = nil
	if err = f.run(t); err != nil {
		t.Fatal(err)
	}
	if joined := f.api.clusters[1]; joined.GetRegion() != california || f.delivered() != f.api.tokens[joined.GetId()] {
		t.Fatalf("rerun registered %v, want a cluster in %s", joined, california)
	}
}

func TestRemovedPendingRegistrationIsReplaced(t *testing.T) {
	f := newFixture(t, nil)
	if err := f.run(t); err != nil {
		t.Fatal(err)
	}
	f.api.clusters[0].RemovedAt = timestamppb.Now()
	if err := f.run(t); err != nil {
		t.Fatal(err)
	}
	if f.api.created != 2 {
		t.Fatalf("registrations = %v, want a new one after the removal", f.api.clusters)
	}
}

func TestDeliveryErrorsHoldNoToken(t *testing.T) {
	for name, tc := range map[string]struct {
		denied, expired bool
		want            string
	}{
		"server repeats the token": {denied: true, want: "Kubernetes HTTP 403"},
		"token expired":            {expired: true, want: "join token has expired"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.cluster.denied, f.api.expired = tc.denied, tc.expired
			err := f.run(t)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tokenPrefix) {
				t.Fatalf("err = %v, want %q without a token", err, tc.want)
			}
		})
	}
}

func TestCheckFirstRegion(t *testing.T) {
	for region, valid := range map[string]bool{
		"us-ca-1": true, "local-1": true, "us-ca-2": false, "us-ca-01": false, "california": false, "US-ca-1": false,
	} {
		if err := CheckFirstRegion(Target{Region: region}); (err == nil) != valid {
			t.Errorf("CheckFirstRegion(%s) = %v, want valid %t", region, err, valid)
		}
	}
}
