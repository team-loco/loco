package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/tools/internal/devicelogin"
)

var (
	errAdminsUnclaimed             = errors.New("status reports configured admins nobody claimed after sign-in")
	errFixtureCAInvalid            = errors.New("invalid fixture CA certificate")
	errFixtureCAPEM                = errors.New("fixture CA certificate is not PEM")
	errHTTPSReadiness              = errors.New("application HTTPS readiness did not succeed")
	errInstallerCredentialsMissing = errors.New("installer created no owned credential Secrets")
	errNetworkPolicyInputs         = errors.New("network-policy fixture inputs are missing")
	errNetworkPolicyProbeAllowed   = errors.New(
		"build namespace NetworkPolicy does not block Kubernetes API access",
	)
	errOrganizationIDMissing  = errors.New("organization creation returned no ID")
	errReapplyIdentityChanged = errors.New(
		"repeat apply replaced installation credentials or worker identity",
	)
	errReleaseNotReported       = errors.New("installed release is not reported")
	errStagingEnvironmentCreate = errors.New("create staging environment failed")
	errUnrestrictedProbeFailed  = errors.New("unrestricted fixture cannot reach the Kubernetes API")
	errWorkerIdentityIncomplete = errors.New("worker identity is incomplete")
	errWorkspaceIDMissing       = errors.New("workspace creation returned no ID")
)

const (
	fixtureEmail    = "dev@loco.test"
	fixturePassword = "loco-dev"
	// Endpoints match the fixture chart values.
	fixtureIssuerHost      = "dex.installation-fixtures.svc.cluster.local"
	fixtureIssuer          = "http://" + fixtureIssuerHost + ":5556/dex"
	fixtureAPIURL          = "http://api.installation.test"
	fixtureClient          = "loco"
	clientTimeout          = 45 * time.Minute
	agentReportTimeout     = time.Minute
	fixtureWorkloadTimeout = 5 * time.Minute
	httpsReadyTimeout      = 2 * time.Minute
	fixtureResponseLimit   = 1 << 20
	fixtureKubernetesHost  = "kubernetes.default.svc"
	fixtureKubernetesPort  = "443"
)

// auditedAcceptance runs flow and searches everything it printed, ran and stored for the installation's secrets.
func auditedAcceptance(ctx context.Context, flow func(context.Context, *leakAudit) error) (result error) {
	operatorPhase(phasePreflight)
	audit := newLeakAudit()
	stopAudit, err := audit.listen(auditSocket)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, stopAudit()) }()
	ctx = context.WithValue(ctx, auditKey{}, audit)
	defer func() {
		// Preserve the original failing phase when the final audit follows a failure.
		if result == nil {
			operatorPhase(phaseCompletionAudit)
		}
		// Inspect even after a failed command, before any raw provider diagnostics escape.
		inspectionCtx, cancelInspection := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancelInspection()
		result = errors.Join(result, audit.inspect(inspectionCtx, "completion"))
	}()
	ctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	return flow(ctx, audit)
}

func clientFlow(ctx context.Context, audit *leakAudit) error {
	operatorPhase(phaseInterrupt)
	if err := interruptInstall(ctx); err != nil {
		return err
	}
	operatorPhase(phaseControlPlane)
	if err := installBaseline(ctx, audit); err != nil {
		return err
	}
	operatorPhase(phasePostLoginAudit)
	if err := audit.inspect(ctx, "login complete"); err != nil {
		return err
	}
	if err := requireAdminsClaimed(ctx); err != nil {
		return err
	}
	operatorPhase(phaseWorkers)
	if err := waitVersions(ctx, baselineVersion); err != nil {
		return err
	}
	if err := configureGatewayDNS(ctx, true); err != nil {
		return err
	}
	if err := audit.inspect(ctx, "workers attached"); err != nil {
		return err
	}
	operatorPhase(phaseUpgrade)
	if err := upgradeKeepingState(ctx, func(ctx context.Context) error { return upgradePlatform(ctx) }); err != nil {
		return err
	}
	if err := waitVersions(ctx, headVersion); err != nil {
		return err
	}
	if err := signInAgain(ctx); err != nil {
		return err
	}
	// The API caps a join token's lifetime; 72 hours is above the default and below the cap.
	if _, err := locoadm(ctx, "cluster", clusterCreateCommand, "--name", "post-upgrade", "--region", fixtureRegion,
		"--ttl", "72h", "-o", secretOutputFormat); err != nil {
		return err
	}
	hostname, err := deployFixture(ctx)
	if err != nil {
		return err
	}
	// The build controller creates namespace policies before its first real Build Job.
	operatorPhase(phaseNetworkPolicy)
	if err = probeNetworkPolicy(ctx); err != nil {
		return err
	}
	operatorPhase(phaseSecretChange)
	if err = changeAPIEnvironment(ctx); err != nil {
		return err
	}
	operatorPhase(phaseRollback)
	if err = rollBack(ctx); err != nil {
		return err
	}
	operatorPhase(phaseTLSMinimum)
	if err = verifyTLSMinimum(ctx, hostname); err != nil {
		return err
	}
	fmt.Println("Installation passed: sign-in, source build, HTTPS, preserved identity and recovery.")
	return nil
}

// upgradeKeepingState runs upgrade inside the recovery drill and requires the same credentials and identities after it.
func upgradeKeepingState(ctx context.Context, upgrade func(context.Context) error) error {
	before, err := identitySnapshot(ctx)
	if err != nil {
		return err
	}
	if err = recoveryDrill(ctx, upgrade); err != nil {
		return err
	}
	return requireIdentity(ctx, before)
}

// rollBack undoes the upgrade with Helm, which must restore the baseline version and keep credentials and identities.
func rollBack(ctx context.Context) error {
	before, err := identitySnapshot(ctx)
	if err != nil {
		return err
	}
	for _, release := range slices.Backward(platformCharts) {
		if _, err = command(
			ctx,
			"",
			nil,
			helmExecutable,
			"rollback",
			release,
			"--namespace",
			controlNamespace,
		); err != nil {
			return err
		}
	}
	if err = waitVersions(ctx, baselineVersion); err != nil {
		return err
	}
	return requireIdentity(ctx, before)
}

func requireIdentity(ctx context.Context, before string) error {
	after, err := identitySnapshot(ctx)
	if err != nil {
		return err
	}
	if before != after {
		return errReapplyIdentityChanged
	}
	return nil
}

// signInAgain signs in from an empty home directory.
func signInAgain(ctx context.Context) error {
	operatorPhase(phaseFreshHome)
	if err := os.Setenv("HOME", "/tmp/operator-second"); err != nil {
		return err
	}
	if err := signIn(ctx, approveDeviceCode); err != nil {
		return err
	}
	return requireAdminsClaimed(ctx)
}

func requireAdminsClaimed(ctx context.Context) error {
	operatorPhase(phaseAdminStatus)
	output, err := locoadm(ctx, "status", "--host", fixtureAPIURL)
	if err != nil {
		return fmt.Errorf("read administrator status from the API: %w", err)
	}
	var status struct {
		Unclaimed []string `json:"unclaimedAdmins"`
	}
	if json.Unmarshal(output, &status) != nil || len(status.Unclaimed) != 0 {
		return errAdminsUnclaimed
	}
	return nil
}

// requireReleaseReported checks that the API and worker's agent report the release the cluster runs.
func requireReleaseReported(ctx context.Context, worker string) error {
	operatorPhase(phaseReleaseVersion)
	release, err := kubectl(ctx, "-n", "flux-system", "get", "helmrelease", controlPlaneRelease,
		"-o", `jsonpath={.metadata.labels.platform\.loco\.io/release}`)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, agentReportTimeout)
	defer cancel()
	retry := time.NewTicker(time.Second)
	defer retry.Stop()
	for {
		output, statusErr := locoadm(ctx, "status", "--host", fixtureAPIURL)
		if statusErr != nil {
			return fmt.Errorf("read versions from the API: %w", statusErr)
		}
		var status struct {
			APIVersion string `json:"apiVersion"`
			Clusters   []struct {
				Cluster struct {
					Name         string `json:"name"`
					AgentVersion string `json:"agentVersion"`
				} `json:"cluster"`
				VersionSkew string `json:"versionSkew"`
			} `json:"clusters"`
		}
		if err = json.Unmarshal(output, &status); err != nil {
			return fmt.Errorf("read versions from the API: %w", err)
		}
		if status.APIVersion != string(release) {
			return fmt.Errorf("%w: API reports %q, installed %q", errReleaseNotReported, status.APIVersion, release)
		}
		for _, cluster := range status.Clusters {
			if cluster.Cluster.Name != worker {
				continue
			}
			if cluster.Cluster.AgentVersion == string(release) && cluster.VersionSkew == "supported" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: worker %s never reported %q", errReleaseNotReported, worker, release)
		case <-retry.C:
		}
	}
}

// signIn keeps installation diagnostics and credential auditing at the CLI boundary.
func signIn(ctx context.Context, approve func(context.Context, string) error) (result error) {
	var stderr boundedOutput
	defer func() {
		if result != nil {
			fmt.Fprintln(os.Stderr, loginFailurePrefix+classifyLoginFailure(stderr.Bytes()))
			reportLoginDNSFailure(stderr.Bytes())
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, gatewayReadyTimeout)
	defer cancel()
	retry := time.NewTicker(time.Second)
	defer retry.Stop()
	for {
		stderr = boundedOutput{}
		cmd := exec.CommandContext(
			ctx,
			"locoadm",
			"login",
			"--api",
			fixtureAPIURL,
			"--web",
			"http://console.installation.test",
			"--device",
		)
		cmd.Stderr = &stderr
		transcript := io.Discard
		if audit, auditing := ctx.Value(auditKey{}).(*leakAudit); auditing {
			cmd.Stderr = io.MultiWriter(&stderr, auditWriter{audit, cliStderr})
			transcript = auditWriter{audit, cliStdout}
		}
		approvalStarted := false
		loginErr := devicelogin.Run(ctx, cmd, transcript, func(ctx context.Context, code string) error {
			approvalStarted = true
			operatorPhase(phaseLoginApprove)
			if err := approve(ctx, code); err != nil {
				return err
			}
			operatorPhase(phaseLoginApproved)
			return nil
		})
		if loginErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			return errors.Join(loginErr, ctx.Err())
		}
		if approvalStarted || classifyLoginFailure(stderr.Bytes()) != loginFailureDNS {
			return loginErr
		}
		select {
		case <-ctx.Done():
			return errors.Join(loginErr, ctx.Err())
		case <-retry.C:
			if ctx.Err() != nil {
				return errors.Join(loginErr, ctx.Err())
			}
		}
	}
}

func approveDeviceCode(ctx context.Context, code string) error {
	token, err := fixtureIDToken(ctx, fixtureIssuer)
	if err != nil {
		return err
	}
	return devicelogin.Approve(ctx, fixtureAPIURL, token, code)
}

func fixtureIDToken(ctx context.Context, issuer string) (string, error) {
	identity := devicelogin.Identity{
		Issuer: issuer, ClientID: fixtureClient, Email: fixtureEmail, Password: fixturePassword,
	}
	token, err := identity.Token(ctx)
	if err != nil {
		return "", err
	}
	if audit, auditing := ctx.Value(auditKey{}).(*leakAudit); auditing {
		audit.add([]byte(token))
	}
	return token, nil
}

// retainedCredential reports whether the Secret, as namespace/name, holds a credential an upgrade must keep.
func retainedCredential(key string) bool {
	switch key {
	case controlNamespace + "/loco-control-plane-openbao-init", controlNamespace + "/openbao-seal":
		return true
	default:
		return strings.HasPrefix(key, controlNamespace+"/loco-clickhouse-")
	}
}

func identitySnapshot(ctx context.Context) (string, error) {
	data, err := kubectl(ctx, "get",
		"secrets",
		"--all-namespaces",
		"-o",
		"json",
	)
	if err != nil {
		return "", err
	}
	var result struct {
		Items []struct {
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
				UID       string `json:"uid"`
			} `json:"metadata"`
			Data map[string]string `json:"data"`
		} `json:"items"`
	}
	if checkErr := json.Unmarshal(data, &result); checkErr != nil {
		return "", checkErr
	}
	if len(result.Items) == 0 {
		return "", errInstallerCredentialsMissing
	}
	// Resource versions and deployment rollout metadata may change; credential bytes may not.
	values := make(map[string]map[string]string)
	for _, item := range result.Items {
		key := item.Metadata.Namespace + "/" + item.Metadata.Name
		if retainedCredential(key) {
			values[key] = item.Data
		}
		// A collector pod started while its token copy is gone cannot run, so the copies must never be recreated.
		if item.Metadata.Name == "loco-control-plane-system-ingest-token" {
			values[key] = map[string]string{"uid": item.Metadata.UID, "token": item.Data["token"]}
		}
	}
	agent, err := kubectl(ctx, "-n",
		workerNamespace,
		"get",
		"secret",
		"loco-worker-agent-key",
		"-o",
		"json",
	)
	if err != nil {
		return "", err
	}
	var identity struct {
		Data map[string]string `json:"data"`
	}
	if checkErr := json.Unmarshal(agent, &identity); checkErr != nil {
		return "", checkErr
	}
	if identity.Data["private-key"] == "" || identity.Data["cluster-id"] == "" {
		return "", errWorkerIdentityIncomplete
	}
	values[workerNamespace+"/loco-worker-agent-key"] = identity.Data
	normalized, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(normalized)
	return hex.EncodeToString(digest[:]), nil
}

// deployFixture builds and deploys an application from source, and returns its hostname.
func deployFixture(ctx context.Context) (string, error) {
	operatorPhase(phaseWorkloads)
	hostname := "build-" + uuid.NewString() + "." + fixtureAppsDomain
	return hostname, deployApplication(ctx, hostname)
}

func deployApplication(ctx context.Context, hostname string) error {
	app := "/fixture/build-app"
	organization, checkErr := command(ctx, "", nil, "loco", "org", "create", "installation-e2e")
	if checkErr != nil {
		return checkErr
	}
	organizationID := regexp.MustCompile(`[a-f0-9]{8}-[a-f0-9-]{27}`).FindString(string(organization))
	if organizationID == "" {
		return errOrganizationIDMissing
	}
	workspace, err := command(
		ctx,
		"",
		nil,
		"loco",
		"workspace",
		"create",
		"source-build",
		"--org",
		organizationID,
	)
	if err != nil {
		return err
	}
	workspaceID := regexp.MustCompile(`[a-f0-9]{8}-[a-f0-9-]{27}`).FindString(string(workspace))
	if workspaceID == "" {
		return errWorkspaceIDMissing
	}
	if _, checkErr := command(ctx, "", nil, "loco", "use", organizationID+"/"+workspaceID); checkErr != nil {
		return checkErr
	}

	api, apiErr := fixtureAPI()
	if apiErr != nil {
		return apiErr
	}
	environment, createErr := api.Environment.CreateEnvironment(
		ctx,
		&environmentv1.CreateEnvironmentRequest{
			WorkspaceId: workspaceID,
			Name:        "staging",
		},
	)
	if createErr != nil {
		return errStagingEnvironmentCreate
	}
	environmentID := environment.GetEnvironmentId()
	if checkErr := os.Setenv("LOCO_ENV", "staging"); checkErr != nil {
		return checkErr
	}
	file := fmt.Sprintf(`version: 1
partial: installation-smoke
services:
  build:
    dockerfile: deploy/Dockerfile
    port: 8080
    health: {path: /healthz, interval: 5, timeout: 3, failThreshold: 3, startupGracePeriod: 0}
    domains: [%s]
    regions:
      us-ca-1: {cpu: 100m, memory: 128Mi, replicas: {min: 1, max: 1}}
`, hostname)
	if checkErr := os.WriteFile(filepath.Join(app, "loco.yaml"), []byte(file), 0600); checkErr != nil {
		return checkErr
	}
	operatorPhase(phaseSourceDeploy)
	deployCtx, cancelDeploy := context.WithTimeout(ctx, fixtureWorkloadTimeout)
	_, deployErr := command(deployCtx, app, nil, "loco", "deploy", "--yes")
	cancelDeploy()
	if deployErr != nil {
		return fmt.Errorf("source build and deploy: %w", deployErr)
	}
	if _, checkErr := os.Stat(filepath.Join(app, "loco.yaml")); checkErr != nil {
		return checkErr
	}
	// Fixture routing resolves this public hostname through the worker Gateway service.
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+hostname+"/healthz", nil)
	if err != nil {
		return err
	}
	roots, err := fixtureRoots(ctx)
	if err != nil {
		return err
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	client := &http.Client{Timeout: time.Minute, Transport: transport}
	operatorPhase(phaseSourceHTTPS)
	if err := waitHTTPS(ctx, client, request); err != nil {
		return err
	}
	operatorPhase(phaseSourceVerify)
	verifyTimeout := fixtureWorkloadTimeout.String()
	if _, verifyErr := locoadm(
		ctx,
		"verify",
		"--timeout", verifyTimeout,
		"--host",
		fixtureAPIURL,
		"--worker",
		installationName,
		"--environment",
		environmentID,
	); verifyErr != nil {
		return fmt.Errorf("operator verification: %w", verifyErr)
	}
	return nil
}

func provisionIssuer(ctx context.Context) error {
	if _, checkErr := kubectl(ctx, "-n",
		"cert-manager",
		"rollout",
		"status",
		"deployment/cert-manager-webhook",
		"--timeout=300s",
	); checkErr != nil {
		return checkErr
	}
	documents := `apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata: {name: fixture-selfsigned}
spec: {selfSigned: {}}
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: installation-root, namespace: cert-manager}
spec:
  isCA: true
  commonName: Installation fixture root
  secretName: installation-root
  issuerRef: {name: fixture-selfsigned, kind: ClusterIssuer}
---
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata: {name: installation-ca}
spec: {ca: {secretName: installation-root}}
`
	if _, checkErr := command(ctx, "", []byte(documents), "kubectl", "apply", "-f", "-"); checkErr != nil {
		return checkErr
	}
	if _, checkErr := kubectl(ctx, "wait",
		"--for=condition=Ready",
		"clusterissuer/installation-ca",
		"--timeout=120s",
	); checkErr != nil {
		return checkErr
	}
	return nil
}

func fixtureRoots(ctx context.Context) (*x509.CertPool, error) {
	encoded, err := kubectl(ctx, "-n",
		"cert-manager",
		"get",
		"secret",
		"installation-root",
		"-o",
		"jsonpath={.data.tls\\.crt}",
	)
	if err != nil {
		return nil, err
	}
	certificate, err := base64.StdEncoding.DecodeString(string(encoded))
	if err != nil {
		return nil, errFixtureCAInvalid
	}
	publicCA, createErr := os.CreateTemp("", "installation-ca-*.crt")
	if createErr != nil {
		return nil, createErr
	}
	if _, writeErr := publicCA.Write(certificate); writeErr != nil {
		return nil, errors.Join(writeErr, publicCA.Close())
	}
	if closeErr := publicCA.Close(); closeErr != nil {
		return nil, closeErr
	}
	if err := os.Setenv("SSL_CERT_FILE", publicCA.Name()); err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certificate) {
		return nil, errFixtureCAPEM
	}
	return roots, nil
}

func probeNetworkPolicy(ctx context.Context) (result error) {
	image := os.Getenv("E2E_PROBE_IMAGE")
	namespace := os.Getenv("E2E_BUILD_NAMESPACE")
	if image == "" || namespace == "" {
		return errNetworkPolicyInputs
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		for _, target := range []string{fixtureNamespace, namespace} {
			if _, err := kubectl(
				cleanupCtx,
				"-n",
				target,
				"delete",
				"pod",
				"installation-network-probe",
				"--ignore-not-found",
			); err != nil {
				result = errors.Join(result, fmt.Errorf("cleanup network-policy probe in %s: %w", target, err))
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, target := range []string{fixtureNamespace, namespace} {
		data, err := renderFixtureFile(
			"/fixture/network-probe.yaml",
			map[string]any{"Namespace": target, "Image": image},
		)
		if err != nil {
			return err
		}
		if _, applyErr := command(ctx, "", data, "kubectl", "apply", "-f", "-"); applyErr != nil {
			return applyErr
		}
		if _, checkErr := kubectl(ctx, "-n",
			target,
			"wait",
			"--for=condition=Ready",
			"pod/installation-network-probe",
			"--timeout=120s",
		); checkErr != nil {
			return checkErr
		}
		if _, checkErr := kubectl(ctx, "-n",
			target,
			"exec",
			"installation-network-probe",
			"--",
			"nc",
			"-z",
			"-w",
			"3",
			"registry.installation.localhost",
			"5000",
		); checkErr != nil {
			return fmt.Errorf("network-policy probe cannot reach registry from %s: %w", target, checkErr)
		}
	}
	if _, checkErr := kubectl(ctx, "-n",
		fixtureNamespace,
		"exec",
		"installation-network-probe",
		"--",
		"nc",
		"-z",
		"-w",
		"3",
		fixtureKubernetesHost,
		fixtureKubernetesPort,
	); checkErr != nil {
		return errUnrestrictedProbeFailed
	}
	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()
	retry := time.NewTicker(time.Second)
	defer retry.Stop()
	for {
		if _, checkErr := kubectl(ctx, "-n",
			namespace,
			"exec",
			"installation-network-probe",
			"--",
			"nc",
			"-z",
			"-w",
			"3",
			fixtureKubernetesHost,
			fixtureKubernetesPort,
		); checkErr != nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errNetworkPolicyProbeAllowed
		case <-retry.C:
		}
	}

	return nil
}

func kubectl(ctx context.Context, args ...string) ([]byte, error) {
	return command(ctx, "", nil, "kubectl", args...)
}
func locoadm(ctx context.Context, args ...string) ([]byte, error) {
	return command(ctx, "", nil, "locoadm", args...)
}

// The file-store shape is owned by cmd/internal/keychain. The harness reads the
// normal CLI-issued session to call application APIs that have no CLI subcommand.
func fixtureAPI() (*rpc.Clients, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(home, ".loco", "credentials.json"))
	if err != nil {
		return nil, err
	}
	var stored struct {
		Host  string `json:"host"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, err
	}
	return rpc.ForHost(stored.Host, stored.Token), nil
}

func waitHTTPS(ctx context.Context, client *http.Client, request *http.Request) error {
	deadline, cancel := context.WithTimeout(ctx, httpsReadyTimeout)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		response, err := client.Do(request.Clone(deadline))
		if err == nil {
			_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, fixtureResponseLimit))
			closeErr := response.Body.Close()
			if response.StatusCode == http.StatusOK && readErr == nil && closeErr == nil {
				return nil
			}
		}
		select {
		case <-deadline.Done():
			return errHTTPSReadiness
		case <-ticker.C:
		}
	}
}
