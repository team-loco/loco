package platform

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/team-loco/loco/internal/kindnode"
	"github.com/team-loco/loco/internal/testres"
)

// kindnetImage replaces kind's kindnetd, which drops queued packets on each policy sync (kube-network-policies#403).
const kindnetImage = "gcr.io/k8s-staging-kind/kindnetd:v20261113-1a24c920@sha256:" +
	"4ff5847915aec9d4cecdd62bde435e2f214a31ea3f1b1050cbaf4622b0e0d770"

// setupKind reuses the run's kind cluster when it is reachable and runs the same node image, and
// creates it otherwise.
func (c *Cluster) setupKind(ctx context.Context) error {
	if err := c.lease.Add(ctx, testres.KindCluster, c.cluster); err != nil {
		return err
	}
	node := kindNodeImage(c.root)
	clusters, err := c.Command(ctx, "kind", "get", "clusters")
	if err != nil {
		return err
	}
	if slices.Contains(strings.Fields(clusters), c.cluster) {
		var retained string
		retained, err = c.Command(ctx, "docker", "inspect", "--format", "{{.Config.Image}}", c.Node())
		if err != nil {
			return err
		}
		if strings.TrimSpace(retained) != node {
			return fmt.Errorf(
				"retained cluster %s runs %s, not %s; run mise run e2e:teardown %s before changing Kubernetes versions",
				c.cluster,
				strings.TrimSpace(retained),
				node,
				c.shard,
			)
		}
		if err = c.writeKubeconfig(ctx); err != nil {
			return err
		}
		if _, err = c.Kubectl(ctx, "cluster-info"); err == nil {
			c.clusterReused = true
			logf("Reusing kind cluster %s", c.cluster)
			return c.configureKindNode(ctx)
		}
		logf("Kind cluster %s is unreachable, recreating it", c.cluster)
		if _, err = c.Command(
			ctx,
			"kind",
			"delete",
			"cluster",
			"--name",
			c.cluster,
			"--kubeconfig",
			c.kubeconfig,
		); err != nil {
			return err
		}
	}
	config, err := os.ReadFile(filepath.Join(c.root, "tests", "e2e", "kind-e2e.yml"))
	if err != nil {
		return err
	}
	if len(c.portMappings) > 0 {
		config = append(config, "    extraPortMappings:\n"...)
	}
	for nodePort, hostPort := range c.portMappings {
		config = fmt.Appendf(config, "      - {containerPort: %d, hostPort: %d, listenAddress: 127.0.0.1}\n",
			nodePort, hostPort)
	}
	reserved, err := c.lease.Ports(ctx, 1)
	if err != nil {
		return err
	}
	config = fmt.Appendf(config, "\nnetworking:\n  apiServerPort: %d\n", reserved[0])
	if _, err := c.commandStdin(
		ctx,
		config,
		"kind",
		"create",
		"cluster",
		"--retain",
		"--image",
		node,
		"--config",
		"-",
		"--name",
		c.cluster,
		"--kubeconfig",
		c.kubeconfig,
	); err != nil {
		return err
	}
	if err := c.writeKubeconfig(ctx); err != nil {
		return err
	}
	return c.configureKindNode(ctx)
}

func (c *Cluster) configureKindNode(ctx context.Context) error {
	if _, err := c.Command(
		ctx, "docker", "exec", c.Node(), "sh", "-ec", kindnode.PrepareUserNamespaceSysfs,
	); err != nil {
		return fmt.Errorf("prepare kind node sysfs for pod user namespaces: %w", err)
	}
	if _, err := c.Kubectl(
		ctx, "-n", "kube-system", "set", "image", "daemonset/kindnet", "kindnet-cni="+kindnetImage,
	); err != nil {
		return err
	}
	if _, err := c.Kubectl(
		ctx, "-n", "kube-system", "rollout", "status", "daemonset/kindnet", "--timeout=3m",
	); err != nil {
		return fmt.Errorf(
			"kindnet did not start with %s, check that the image can still be pulled: %w", kindnetImage, err,
		)
	}
	return nil
}

func (c *Cluster) writeKubeconfig(ctx context.Context) error {
	config, err := c.Command(ctx, "kind", "get", "kubeconfig", "--name", c.cluster)
	if err != nil {
		return err
	}
	return os.WriteFile(c.kubeconfig, []byte(config), 0o600)
}

// installWorker installs the loco-worker chart; with collectors it adds the OpenTelemetry
// collectors exporting to the ingest container.
func (p *Platform) installWorker(ctx context.Context, images *images, collectors bool) error {
	if err := p.gatewayTLSSecret(ctx); err != nil {
		return err
	}
	args := []string{
		"upgrade", "--install", workerRelease, filepath.Join(p.root, "charts", "loco-worker"),
		"--kubeconfig", p.kubeconfig, "--kube-context", p.kubeContext, "--namespace", locoNamespace,
		"--values", filepath.Join(p.root, "charts", "loco-worker", "tests", "kind-values.yaml"),
		"--values", filepath.Join(p.root, "tests", "e2e", "worker-values.yaml"),
		setFlag, "global.domain.apps={" + appDomain + "}",
		setFlag, "global.region=" + clusterRegion,
		setFlag, "certManager.existingTLSSecret=" + gatewayTLSSecret,
		setFlag, "controller.image.repository=" + repository(images.controller),
		setFlag, "controller.image.tag=" + tag(images.controller),
	}
	if p.Builds {
		egress, err := json.Marshal(p.buildEgress)
		if err != nil {
			return err
		}
		args = append(args,
			setFlag, "builds.builderImage.repository="+repository(images.builder),
			setFlag, "builds.builderImage.tag="+tag(images.builder),
			"--set-json", "builds.privateEgress="+string(egress),
			"--set-file", "builds.buildkitdConfig="+p.buildkitdConfig)
	} else {
		args = append(args, setFlag, "cluster.role=apps")
	}
	if p.ApplicationFallback {
		if p.clusterReused {
			if _, err := p.Kubectl(ctx, "-n", workerRelease+"-fallback", "delete",
				"backendtlspolicy", "control-plane", "--ignore-not-found"); err != nil {
				return err
			}
		}
		args = append(
			args, setFlag, fmt.Sprintf("env.CONTROL_PLANE_URL=https://%s:%d", fallbackAPIHost, fallbackAPIPort),
		)
	}
	if collectors {
		args = append(args, "--values", filepath.Join(p.root, "tests", "e2e", "obs-values.yaml"),
			setFlag, fmt.Sprintf("global.exporter.endpoint=http://%s:%d", p.ingestContainer(), p.values.ingestHTTPPort))
	} else {
		args = append(
			args,
			"--set",
			"nodeCollector.enabled=false",
			"--set",
			"workloadCollector.enabled=false",
			"--set",
			"clusterCollector.enabled=false",
			"--set",
			"global.platformTelemetry.enabled=false",
		)
	}
	if p.Observability {
		args = append(args, setFlag, "global.exporter.ingestToken.enabled=true")
	}
	if p.Buckets {
		args = append(args, "--values", filepath.Join(p.root, "tests", "e2e", "bucket-values.yaml"),
			setFlag, "objectStore.existingTLSSecret="+gatewayTLSSecret)
	}
	if p.Volumes {
		args = append(args, "--values", filepath.Join(p.root, "tests", "e2e", "volume-values.yaml"),
			setFlag, "volumes.backups.endpoint="+p.S3Endpoint)
	}
	if p.RegistryToken {
		args = append(
			args,
			"--set",
			"registry.auth=token",
			"--set",
			"registry.pullSecretName=",
			"--set",
			"builds.pushSecretName=",
			"--set",
			"agent.registryCredentialCheckInterval="+registryCredentialCheckInterval,
		)
	}
	args = append(args, "--wait=legacy", "--timeout", rolloutTimeout.String())
	if _, err := p.Command(ctx, "helm", args...); err != nil {
		return err
	}
	if p.ApplicationFallback {
		if err := p.trustApplicationFallbackProxy(ctx); err != nil {
			return err
		}
	}
	if !p.Builds && p.clusterReused {
		if _, err := p.Kubectl(
			ctx,
			"delete",
			"namespace",
			p.BuildNamespace,
			"--ignore-not-found",
			"--wait",
			"--timeout",
			readyTimeout.String(),
		); err != nil {
			return err
		}
	}
	if err := p.readAgentEnv(ctx); err != nil {
		return err
	}
	return p.WaitDeployments(ctx, locoNamespace, gatewaySelector, rolloutTimeout)
}

// readAgentEnv reads the agent's environment from the chart's agent Deployment, which the chart
// installs without replicas, so the host agent runs with the settings the chart would give it.
func (p *Platform) readAgentEnv(ctx context.Context) error {
	manifest, err := p.Command(ctx, "helm", "get", "manifest", workerRelease, "--kubeconfig", p.kubeconfig,
		"--kube-context", p.kubeContext, "--namespace", locoNamespace)
	if err != nil {
		return err
	}
	out, err := p.commandStdin(ctx, []byte(manifest), "yq", "-o", "json",
		`select(.kind == "Deployment" and .metadata.name == "`+workerRelease+`-agent")`)
	if err != nil {
		return err
	}
	var deployment appsv1.Deployment
	if err := json.Unmarshal([]byte(out), &deployment); err != nil {
		return fmt.Errorf("decode the agent Deployment: %w", err)
	}
	p.agentEnv = nil
	for _, variable := range deployment.Spec.Template.Spec.Containers[0].Env {
		if variable.ValueFrom == nil {
			p.agentEnv = append(p.agentEnv, variable)
		}
	}
	return nil
}

func (p *Platform) agentVariable(name string) string {
	for _, variable := range p.agentEnv {
		if variable.Name == name {
			return variable.Value
		}
	}
	return ""
}

// gatewayTLSSecret makes the run's gateway certificate once, so processes that trust it keep
// trusting it when the worker chart is installed again, and stores it in the gateway's Secret.
func (p *Platform) gatewayTLSSecret(ctx context.Context) error {
	key := filepath.Join(p.dir, "gateway-tls.key")
	cert := p.gatewayCertificate()
	if p.gatewayCertMade {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(cert), 0o750); err != nil {
		return err
	}
	if _, err := p.Command(ctx, "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
		"-subj", "/CN=*."+appDomain,
		"-addext", "subjectAltName=DNS:*."+appDomain+
			",DNS:s3."+clusterRegion+"."+appDomain+",DNS:*.s3."+clusterRegion+"."+appDomain,
		"-keyout", key, "-out", cert); err != nil {
		return err
	}
	secret, err := p.Kubectl(ctx, "-n", locoNamespace, "create", "secret", "tls", gatewayTLSSecret,
		"--cert", cert, "--key", key, "--dry-run=client", "-o", "yaml")
	if err != nil {
		return err
	}
	if err := p.Apply(ctx, secret); err != nil {
		return err
	}
	p.gatewayCertMade = true
	return nil
}

const setFlag = "--set"

func repository(reference string) string { return reference[:strings.LastIndex(reference, ":")] }
func tag(reference string) string        { return reference[strings.LastIndex(reference, ":")+1:] }

// GatewayHTTPSResponse requests path at host through the gateway's HTTPS listener.
// It trusts only the run's gateway certificate and checks it covers host.
func (p *Platform) GatewayHTTPSResponse(
	ctx context.Context, host, path string, header http.Header,
) (*http.Response, error) {
	roots, err := p.gatewayRoots()
	if err != nil {
		return nil, err
	}
	client := http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{RootCAs: roots, ServerName: host, MinVersion: tls.VersionTLS12},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	request, err := http.NewRequestWithContext(
		ctx, http.MethodGet, "https://127.0.0.1:"+strconv.Itoa(p.ports.gatewayTLS)+path, nil,
	)
	if err != nil {
		return nil, err
	}
	request.Host = host
	maps.Copy(request.Header, header)
	return client.Do(request)
}
