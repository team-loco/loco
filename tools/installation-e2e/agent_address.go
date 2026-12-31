package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	gatewayServiceAddress = controlPlaneRelease + "." + controlNamespace + ".svc:443"
	agentDeployment       = "deployment/" + workerRelease + "-agent"
	agentConnected        = "sync stream connected"
	// unroutable is an address of the documentation range, which leads nowhere.
	unroutable = "192.0.2.1"
)

var (
	errAgentLog         = errors.New("the agent's log lacks an expected line")
	errAgentTrustsOther = errors.New("the agent connected to a gateway with another host's certificate")
	errGatewayUnchanged = errors.New("the gateway does not serve the other host's certificate")
)

// verifyAgentAddress has the agent reach the control plane's gateway at agent.controlPlaneAddress alone: its pod
// resolves the API's public hostname to an unroutable address. The agent must register and sync over TLS, and refuse
// the gateway once it serves another host's certificate.
func verifyAgentAddress(ctx context.Context) error {
	if err := trustFixtureCA(ctx); err != nil {
		return err
	}
	if _, err := waitAgentLog(ctx, "registered with control plane", agentConnected); err != nil {
		return err
	}

	patch := fmt.Sprintf(`[{"op":"test","path":"/spec/listeners/1/name","value":"https-api"},`+
		`{"op":"replace","path":"/spec/listeners/1/tls/certificateRefs/0/name","value":"%s-ui-tls"}]`, controlPlaneRelease)
	if _, err := kubectl(ctx, "-n", controlNamespace, "patch", "gateway", controlPlaneRelease,
		"--type=json", "--patch", patch); err != nil {
		return err
	}
	if err := waitOtherCertificate(ctx); err != nil {
		return err
	}
	if err := rollAgent(ctx, "restart"); err != nil {
		return err
	}
	log, err := waitAgentLog(ctx, "certificate is valid for "+fixtureWebHost+", not "+fixtureAPIHost)
	if err != nil {
		return err
	}
	if strings.Contains(log, agentConnected) {
		return errAgentTrustsOther
	}
	return nil
}

// trustFixtureCA adds the fixture's CA to the system roots of the agent's pod.
func trustFixtureCA(ctx context.Context) error {
	// fixtureRoots leaves the CA in this file.
	if _, err := kubectl(ctx, "-n", workerNamespace, "create", "configmap", "installation-ca",
		"--from-file=ca.crt="+os.Getenv("SSL_CERT_FILE")); err != nil {
		return err
	}
	patch := fmt.Sprintf(`spec:
  template:
    spec:
      hostAliases: [{ip: %s, hostnames: [%s]}]
      volumes: [{name: ca, configMap: {name: installation-ca}}]
      containers:
        - name: %s-agent
          volumeMounts: [{name: ca, mountPath: /etc/ssl/certs/installation-ca.crt, subPath: ca.crt}]
`, unroutable, fixtureAPIHost, workerRelease)
	if _, err := kubectl(ctx, "-n", workerNamespace, "patch", agentDeployment, "--patch", patch); err != nil {
		return err
	}
	return rollAgent(ctx, "status")
}

// rollAgent runs a rollout command on the agent and waits until its new pod is ready.
func rollAgent(ctx context.Context, action string) error {
	for _, step := range slices.Compact([]string{action, "status"}) {
		if _, err := kubectl(ctx, "-n", workerNamespace, "rollout", step, agentDeployment); err != nil {
			return err
		}
	}
	return nil
}

// waitAgentLog waits until the agent's log holds every one of lines, prints those lines and returns the log.
func waitAgentLog(ctx context.Context, lines ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, platformReadyTimeout)
	defer cancel()
	for {
		output, err := kubectl(ctx, "-n", workerNamespace, "logs", agentDeployment)
		var found []string
		for _, line := range lines {
			for logged := range strings.Lines(string(output)) {
				if strings.Contains(logged, line) {
					found = append(found, logged)
					break
				}
			}
		}
		if len(found) == len(lines) {
			fmt.Print(strings.Join(found, ""))
			return string(output), nil
		}
		select {
		case <-ctx.Done():
			return "", errors.Join(fmt.Errorf("%w: want %q, got %s", errAgentLog, lines, output), err)
		case <-time.After(platformPoll):
		}
	}
}

// waitOtherCertificate waits until the gateway answers for the API's hostname with another host's certificate.
func waitOtherCertificate(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, httpsReadyTimeout)
	defer cancel()
	dialer := tls.Dialer{Config: &tls.Config{ServerName: fixtureAPIHost, MinVersion: tls.VersionTLS13}}
	for {
		connection, err := dialer.DialContext(ctx, "tcp", gatewayServiceAddress)
		if _, mismatch := errors.AsType[x509.HostnameError](err); mismatch {
			return nil
		}
		if err == nil {
			err = errors.Join(errGatewayUnchanged, connection.Close())
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(time.Second):
		}
	}
}
