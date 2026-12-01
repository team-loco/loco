package platform

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	capacityRelay = "loco-agent-capacity-relay"
	// agentPod names the host agent in its own telemetry.
	agentPod = "loco-worker-agent-e2e"
	// agentMetricInterval is how often the host agent exports its own metrics.
	agentMetricInterval = 5 * time.Second
	platformOTLPPort    = 4318
)

// The test agent runs on the host. A fixture on kind's network relays its capacity port, and a
// pod with the agent's name label relays that fixture, so the cluster collector discovers and
// scrapes it the way it scrapes the chart's agent. The same pod relays the agent's own metrics,
// forwarded from the host, to the cluster collector's platform pipeline.
func (p *Platform) relayAgentCapacity(ctx context.Context) error {
	name := p.capacityContainer()
	port := p.agentVariable("LOCO_CAPACITY_METRICS_ADDRESS")
	_, chartPort, found := strings.Cut(port, ":")
	if !found {
		return fmt.Errorf("the agent Deployment exports capacity on %q", port)
	}
	conf := filepath.Join(p.dir, "capacity.conf")
	if err := writeReadable(conf, []byte(fmt.Sprintf(`server {
    listen %s;
    location / {
        proxy_pass http://host.docker.internal:%d;
    }
}
`, chartPort, p.ports.capacity))); err != nil {
		return err
	}
	image := fromImage(p.root, "tests/e2e/fixtures/public-image/Dockerfile")
	if err := p.pullImages(ctx, image); err != nil {
		return err
	}
	if err := p.removeContainers(ctx, name); err != nil {
		return err
	}
	if _, err := p.Command(ctx, "docker", "run", "-d", "--name", name, "--network", "kind",
		"--add-host", "host.docker.internal:host-gateway",
		"-v", conf+":/etc/nginx/conf.d/default.conf:ro", image); err != nil {
		return err
	}
	ip, err := p.Command(ctx, "docker", "inspect", "--format", "{{.NetworkSettings.Networks.kind.IPAddress}}", name)
	if err != nil {
		return err
	}
	if _, err = p.Kubectl(ctx, "-n", locoNamespace, "delete", "pod", capacityRelay, "--ignore-not-found",
		"--wait"); err != nil {
		return err
	}
	if err = p.Apply(ctx, fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata:
  name: %[1]s
  namespace: %[2]s
data:
  default.conf: |
    server {
        listen %[3]s;
        location / {
            proxy_pass http://%[4]s:%[3]s;
        }
    }
    server {
        listen %[6]d;
        location / {
            proxy_pass http://cluster-collector-platform.%[7]s.svc.cluster.local:%[6]d;
        }
    }
---
apiVersion: v1
kind: Pod
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    app.kubernetes.io/name: loco-agent
spec:
  securityContext:
    runAsNonRoot: true
    seccompProfile: {type: RuntimeDefault}
  containers:
    - name: relay
      image: %[5]s
      ports:
        - containerPort: %[3]s
        - containerPort: %[6]d
      securityContext:
        allowPrivilegeEscalation: false
        capabilities: {drop: [ALL]}
      volumeMounts:
        - name: config
          mountPath: /etc/nginx/conf.d
  volumes:
    - name: config
      configMap:
        name: %[1]s
`, capacityRelay, locoNamespace, chartPort, strings.TrimSpace(ip), p.PublicImage, platformOTLPPort,
		p.CollectorNamespace())); err != nil {
		return err
	}
	if _, err = p.Kubectl(ctx, "-n", locoNamespace, "wait", "--for=condition=Ready", "pod/"+capacityRelay,
		"--timeout="+readyTimeout.String()); err != nil {
		return err
	}
	return p.forwardAgentMetrics(ctx)
}

// forwardAgentMetrics forwards the host agent's OTLP port to the relay pod's platform pipeline listener.
func (p *Platform) forwardAgentMetrics(ctx context.Context) error {
	p.stopProcess(agentMetricsForward)
	if err := p.startProcess(agentMetricsForward, nil, "kubectl", "--context", p.kubeContext, "-n", locoNamespace,
		"port-forward", "--address", "127.0.0.1", "pod/"+capacityRelay,
		fmt.Sprintf("%d:%d", p.ports.platformOTLP, platformOTLPPort)); err != nil {
		return err
	}
	return waitFor(ctx, readyTimeout, "the agent metrics port-forward", func(ctx context.Context) error {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(p.ports.platformOTLP))
		if err != nil {
			return err
		}
		return conn.Close()
	})
}

const agentMetricsForward = "agent-metrics-forward"

// agentCapacityAddress is where the host agent serves its capacity endpoint.
func (p *Platform) agentCapacityAddress() string {
	return ":" + strconv.Itoa(p.ports.capacity)
}
