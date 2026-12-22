package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

var (
	errTLS12Accepted    = errors.New("gateway accepted a TLS 1.2 handshake")
	errNoHTTP2          = errors.New("gateway did not negotiate HTTP/2")
	errEnvoyPorts       = errors.New("worker Envoy Service does not serve TCP 443 without UDP 443")
	errSecretUnchanged  = errors.New("locoadm upgrade did not apply the changed API environment")
	errTLSFixtureValues = errors.New("TLS fixture values are missing an expected key")
)

const (
	changedVariable = "E2E_CHANGED"
	changedValue    = "changed"
)

// verifyTLSMinimum turns TLS on with locoadm upgrade, new values and a changed Secret. It runs last, because it
// changes the API URL.
func verifyTLSMinimum(ctx context.Context, hostname string) (result error) {
	roots, err := fixtureRoots(ctx)
	if err != nil {
		return err
	}
	path := filepath.Join(installationDirectory(), controlPlaneRelease+".yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	values, err := tlsControlPlaneValues(string(data))
	if err != nil {
		return err
	}
	//nolint:gosec // The path is fixed inside the operator pod.
	if err = os.WriteFile(path, []byte(values), 0600); err != nil {
		return err
	}
	if err = changeAPIEnvironment(); err != nil {
		return err
	}
	if err = upgradePlatform(ctx, installationDirectory()); err != nil {
		return err
	}
	if err = requireAPIEnvironmentChanged(ctx); err != nil {
		return err
	}
	if err := configureGatewayDNS(ctx, false); err != nil {
		return err
	}
	for _, target := range []struct{ address, serverName string }{
		{fixtureAPIHost + ":443", fixtureAPIHost},
		{fixtureWebHost + ":443", fixtureWebHost},
		{fixtureIngestHost + ":443", fixtureIngestHost},
		{hostname + ":443", hostname},
		// The worker Gateway picks the other app domain's listener by SNI alone.
		{hostname + ":443", "probe." + fixtureOtherAppsDomain},
	} {
		if err := waitTLS(ctx, target.address, target.serverName, roots); err != nil {
			return fmt.Errorf("TLS for %s: %w", target.serverName, err)
		}
	}
	return requireNoHTTP3(ctx)
}

// changeAPIEnvironment adds a variable to the API environment Secret in the installation's directory.
func changeAPIEnvironment() error {
	path := filepath.Join(installationDirectory(), "secrets", "api-env.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var secret map[string]any
	if err = yaml.Unmarshal(data, &secret); err != nil {
		return err
	}
	variables, ok := secret["stringData"].(map[string]any)
	if !ok {
		return errSecretUnchanged
	}
	variables[changedVariable] = changedValue
	if data, err = yaml.Marshal(secret); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func requireAPIEnvironmentChanged(ctx context.Context) error {
	output, err := kubectl(ctx, "-n", controlNamespace, kubectlGet, "secret", "loco-api-env", "-o",
		`go-template={{index .data "`+changedVariable+`" | base64decode}}`)
	if err != nil {
		return err
	}
	if string(output) != changedValue {
		return errSecretUnchanged
	}
	return nil
}

// requireNoHTTP3 checks that the worker's Envoy Service serves TCP 443 and, with HTTP/3 off, no UDP 443.
func requireNoHTTP3(ctx context.Context) error {
	output, err := kubectl(ctx, "-n", controlNamespace, "get", "services", "-l", gatewaySelector("eg"),
		"-o", `jsonpath={range .items[0].spec.ports[*]}{.protocol}/{.port}{" "}{end}`)
	if err != nil {
		return err
	}
	ports := strings.Fields(string(output))
	if !slices.Contains(ports, "TCP/443") || slices.Contains(ports, "UDP/443") {
		return fmt.Errorf("%w: %v", errEnvoyPorts, ports)
	}
	return nil
}

const tlsIssuerKindKey = "kind"

func tlsControlPlaneValues(source string) (string, error) {
	var values map[string]any
	if err := yaml.Unmarshal([]byte(source), &values); err != nil {
		return "", err
	}
	for _, update := range []struct {
		path  string
		value any
	}{
		{"certManager.enabled", true},
		{"certManager.issuer", map[string]any{
			"create": false, "name": "installation-ca", tlsIssuerKindKey: "ClusterIssuer",
		}},
		{"api.env.WEB_URL", "https://" + fixtureWebHost},
		{"api.env.CORS_ALLOWED_ORIGINS", "https://" + fixtureWebHost},
	} {
		parent := values
		keys := strings.Split(update.path, ".")
		for _, key := range keys[:len(keys)-1] {
			nested, exists := parent[key].(map[string]any)
			if !exists {
				return "", fmt.Errorf("%w: %s", errTLSFixtureValues, update.path)
			}
			parent = nested
		}
		key := keys[len(keys)-1]
		if _, exists := parent[key]; !exists {
			return "", fmt.Errorf("%w: %s", errTLSFixtureValues, update.path)
		}
		parent[key] = update.value
	}
	values["gateway"] = map[string]any{"tls": map[string]any{"minVersion": "1.3"}}
	data, err := yaml.Marshal(values)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func waitTLS(ctx context.Context, address, serverName string, roots *x509.CertPool) error {
	ctx, cancel := context.WithTimeout(ctx, httpsReadyTimeout)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		err := requireTLS(ctx, address, serverName, roots)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-ticker.C:
		}
	}
}

// requireTLS checks that the gateway negotiates HTTP/2 over TLS 1.3 and rejects TLS 1.2.
func requireTLS(ctx context.Context, address, serverName string, roots *x509.CertPool) error {
	for _, version := range []uint16{tls.VersionTLS13, tls.VersionTLS12} {
		dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: time.Second}, Config: &tls.Config{
			RootCAs: roots, ServerName: serverName, MinVersion: version, MaxVersion: version,
			NextProtos: []string{"h2", "http/1.1"},
		}}
		connection, err := dialer.DialContext(ctx, "tcp", address)
		if err != nil {
			// A network or certificate error does not prove that TLS 1.2 was rejected.
			if version == tls.VersionTLS12 &&
				strings.Contains(err.Error(), "remote error: tls: protocol version not supported") {
				return nil
			}
			return err
		}
		var protocol string
		if tlsConnection, ok := connection.(*tls.Conn); ok {
			protocol = tlsConnection.ConnectionState().NegotiatedProtocol
		}
		if err := connection.Close(); err != nil {
			return err
		}
		if version == tls.VersionTLS13 && protocol != "h2" {
			return fmt.Errorf("%w: ALPN chose %q", errNoHTTP2, protocol)
		}
		if version == tls.VersionTLS12 {
			return errTLS12Accepted
		}
	}
	return nil
}
