package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/team-loco/loco/tests/e2e/platform"
)

//nolint:thelper // a step of TestControlPlane
func (cp *controlPlane) checkSessionRecovery(t *testing.T) {
	cliRefresh := "loco_r_" + platform.RandomHex(24)
	webAccess := "loco_s_" + platform.RandomHex(24)
	cp.psql(t, `
INSERT INTO session_tokens (access_token_hash, refresh_token_hash, user_id, kind, access_expires_at, refresh_expires_at)
VALUES
    (encode(sha256(convert_to(:'cli_access', 'UTF8')), 'hex'),
     encode(sha256(convert_to(:'cli_refresh', 'UTF8')), 'hex'),
     '00000000-0000-7000-8000-000000000001', 'cli', NOW() + INTERVAL '1 hour', NOW() + INTERVAL '1 day'),
    (encode(sha256(convert_to(:'web_access', 'UTF8')), 'hex'),
     encode(sha256(convert_to(:'web_refresh', 'UTF8')), 'hex'),
     '00000000-0000-7000-8000-000000000001', 'web', NOW() + INTERVAL '1 hour', NOW() + INTERVAL '1 day');`,
		"-v", "cli_access=loco_s_"+platform.RandomHex(24),
		"-v", "cli_refresh="+cliRefresh,
		"-v", "web_access="+webAccess,
		"-v", "web_refresh=loco_r_"+platform.RandomHex(24))

	access, refresh := cp.refreshCLI(t, cliRefresh)
	web := http.Header{
		"Cookie":                   {"loco_session=" + webAccess},
		"Connect-Protocol-Version": {"1"},
		"Origin":                   {"http://" + cp.values.UI.Hostname},
	}
	cp.sessionUser(t, bearer(access)).expect(t, http.StatusOK)
	cp.sessionUser(t, web).expect(t, http.StatusOK)
	// Keep the consumed refresh outside the concurrency grace before crashing the database.
	cp.psql(t, `UPDATE used_session_refresh_tokens SET used_at = NOW() - INTERVAL '1 minute'
WHERE token_hash = encode(sha256(convert_to(:'refresh', 'UTF8')), 'hex');`, "-v", "refresh="+cliRefresh)

	primary := strings.TrimSpace(c.MustKubectl(t, "-n", cp.namespace, "get", "pods", "-o", "name",
		"-l", "cnpg.io/cluster="+postgresCluster+",cnpg.io/instanceRole=primary"))
	var before corev1.Pod
	c.MustGet(t, &before, "-n", cp.namespace, primary)
	// A zero grace period forces crash recovery instead of a clean PostgreSQL shutdown.
	c.MustKubectl(t, "-n", cp.namespace, "delete", primary, "--grace-period=0", "--force", "--wait=true")
	platform.Eventually(
		t,
		installTimeout,
		"the replacement database pod to become ready",
		func(ctx context.Context) error {
			out, err := c.Kubectl(ctx, "-n", cp.namespace, "get", primary, "-o", "json")
			if err != nil {
				return err
			}
			var pod corev1.Pod
			if err := json.Unmarshal([]byte(out), &pod); err != nil {
				return err
			}
			if pod.UID != before.UID {
				for _, condition := range pod.Status.Conditions {
					if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
						return nil
					}
				}
			}
			return fmt.Errorf("database pod %s is not a ready replacement for %s", pod.UID, before.UID)
		},
	)
	cp.waitAPIReady(t)

	cp.sessionUser(t, bearer(access)).expect(t, http.StatusOK)
	cp.sessionUser(t, web).expect(t, http.StatusOK)
	access, _ = cp.refreshCLI(t, refresh)
	// Replay detection must survive recovery too, or an old refresh is rejected without revoking its session.
	cp.request(t, http.MethodPost, cp.values.ControlPlaneHostname,
		"/loco.auth.v1.AuthService/RefreshCLIToken", `{"refreshToken":"`+cliRefresh+`"}`, nil).
		expect(t, http.StatusUnauthorized)
	cp.sessionUser(t, bearer(access)).expect(t, http.StatusUnauthorized)
}

func (cp *controlPlane) refreshCLI(t *testing.T, refresh string) (string, string) {
	t.Helper()
	var response struct {
		Tokens struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
		} `json:"tokens"`
	}
	cp.request(t, http.MethodPost, cp.values.ControlPlaneHostname,
		"/loco.auth.v1.AuthService/RefreshCLIToken", `{"refreshToken":"`+refresh+`"}`, nil).decode(t, &response)
	if response.Tokens.AccessToken == "" || response.Tokens.RefreshToken == "" {
		t.Fatal("refresh returned no session credentials")
	}
	return response.Tokens.AccessToken, response.Tokens.RefreshToken
}

func (cp *controlPlane) sessionUser(t *testing.T, header http.Header) reply {
	t.Helper()
	return cp.request(t, http.MethodPost, cp.values.ControlPlaneHostname,
		"/loco.user.v1.UserService/WhoAmI", "{}", header)
}
