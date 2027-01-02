package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectinprocess"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/durationpb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/team-loco/loco/agent/pkg/identity"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	"github.com/team-loco/loco/internal/clusterassertion"
)

const testAssertionTTL = time.Minute

var errRejectedCall = errors.New("call lacks a valid fresh assertion")

type fakeRegistrar struct {
	agentv1connect.UnimplementedAgentServiceHandler
	t                *testing.T
	clusterKey       string
	clusterID        string
	joinToken        string
	publicKey        ed25519.PublicKey
	jtis             map[string]bool
	enrolled         int
	asserted         int
	recovered        int
	synced           int
	enrollmentTokens chan string
	// assertedErr, when set, answers every registration by assertion before checking it.
	assertedErr error
	// reassignedID, when set, is the cluster ID a registration by assertion returns.
	reassignedID string
}

func (f *fakeRegistrar) verify(ctx context.Context) error {
	return f.verifyAs(ctx, f.clusterID)
}

func (f *fakeRegistrar) verifyAs(ctx context.Context, issuer string) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	token, ok := strings.CutPrefix(info.RequestHeader().Get("Authorization"), "Bearer ")
	if !ok || f.publicKey == nil {
		return connect.NewError(connect.CodeUnauthenticated, errRejectedCall.Error())
	}
	claims, err := clusterassertion.Verify(token, f.publicKey, time.Now(), testAssertionTTL)
	if err != nil || claims.ClusterID != issuer || f.jtis[claims.ID] {
		return connect.NewError(connect.CodeUnauthenticated, errRejectedCall.Error())
	}
	f.jtis[claims.ID] = true
	return nil
}

func (f *fakeRegistrar) Register(
	ctx context.Context,
	req *agentv1.RegisterRequest,
) (*agentv1.RegisterResponse, error) {
	if req.GetClusterKey() != f.clusterKey {
		f.t.Errorf("cluster key %q", req.GetClusterKey())
	}
	if !slices.Equal(req.GetDomains(), []string{testServedDomain}) {
		f.t.Errorf("domains %v, want [%s]", req.GetDomains(), testServedDomain)
	}
	if req.GetRegion() != testRegion {
		f.t.Errorf("region %q, want %s", req.GetRegion(), testRegion)
	}
	if !req.GetObjectStore() {
		f.t.Error("registration does not report the object store")
	}
	if req.GetObjectStoreHostname() != testStoreHostname {
		f.t.Errorf("object store hostname %q, want %s", req.GetObjectStoreHostname(), testStoreHostname)
	}
	if !req.GetVolumes() || !req.GetVolumeBackups() || req.GetVolumeLargestFreeBytes() != testVolumeFreeBytes {
		f.t.Errorf(
			"volumes %t with %d bytes free, want %d",
			req.GetVolumes(),
			req.GetVolumeLargestFreeBytes(),
			testVolumeFreeBytes,
		)
	}
	if !slices.Equal(req.GetGatewayAddresses(), []string{testGatewayAddress}) {
		f.t.Errorf("gateway addresses %v, want [%s]", req.GetGatewayAddresses(), testGatewayAddress)
	}
	response := &agentv1.RegisterResponse{ClusterId: f.clusterID, HeartbeatInterval: durationpb.New(time.Second)}
	if enrollment := req.GetEnrollment(); enrollment != nil {
		if f.enrollmentTokens != nil {
			f.enrollmentTokens <- enrollment.GetJoinToken()
		}
		info, _ := connect.CallInfoForServerContext(ctx)
		if header := info.RequestHeader().Get("Authorization"); header != "" {
			f.t.Errorf("enrollment sent Authorization %q", header)
		}
		if enrollment.GetJoinToken() != f.joinToken || f.publicKey != nil {
			return nil, connect.NewError(connect.CodeUnauthenticated, errRejectedCall.Error())
		}
		f.publicKey = enrollment.GetPublicKey()
		f.enrolled++
		return response, nil
	}
	if f.assertedErr != nil && !req.GetRecoverClusterId() {
		return nil, f.assertedErr
	}
	issuer := f.clusterID
	if req.GetRecoverClusterId() {
		issuer = f.clusterKey
	}
	if err := f.verifyAs(ctx, issuer); err != nil {
		return nil, err
	}
	if req.GetRecoverClusterId() {
		f.recovered++
		return response, nil
	}
	f.asserted++
	if f.reassignedID != "" {
		response.ClusterId = f.reassignedID
	}
	return response, nil
}

func (f *fakeRegistrar) Sync(ctx context.Context, _ agentv1connect.AgentServiceSyncServerStream) error {
	if err := f.verify(ctx); err != nil {
		return err
	}
	f.synced++
	return nil
}

func openTestSync(t *testing.T, a *Agent) {
	t.Helper()
	stream, err := a.client.Sync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&agentv1.SyncRequest{}); err != nil {
		t.Logf("send: %v", err)
	}
	if _, err := stream.Receive(); !errors.Is(err, io.EOF) {
		t.Fatalf("sync stream: %v", err)
	}
}

func newTestRegistrar(t *testing.T) (*fakeRegistrar, *fake.Clientset, func(joinToken string) *Agent) {
	t.Helper()
	registrar := &fakeRegistrar{
		t:          t,
		clusterKey: uuid.NewString(),
		clusterID:  uuid.NewString(),
		joinToken:  rand.Text(),
		jtis:       map[string]bool{},
	}
	kube := fake.NewClientset(append(testVolumeRoom(), &corev1.Namespace{
		Name: metav1.NamespaceSystem,
		UID:  types.UID(registrar.clusterKey),
	})...)
	inspector := volumeInspector(t, kube, metav1.NamespaceDefault, "")
	server := connect.NewServer()
	agentv1connect.RegisterAgentServiceHandler(server, registrar)
	transport := connectinprocess.New(server)
	return registrar, kube, func(joinToken string) *Agent {
		credentials := identity.NewCredentials(testAssertionTTL)
		connectClient := connect.NewClient(transport, credentials.Interceptor())
		return &Agent{
			cfg:         registeringConfig(joinToken),
			client:      agentv1connect.NewAgentServiceClient(connectClient),
			inspector:   inspector,
			identities:  identity.NewStore(kube, metav1.NamespaceDefault, t.Name()),
			credentials: credentials,
			domains:     testDomains(t),
		}
	}
}

func registeringConfig(joinToken string) *Config {
	cfg := testConfig()
	cfg.JoinToken = joinToken
	cfg.AssertionLifetime = testAssertionTTL
	return cfg
}

func TestEveryAgentCallCarriesAFreshAssertionOnceEnrolled(t *testing.T) {
	registrar, _, newAgent := newTestRegistrar(t)

	tokenFile := filepath.Join(t.TempDir(), "join-token")
	waiting := newAgent("")
	waiting.cfg.JoinTokenFile = tokenFile
	waiting.cfg.ReconnectBaseDelay = time.Millisecond
	waiting.cfg.ReconnectMaxDelay = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- waiting.waitForRegistration(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("agent did not wait for token delivery: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel waiting: %v", err)
	}

	registrar.enrollmentTokens = make(chan string, 32)
	go func() { done <- waiting.waitForRegistration(t.Context()) }()
	if err := os.WriteFile(tokenFile, []byte("expired"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case token := <-registrar.enrollmentTokens:
		if token != "expired" {
			t.Fatalf("attempted token %q", token)
		}
	case <-time.After(time.Second):
		t.Fatal("agent did not attempt enrollment")
	}
	if err := os.WriteFile(tokenFile, []byte(registrar.joinToken+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("agent did not enroll after token replacement")
	}
	if err := os.Remove(tokenFile); err != nil {
		t.Fatal(err)
	}
	registrar.enrollmentTokens = nil
	enrolled := waiting
	openTestSync(t, enrolled)
	openTestSync(t, enrolled)
	for range 2 {
		restarted := newAgent(registrar.joinToken)
		if err := restarted.register(t.Context()); err != nil {
			t.Fatal(err)
		}
		openTestSync(t, restarted)
	}
	if err := newAgent("").register(t.Context()); err != nil {
		t.Fatalf("restart without the join token: %v", err)
	}
	if registrar.enrolled != 1 || registrar.asserted != 3 || registrar.synced != 4 {
		t.Fatalf("enrolled %d, asserted %d, synced %d", registrar.enrolled, registrar.asserted, registrar.synced)
	}
}

func TestAgentWithAKeyButNoClusterIDRecoversItWithoutAJoinToken(t *testing.T) {
	registrar, kube, newAgent := newTestRegistrar(t)
	if err := newAgent("").register(t.Context()); !errors.Is(err, errNotEnrolled) {
		t.Fatalf("register with an unenrolled key: %v, want %v", err, errNotEnrolled)
	}
	if err := newAgent(registrar.joinToken).register(t.Context()); err != nil {
		t.Fatal(err)
	}
	secrets := kube.CoreV1().Secrets(metav1.NamespaceDefault)
	secret, err := secrets.Get(t.Context(), t.Name(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	delete(secret.Data, "cluster-id")
	if _, err = secrets.Update(t.Context(), secret, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	recovered := newAgent("")
	if err = recovered.register(t.Context()); err != nil {
		t.Fatalf("register with a key but no cluster ID: %v", err)
	}
	openTestSync(t, recovered)
	if stored, ensureErr := recovered.identities.Ensure(t.Context()); ensureErr != nil ||
		stored.ClusterID != registrar.clusterID {
		t.Fatalf("stored cluster ID %q, %v, want %s", stored.ClusterID, ensureErr, registrar.clusterID)
	}
	if registrar.enrolled != 1 || registrar.recovered != 1 || registrar.synced != 1 {
		t.Fatalf("enrolled %d, recovered %d, synced %d", registrar.enrolled, registrar.recovered, registrar.synced)
	}
}

// forgetCluster makes the registrar forget the agent's enrollment, as a control plane does after its
// database is reset, and issues a new cluster ID and join token.
func (f *fakeRegistrar) forgetCluster() {
	f.clusterID = uuid.NewString()
	f.joinToken = rand.Text()
	f.publicKey = nil
}

func TestAgentWhoseClusterIsForgottenReenrollsWithANewJoinToken(t *testing.T) {
	registrar, _, newAgent := newTestRegistrar(t)
	if err := newAgent(registrar.joinToken).register(t.Context()); err != nil {
		t.Fatal(err)
	}
	registrar.forgetCluster()

	rejoined := newAgent(registrar.joinToken)
	if err := rejoined.register(t.Context()); err != nil {
		t.Fatalf("register a forgotten cluster with a new join token: %v", err)
	}
	openTestSync(t, rejoined)
	if stored, err := rejoined.identities.Ensure(t.Context()); err != nil || stored.ClusterID != registrar.clusterID {
		t.Fatalf("stored cluster ID %q, %v, want %s", stored.ClusterID, err, registrar.clusterID)
	}
	if err := newAgent(registrar.joinToken).register(t.Context()); err != nil {
		t.Fatal(err)
	}
	if registrar.enrolled != 2 || registrar.asserted != 1 || registrar.synced != 1 {
		t.Fatalf("enrolled %d, asserted %d, synced %d", registrar.enrolled, registrar.asserted, registrar.synced)
	}
}

func TestAgentWhoseClusterIsForgottenWaitsForAJoinToken(t *testing.T) {
	registrar, _, newAgent := newTestRegistrar(t)
	if err := newAgent(registrar.joinToken).register(t.Context()); err != nil {
		t.Fatal(err)
	}
	stale := registrar.joinToken
	registrar.forgetCluster()

	for _, token := range []string{"", stale} {
		if err := newAgent(token).register(t.Context()); !errors.Is(err, errNotEnrolled) {
			t.Fatalf("register a forgotten cluster with join token %q: %v, want %v", token, err, errNotEnrolled)
		}
	}
	if registrar.enrolled != 1 || registrar.asserted != 0 {
		t.Fatalf("enrolled %d, asserted %d", registrar.enrolled, registrar.asserted)
	}
}

func TestEnrolledAgentKeepsItsClusterIDWhenRegistrationFailsOtherwise(t *testing.T) {
	registrar, _, newAgent := newTestRegistrar(t)
	if err := newAgent(registrar.joinToken).register(t.Context()); err != nil {
		t.Fatal(err)
	}
	enrolledID := registrar.clusterID
	registrar.assertedErr = connect.NewError(connect.CodeUnavailable, "control plane restarting")
	registrar.publicKey, registrar.joinToken = nil, rand.Text()

	agent := newAgent(registrar.joinToken)
	if err := agent.register(t.Context()); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Fatalf("register during an outage: %v, want unavailable", err)
	}
	if stored, err := agent.identities.Ensure(t.Context()); err != nil || stored.ClusterID != enrolledID {
		t.Fatalf("stored cluster ID %q, %v, want %s", stored.ClusterID, err, enrolledID)
	}
	if registrar.enrolled != 1 {
		t.Fatalf("enrolled %d times, want 1", registrar.enrolled)
	}
}

func TestEnrolledAgentRejectsAnotherClusterIDWithoutAJoinToken(t *testing.T) {
	registrar, _, newAgent := newTestRegistrar(t)
	if err := newAgent(registrar.joinToken).register(t.Context()); err != nil {
		t.Fatal(err)
	}
	registrar.reassignedID = uuid.NewString()

	agent := newAgent(registrar.joinToken)
	if err := agent.register(t.Context()); !errors.Is(err, errClusterIDChanged) {
		t.Fatalf("register answered with another cluster ID: %v, want %v", err, errClusterIDChanged)
	}
	if stored, err := agent.identities.Ensure(t.Context()); err != nil || stored.ClusterID != registrar.clusterID {
		t.Fatalf("stored cluster ID %q, %v, want %s", stored.ClusterID, err, registrar.clusterID)
	}
}
