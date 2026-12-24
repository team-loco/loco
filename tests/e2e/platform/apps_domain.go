package platform

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	appsZoneBegin = "    # e2e-apps-domain-start\n"
	appsZoneEnd   = "    # e2e-apps-domain-end\n"
	dnsTimeout    = 3 * time.Minute
)

var errNotPEM = errors.New("the gateway certificate is not PEM")

// AppsClient reaches https://<host>.<app domain> through the gateway and trusts only its certificate.
func (p *Platform) AppsClient(tb testing.TB) *http.Client {
	tb.Helper()
	transport, err := p.appsTransport()
	if err != nil {
		tb.Fatal(err)
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: transport}
}

// AppsEnv is the environment in which a Go program reaches the app domain's hosts through the gateway.
func (p *Platform) AppsEnv() []string {
	// SSL_CERT_DIR adds the gateway's certificate to the system roots, which SSL_CERT_FILE would replace.
	return []string{"HTTPS_PROXY=" + p.appsProxyURL, "SSL_CERT_DIR=" + filepath.Dir(p.gatewayCertificate())}
}

func (p *Platform) newAppsTransport() (*http.Transport, error) {
	roots, err := p.gatewayRoots()
	if err != nil {
		return nil, err
	}
	return &http.Transport{
		DialContext:     p.dialApps,
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}, nil
}

// GatewayCA is the PEM certificate the gateway serves the app domain with.
func (p *Platform) GatewayCA(tb testing.TB) string {
	tb.Helper()
	data, err := os.ReadFile(p.gatewayCertificate())
	if err != nil {
		tb.Fatal(err)
	}
	return string(data)
}

// gatewayRoots trusts only the gateway's certificate.
func (p *Platform) gatewayRoots() (*x509.CertPool, error) {
	pem, err := os.ReadFile(p.gatewayCertificate())
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errNotPEM
	}
	return roots, nil
}

// gatewayCertificate is the gateway's certificate, alone in its directory so the directory can be a
// process's SSL_CERT_DIR.
func (p *Platform) gatewayCertificate() string {
	return filepath.Join(p.dir, "gateway-roots", "gateway-tls.crt")
}

// reachBuckets lets pods and the API reach bucket endpoints when the shard runs buckets.
func (p *Platform) reachBuckets(ctx context.Context) error {
	if !p.Buckets {
		return nil
	}
	if err := p.resolveAppsDomain(ctx); err != nil {
		return err
	}
	return p.startAppsProxy()
}

// resolveAppsDomain makes pods resolve every name under the app domain to the gateway's Service,
// as public DNS resolves it to the gateway's load balancer.
func (p *Platform) resolveAppsDomain(ctx context.Context) error {
	var address string
	err := waitFor(ctx, readyTimeout, "the gateway Service", func(ctx context.Context) (err error) {
		address, err = p.Kubectl(ctx, "-n", locoNamespace, "get", "services", "-l", gatewaySelector,
			"-o", "jsonpath={.items[0].spec.clusterIP}")
		return err
	})
	if err != nil {
		return err
	}
	core, err := p.Kubectl(ctx, "-n", "kube-system", "get", "configmap", "coredns", "-o", "jsonpath={.data.Corefile}")
	if err != nil {
		return err
	}
	if before, rest, found := strings.Cut(core, appsZoneBegin); found {
		_, after, _ := strings.Cut(rest, appsZoneEnd)
		core = before + after
	}
	// musl fails a lookup whose AAAA query answers NXDOMAIN, so AAAA answers empty.
	match := `\.` + regexp.QuoteMeta(appDomain) + `\.$`
	zone := fmt.Sprintf(
		"%s    template IN A %[2]s {\n        match %[5]s\n        answer \"{{ .Name }} 30 IN A %[3]s\"\n    }\n"+
			"    template IN AAAA %[2]s {\n        match %[5]s\n        rcode NOERROR\n    }\n%[4]s",
		appsZoneBegin,
		appDomain,
		strings.TrimSpace(address),
		appsZoneEnd,
		match,
	)
	core = strings.Replace(core, "    kubernetes cluster.local", zone+"    kubernetes cluster.local", 1)
	patch, err := json.Marshal(map[string]any{"data": map[string]string{"Corefile": core}})
	if err != nil {
		return err
	}
	if _, err = p.Kubectl(ctx, "-n", "kube-system", "patch", "configmap", "coredns", "--type=merge",
		"--patch", string(patch)); err != nil {
		return err
	}
	if _, err = p.Kubectl(ctx, "-n", "kube-system", "rollout", "restart", "deployment/coredns"); err != nil {
		return err
	}
	_, err = p.Kubectl(ctx, "-n", "kube-system", "rollout", "status", "deployment/coredns",
		"--timeout="+dnsTimeout.String())
	return err
}

// startAppsProxy starts an HTTPS proxy that tunnels app domain hosts to the gateway, for the API
// on the host to reach bucket endpoints; Run closes it.
func (p *Platform) startAppsProxy() error {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	p.appsProxy = &http.Server{Handler: http.HandlerFunc(p.tunnel), ReadHeaderTimeout: 10 * time.Second}
	p.appsProxyURL = "http://" + listener.Addr().String()
	go func() {
		if err := p.appsProxy.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			logf("apps proxy: %v", err)
		}
	}()
	return nil
}

func (p *Platform) tunnel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "only CONNECT", http.StatusMethodNotAllowed)
		return
	}
	upstream, err := p.dialApps(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	// Either side closing ends the tunnel; the deferred closes stop the other copy.
	done := make(chan error, 2)
	relay := func(destination io.Writer, source io.Reader) {
		_, err := io.Copy(destination, source)
		done <- err
	}
	go relay(upstream, buffered)
	go relay(client, upstream)
	if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) {
		logf("apps proxy tunnel to %s: %v", r.Host, err)
	}
}

// dialApps dials the gateway's forwarded HTTPS port for an app domain host on 443, and address
// itself otherwise.
func (p *Platform) dialApps(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(host, "."+appDomain) && port == strconv.Itoa(gatewayHTTPSPort) {
		address = "127.0.0.1:" + strconv.Itoa(p.ports.gatewayTLS)
	}
	return (&net.Dialer{}).DialContext(ctx, network, address)
}
