package platform

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

const capacityRelay = "loco-agent-capacity-relay"

// The test agent runs on the host. A fixture on kind's network relays its capacity port, and a
// pod with the agent's name label relays that fixture, so the cluster collector discovers and
// scrapes it the way it scrapes the chart's agent.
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
`, capacityRelay, locoNamespace, chartPort, strings.TrimSpace(ip), p.PublicImage)); err != nil {
		return err
	}
	_, err = p.Kubectl(ctx, "-n", locoNamespace, "wait", "--for=condition=Ready", "pod/"+capacityRelay,
		"--timeout="+readyTimeout.String())
	return err
}

// agentCapacityAddress is where the host agent serves its capacity endpoint.
func (p *Platform) agentCapacityAddress() string {
	return ":" + strconv.Itoa(p.ports.capacity)
}
