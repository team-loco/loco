package platform

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/rpc"
	"google.golang.org/protobuf/types/known/durationpb"
)

const (
	fixtureClient   = "loco-e2e"
	fixturePassword = "carolpw"
	// fixtureUser is the application user the identity provider fixture lists.
	fixtureUser = "e2e@test.local"
)

var errProvider = errors.New("fixture identity provider sign-in failed")

// ProviderToken signs a fixture human in through the configured identity provider.
func (p *Platform) ProviderToken(tb testing.TB, email string) string {
	tb.Helper()
	token, err := p.providerLogin(tb.Context(), email)
	if err != nil {
		tb.Fatal(err)
	}
	return token
}

// session is a CLI session the API issued, in the CLI's credentials file format
// (cmd/internal/keychain.UserToken).
type session struct {
	Host         string    `json:"host"`
	ExpiresAt    time.Time `json:"expiresAt"`
	Token        string    `json:"token"`
	RefreshToken string    `json:"refreshToken"`
}

// signIn signs the configured admin and the application user in through the identity provider and
// the API's CLI login, so the run holds API-issued sessions, not rows inserted into the database.
func (p *Platform) signIn(ctx context.Context) error {
	admin, err := p.cliSession(ctx, systemAdmin)
	if err != nil {
		return err
	}
	user, err := p.cliSession(ctx, fixtureUser)
	if err != nil {
		return err
	}
	p.userSession = user
	p.UserToken = user.Token
	p.Admin = rpc.ForHost(p.APIURL, admin.Token)
	// The shared admin reaches into tenants' organizations, which its system role does only while elevated.
	if _, err = p.Admin.SystemRole.StartSystemElevation(ctx, &adminv1.StartSystemElevationRequest{
		Reason: "e2e", Duration: durationpb.New(8 * time.Hour),
	}); err != nil {
		return fmt.Errorf("elevate the installation admin: %w", err)
	}
	hook, err := p.Admin.Webhook.CreateWebhook(ctx, &webhookv1.CreateWebhookRequest{
		Installation: true, Url: p.Webhook.srv.URL, EventTypes: []string{"build.failed", "alert.firing"},
	})
	if err != nil {
		return fmt.Errorf("create installation webhook: %w", err)
	}
	p.Webhook.mu.Lock()
	p.Webhook.secret = hook.GetSecret()
	p.Webhook.mu.Unlock()

	p.User = rpc.ForHost(p.APIURL, user.Token)
	me, err := p.User.User.WhoAmI(ctx, &userv1.WhoAmIRequest{})
	if err != nil {
		return err
	}
	p.UserID = me.GetUser().GetId()
	return writeCredentials(p.adminHome, admin)
}

func (p *Platform) cliSession(ctx context.Context, email string) (session, error) {
	proof, err := p.providerLogin(ctx, email)
	if err != nil {
		return session{}, err
	}
	clients := rpc.ForHost(p.APIURL, proof)
	code, err := ApproveCLILogin(ctx, clients)
	if err != nil {
		return session{}, err
	}
	exchanged, err := clients.Auth.ExchangeCLICode(ctx, code)
	if err != nil {
		return session{}, err
	}
	tokens := exchanged.GetTokens()
	return session{
		Host:         p.APIURL,
		ExpiresAt:    time.Now().Add(time.Duration(tokens.GetExpiresIn()) * time.Second),
		Token:        tokens.GetAccessToken(),
		RefreshToken: tokens.GetRefreshToken(),
	}, nil
}

// ApproveCLILogin approves a PKCE CLI login as the signed-in human of clients and returns the
// exchange request for its code.
func ApproveCLILogin(ctx context.Context, clients *rpc.Clients) (*authv1.ExchangeCLICodeRequest, error) {
	verifier := bearer.New("")
	sum := sha256.Sum256([]byte(verifier))
	approved, err := clients.Auth.ApproveCLILogin(ctx, &authv1.ApproveCLILoginRequest{
		State:         bearer.New(""),
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]),
	})
	if err != nil {
		return nil, err
	}
	return &authv1.ExchangeCLICodeRequest{Code: approved.GetCode(), CodeVerifier: verifier}, nil
}

// SignIn signs a fixture human in through the identity provider and the API's CLI login and
// returns its web clients and CLI tokens.
func (p *Platform) SignIn(tb testing.TB, email string) (*rpc.Clients, *authv1.CLITokens) {
	tb.Helper()
	web := p.Clients(p.ProviderToken(tb, email))
	code, err := ApproveCLILogin(tb.Context(), web)
	if err != nil {
		tb.Fatal(err)
	}
	exchanged, err := p.Clients("").Auth.ExchangeCLICode(tb.Context(), code)
	if err != nil {
		tb.Fatal(err)
	}
	return web, exchanged.GetTokens()
}

// Invite invites email to the organization as admin.
func Invite(tb testing.TB, admin *rpc.Clients, orgID, email string) {
	tb.Helper()
	if _, err := admin.Org.InviteOrgMember(tb.Context(), &orgv1.InviteOrgMemberRequest{
		OrgId: orgID, Email: email,
	}); err != nil {
		tb.Fatal(err)
	}
}

func (p *Platform) providerLogin(ctx context.Context, email string) (string, error) {
	form := url.Values{
		"grant_type": {"password"},
		"client_id":  {fixtureClient},
		"username":   {email},
		"password":   {fixturePassword},
		"scope":      {"openid email profile"},
	}
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		p.authIssuer()+"/token",
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w for %s: HTTP %d", errProvider, email, response.StatusCode)
	}
	var token struct {
		Identity string `json:"id_token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&token); err != nil {
		return "", fmt.Errorf("%w for %s: %w", errProvider, email, err)
	}
	if token.Identity == "" {
		return "", fmt.Errorf("%w for %s: no ID token", errProvider, email)
	}
	return token.Identity, nil
}

func writeCredentials(home string, credentials session) error {
	if err := os.MkdirAll(filepath.Join(home, ".loco"), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(credentials)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(home, ".loco", "credentials.json"), data, 0o600)
}

// enrollCluster creates the run's cluster record as the system admin, and starts the agent with
// its join token.
func (p *Platform) enrollCluster(ctx context.Context) error {
	var clusters int
	if err := p.DB.QueryRow(ctx, "SELECT count(*) FROM clusters").Scan(&clusters); err != nil {
		return err
	}
	if clusters != 0 {
		return fmt.Errorf("the cluster registry holds %d clusters before enrollment", clusters)
	}
	out, err := p.Locoadm(
		ctx,
		"cluster",
		"create",
		"--name",
		clusterName,
		"--local",
	)
	if err != nil {
		return err
	}
	var created struct {
		ClusterID string `json:"clusterId"`
		JoinToken struct {
			Token string `json:"token"`
		} `json:"joinToken"`
	}
	if err = json.Unmarshal([]byte(out), &created); err != nil {
		return fmt.Errorf("decode locoadm cluster create: %w", err)
	}
	p.JoinToken = created.JoinToken.Token
	if err = p.DeleteAgentKey(ctx); err != nil {
		return err
	}
	key, err := p.Kubectl(ctx, "get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}")
	if err != nil {
		return err
	}
	p.ClusterKey = strings.TrimSpace(key)
	if err := p.StartAgent(ctx, p.APIURL, p.JoinToken); err != nil {
		return err
	}
	return p.DB.QueryRow(ctx, "SELECT id FROM clusters WHERE cluster_key = $1", p.ClusterKey).Scan(&p.ClusterID)
}

// DeleteAgentKey deletes the agent's key Secret, so the agent enrolls with a new key.
func (p *Platform) DeleteAgentKey(ctx context.Context) error {
	_, err := p.Kubectl(
		ctx,
		"-n",
		locoNamespace,
		"delete",
		"secret",
		p.agentVariable("LOCO_AGENT_KEY_SECRET"),
		"--ignore-not-found",
	)
	return err
}

// AgentKeyStored returns an error until the agent's key Secret exists.
func (p *Platform) AgentKeyStored(ctx context.Context) error {
	_, err := p.Kubectl(ctx, "-n", locoNamespace, "get", "secret", p.agentVariable("LOCO_AGENT_KEY_SECRET"))
	return err
}

// waitAgentClusterID waits until the agent's key Secret holds a cluster ID, which the agent
// writes after the API answers its registration.
func (p *Platform) waitAgentClusterID(ctx context.Context) error {
	return waitFor(ctx, readyTimeout, "agent cluster ID", func(ctx context.Context) error {
		id, err := p.Kubectl(
			ctx,
			"-n",
			locoNamespace,
			"get",
			"secret",
			p.agentVariable("LOCO_AGENT_KEY_SECRET"),
			"-o",
			"jsonpath={.data.cluster-id}",
		)
		if err == nil && strings.TrimSpace(id) == "" {
			return errNotYet
		}
		return err
	})
}

// Locoadm runs locoadm as the system admin.
func (p *Platform) Locoadm(ctx context.Context, args ...string) (string, error) {
	cmd := append(
		[]string{
			"HOME=" + p.adminHome,
			"LOCO_CREDENTIAL_STORE=file",
			"LOCO_HOST=" + p.APIURL,
			filepath.Join(p.binDir, "locoadm"),
		},
		args...)
	return p.Command(ctx, "env", cmd...)
}
