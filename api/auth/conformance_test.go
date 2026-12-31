//go:build conformance

package auth_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/internal/bearer"
	"golang.org/x/oauth2"
)

const (
	fieldPassword          = "password"
	fieldEmail             = "email"
	fieldClientID          = "client_id"
	conformanceClientID    = "loco"
	accountVerified        = "verified"
	accountUnverified      = "unverified"
	paramRedirectURI       = "redirect_uri"
	paramCode              = "code"
	paramGrantType         = "grant_type"
	grantAuthorizationCode = "authorization_code"
	paramScope             = "scope"
	oidcScopes             = "openid email profile"
)

var (
	keycloakURL = os.Getenv("LOCO_CONFORMANCE_KEYCLOAK_URL")
	dexURL      = os.Getenv("LOCO_CONFORMANCE_DEX_URL")
)

type tokenFunc func(t *testing.T) string

type account struct {
	name          string
	email         string
	emailVerified bool
	token         tokenFunc
}

type conformanceProvider struct {
	name     string
	issuers  string
	accounts []account
	setup    func(t *testing.T) (string, []account)
}

func post(t *testing.T, endpoint, contentType, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatalf("token request: %v", err)
	}
	req.Header.Set("Content-Type", contentType)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("token request: %v", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read token response: %v", err)
	}
	return res.StatusCode, raw
}

func postForm(t *testing.T, endpoint string, form url.Values, field string) string {
	t.Helper()
	status, raw := post(t, endpoint, "application/x-www-form-urlencoded", form.Encode())
	return decodeToken(t, status, raw, field)
}

func decodeToken(t *testing.T, status int, body []byte, field string) string {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("token request: status %d: %s", status, body)
	}
	var tokens map[string]any
	if err := json.Unmarshal(body, &tokens); err != nil {
		t.Fatalf("decode token response: %v", err)
	}
	token, ok := tokens[field].(string)
	if !ok || token == "" {
		t.Fatalf("token response has no %s: %s", field, body)
	}
	return token
}

func passwordGrant(endpoint, clientSecret, username, password string) tokenFunc {
	return func(t *testing.T) string {
		t.Helper()
		form := url.Values{
			paramGrantType: {fieldPassword},
			fieldClientID:  {conformanceClientID},
			"username":     {username},
			fieldPassword:  {password},
			paramScope:     {oidcScopes},
		}
		if clientSecret != "" {
			form.Set("client_secret", clientSecret)
		}
		return postForm(t, endpoint, form, "id_token")
	}
}

func providers() []conformanceProvider {
	return []conformanceProvider{
		{name: "supabase", setup: supabaseProvider},
		{
			name:    "keycloak",
			issuers: `[{"issuer":"` + keycloakURL + `/realms/loco","audience":"loco"}]`,
			accounts: []account{
				{accountVerified, "alice@keycloak.test", true, passwordGrant(
					keycloakURL+"/realms/loco/protocol/openid-connect/token", "", "alice", "alicepw",
				)},
				{accountUnverified, "bob@keycloak.test", false, passwordGrant(
					keycloakURL+"/realms/loco/protocol/openid-connect/token", "", "bob", "bobpw",
				)},
			},
		},
		{name: "zitadel", setup: zitadelProvider},
		{
			name:    "dex",
			issuers: `[{"issuer":"` + dexURL + `","audience":"loco"}]`,
			accounts: []account{
				{"static password", "carol@dex.test", true, passwordGrant(
					dexURL+"/token", "loco-conformance", "carol@dex.test", "carolpw",
				)},
			},
		},
	}
}

func tamper(token string) string {
	parts := strings.Split(token, ".")
	sig := []byte(parts[2])
	if sig[0] == 'A' {
		sig[0] = 'B'
	} else {
		sig[0] = 'A'
	}
	parts[2] = string(sig)
	return strings.Join(parts, ".")
}

func TestProviderConformance(t *testing.T) {
	t.Parallel()
	for _, p := range providers() {
		t.Run(p.name, func(t *testing.T) {
			if p.setup != nil {
				p.issuers, p.accounts = p.setup(t)
			}
			issuers, err := auth.ParseIssuers(p.issuers)
			if err != nil {
				t.Fatalf("AUTH_ISSUERS: %v", err)
			}
			verifier := auth.NewVerifier(http.DefaultClient, issuers)
			policy, err := auth.ParseSignupPolicy("open")
			if err != nil {
				t.Fatalf("policy: %v", err)
			}
			resolver := auth.NewResolver(dbtest.NewPool(t), policy, limits.Defaults(), time.Hour)

			for _, a := range p.accounts {
				t.Run(a.name, func(t *testing.T) {
					token := a.token(t)
					id, err := verifier.Verify(t.Context(), token, issuers[0].Issuer, "")
					if err != nil {
						t.Fatalf("verify: %v", err)
					}
					if id.Issuer != issuers[0].Issuer || id.Subject == "" {
						t.Fatalf("identity = %+v", id)
					}
					if !strings.EqualFold(id.Email, a.email) {
						t.Fatalf("email = %q, want %q", id.Email, a.email)
					}
					if id.EmailVerified != a.emailVerified {
						t.Fatalf("email verified = %v, want %v", id.EmailVerified, a.emailVerified)
					}

					if _, tamperErr := verifier.Verify(
						t.Context(),
						tamper(token),
						issuers[0].Issuer,
						"",
					); !errors.Is(
						tamperErr,
						auth.ErrInvalidToken,
					) {
						t.Fatalf("tampered token: %v", tamperErr)
					}

					first, _, err := resolver.Resolve(t.Context(), id)
					if !a.emailVerified {
						if !errors.Is(err, auth.ErrEmailUnverified) {
							t.Fatalf("resolve an unverified email = %+v %v, want %v",
								first, err, auth.ErrEmailUnverified)
						}
						return
					}
					if err != nil {
						t.Fatalf("resolve: %v", err)
					}
					again, _, err := resolver.Resolve(t.Context(), id)
					if err != nil || again.ID != first.ID {
						t.Fatalf("second resolve = %v (%v), want %v", again.ID, err, first.ID)
					}
					if !strings.EqualFold(first.Email, a.email) {
						t.Fatalf("provisioned email = %q", first.Email)
					}
				})
			}
		})
	}
}

const (
	conformanceWebURL   = "http://localhost:5173"
	conformanceCallback = conformanceWebURL + "/auth/callback"
)

func checkWebProvider(
	t *testing.T,
	issuerURL string,
	clientID, secret, email string,
	authorize func(string) string,
) {
	t.Helper()
	issuer := auth.IssuerConfig{Issuer: issuerURL, Audience: clientID, Web: &auth.WebConfig{
		ClientID: clientID, ClientSecret: secret, Scopes: oidcScopes,
	}, Claims: auth.ClaimPaths{Subject: "sub", Email: "email", EmailVerified: "email_verified"}}
	verifier := auth.NewVerifier(http.DefaultClient, []auth.IssuerConfig{issuer})
	provider := auth.NewWebProvider(http.DefaultClient, verifier, issuer, conformanceWebURL)
	state, nonce, proof := bearer.New(""), bearer.New(""), oauth2.GenerateVerifier()
	authorizeURL, err := provider.AuthorizationURL(t.Context(), state, nonce, proof, email)
	if err != nil {
		t.Fatal(err)
	}
	callback, err := provider.CallbackValues(authorize(authorizeURL))
	if err != nil {
		t.Fatal(err)
	}
	if callback.Get("state") != state || callback.Get(paramCode) == "" {
		t.Fatal("authorize callback requires a code and the original state")
	}
	identity, err := provider.Exchange(t.Context(), callback.Get(paramCode), proof, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if identity.Email != email || !identity.EmailVerified {
		t.Errorf("identity = %+v, want verified email %s", identity, email)
	}
}
