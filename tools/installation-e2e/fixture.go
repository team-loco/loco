package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"
	"time"

	registryname "github.com/google/go-containerregistry/pkg/name"
	"sigs.k8s.io/yaml"

	"github.com/team-loco/loco/internal/portforward"
	"github.com/team-loco/loco/internal/testres"
)

var (
	errDockerBuildx              = errors.New("installation fixture requires the Docker Buildx plugin")
	errDependencyPin             = errors.New("fixture dependency pin is missing")
	errDockerPlatform            = errors.New("installation fixture requires a Linux Docker daemon")
	errProviderPasswordPin       = errors.New("fixture IdP has no pinned password hash")
	errRegistryAccessConfig      = errors.New("invalid fixture registry access configuration")
	errRegistryAddress           = errors.New("registry fixture has no service address")
	errRegistryHTTPConfig        = errors.New("invalid fixture registry HTTP configuration")
	errRegistryReadinessEndpoint = errors.New("invalid registry readiness endpoint")
	errRegistryRepositoryConfig  = errors.New("invalid fixture registry repository configuration")
)

const (
	// fixtureRegion is the region every fixture worker joins.
	fixtureRegion          = "us-ca-1"
	registryForwardTimeout = time.Minute
	registryRequestTimeout = time.Second
	registryProbeInterval  = 100 * time.Millisecond
	fixtureRegistry        = "registry"
	fixtureBuilder         = "builder"
	fixtureDex             = "dex"
	sourceService          = "s3-source"
	fixtureNamespace       = "installation-fixtures"
	controlNamespace       = "loco-system"
	workerNamespace        = "loco-system"
	registryHost           = "registry.installation.localhost:5000"
	fixtureReadyTimeout    = "300s"
	registryReadAction     = "read"
)

type fixture struct {
	root, dir, name, kubeconfig, registryURL string
	apiImage, agentImage                     registryname.Digest
	// commit is the checkout's commit, as its release.json names it.
	commit string
	skip   bool
	// tool installs and upgrades Loco: toolLocoadm, toolFlux or toolHelm.
	tool    string
	version string
	// images names prebuilt images, with * standing for the image name.
	images string
	// dockerHubMirror is the address of a registry mirroring Docker Hub, which CI serves from its cache.
	dockerHubMirror string
	forward         *portforward.Forward
	platform        string
	// lease records the run's kind cluster, compose project and ports in the machine's
	// test-resource registry, owned by the run's directory.
	lease *testres.Lease
}

// newFixture claims the run's lease, which releases the leftovers of runs whose owner is gone,
// and records the run's kind cluster under it.
func newFixture(
	ctx context.Context,
	root string,
	skip bool,
	tool, images, dockerHubMirror string,
) (*fixture, error) {
	digest := sha256.Sum256([]byte(root))
	name := "loco-installation-" + hex.EncodeToString(digest[:4])
	if tool != toolLocoadm {
		name += "-" + tool
	}
	directory := filepath.Join(root, "tests", "e2e", "runs", name)
	if checkErr := os.MkdirAll(directory, 0700); checkErr != nil {
		return nil, checkErr
	}
	registry, err := testres.Default()
	if err != nil {
		return nil, err
	}
	lease, err := registry.Claim(ctx, name, testres.Owner{Path: directory})
	if err != nil {
		return nil, err
	}
	if err := lease.Add(ctx, testres.KindCluster, name); err != nil {
		return nil, err
	}
	return &fixture{
		lease:           lease,
		root:            root,
		dir:             directory,
		name:            name,
		kubeconfig:      filepath.Join(directory, "kubeconfig"),
		skip:            skip,
		tool:            tool,
		version:         "0.0.0-e2e.head",
		images:          images,
		dockerHubMirror: dockerHubMirror,
	}, nil
}

func (f *fixture) acceptance(ctx context.Context) error {
	for _, program := range []string{"docker", "kind", kubectlExecutable, helmExecutable, "mise", "yq"} {
		if _, checkErr := exec.LookPath(program); checkErr != nil {
			return fmt.Errorf("required fixture tool %s: %w", program, checkErr)
		}
	}
	platform, platformErr := command(
		ctx,
		f.root,
		nil,
		"docker",
		"version",
		"--format",
		"{{.Server.Os}}/{{.Server.Arch}}",
	)
	if platformErr != nil {
		return platformErr
	}
	f.platform = strings.TrimSpace(string(platform))
	if !strings.HasPrefix(f.platform, "linux/") {
		return errDockerPlatform
	}
	metadata, metadataErr := command(ctx, f.root, nil, "docker", "info", "--format", "{{json .ClientInfo.Plugins}}")
	if metadataErr != nil {
		return metadataErr
	}
	var plugins []struct {
		Name string `json:"Name"`
	}
	if json.Unmarshal(metadata, &plugins) != nil {
		return errDockerBuildx
	}
	var buildx bool
	for _, plugin := range plugins {
		buildx = buildx || plugin.Name == "buildx"
	}
	if !buildx {
		return errDockerBuildx
	}
	if checkErr := os.Setenv("KUBECONFIG", f.kubeconfig); checkErr != nil {
		return checkErr
	}
	clusters, err := command(ctx, f.root, nil, "kind", "get", "clusters")
	if err != nil {
		return err
	}
	if !strings.Contains("\n"+string(clusters), "\n"+f.name+"\n") {
		if _, checkErr := command(
			ctx,
			f.root,
			nil,
			"kind",
			"create",
			"cluster",
			"--name",
			f.name,
			"--config",
			"tests/e2e/fixtures/installation/kind.yaml",
			"--kubeconfig",
			f.kubeconfig,
			"--wait",
			fixtureReadyTimeout,
		); checkErr != nil {
			return checkErr
		}
	}
	if err = f.prepareKindNodes(ctx); err != nil {
		return err
	}
	if _, checkErr := command(
		ctx,
		f.root,
		nil,
		"kind",
		"export",
		"kubeconfig",
		"--name",
		f.name,
		"--kubeconfig",
		f.kubeconfig,
	); checkErr != nil {
		return checkErr
	}
	// kubeadm excludes the control-plane node from load balancers, but the fixture schedules
	// workloads there too; a Local-policy Gateway proxy placed on it would be unreachable.
	if _, checkErr := command(
		ctx,
		f.root,
		nil,
		"kubectl",
		"label",
		"nodes",
		"-l",
		"node-role.kubernetes.io/control-plane",
		"node.kubernetes.io/exclude-from-external-load-balancers-",
	); checkErr != nil {
		return checkErr
	}
	if checkErr := f.mirrorDockerHub(ctx); checkErr != nil {
		return checkErr
	}
	if cloudErr := f.startLoadBalancer(ctx); cloudErr != nil {
		return cloudErr
	}
	fmt.Println("Provisioning external installation fixtures")
	if checkErr := f.provision(ctx); checkErr != nil {
		return checkErr
	}
	if checkErr := f.forwardRegistry(ctx); checkErr != nil {
		return checkErr
	}
	fmt.Println("Publishing fixture release artifacts")
	previous, current, err := f.releases(ctx)
	if err != nil {
		return err
	}
	operatorImage, err := f.buildOperator(ctx, f.version)
	if err != nil {
		return err
	}
	if checkErr := f.configureClient(ctx, previous, current, operatorImage); checkErr != nil {
		return checkErr
	}
	if _, checkErr := command(
		ctx,
		f.root,
		nil,
		"kubectl",
		"-n",
		fixtureNamespace,
		"wait",
		"--for=condition=Ready",
		"pod/operator",
		"--timeout="+fixtureReadyTimeout,
	); checkErr != nil {
		return checkErr
	}
	if _, err := command(ctx, f.root, nil, "kubectl", "-n", fixtureNamespace, "cp",
		filepath.Join(f.dir, "locoadm"), "operator:/usr/local/bin/locoadm"); err != nil {
		return err
	}
	if f.tool != toolFlux {
		if _, err := command(ctx, f.root, nil, "kubectl", "-n", fixtureNamespace, "cp",
			f.operatorFiles(), "operator:"+operatorFiles); err != nil {
			return err
		}
	}
	fmt.Println("Running public operator and application workflow")
	return f.runOperator(ctx)
}

func (f *fixture) runOperator(ctx context.Context) error {
	out, phase, err := operatorWorkflow(ctx, f.root, f.tool)
	if err != nil {
		inspection, cancel := context.WithTimeout(context.WithoutCancel(ctx), failureSnapshotTimeout)
		defer cancel()
		f.failureSnapshot(inspection, phase)
		return fmt.Errorf("installation acceptance failed: %w", err)
	}
	fmt.Print(string(out))
	return nil
}

// cleanup stops the registry forward and, unless keep is set, releases the run's lease and
// removes the run's directory.
func (f *fixture) cleanup(ctx context.Context, keep bool) error {
	var stopErr error
	if f.forward != nil {
		stopErr = stopForward(f.forward, "registry")
	}
	if keep {
		fmt.Println("Kept installation fixture:", f.name)
		return stopErr
	}
	if err := f.lease.Release(ctx); err != nil {
		return errors.Join(stopErr, err)
	}
	removeErr := os.RemoveAll(f.dir) //nolint:gosec // newFixture derives the directory from the checkout root.
	return errors.Join(stopErr, removeErr)
}

func (f *fixture) apply(ctx context.Context, objects ...map[string]any) error {
	var documents bytes.Buffer
	for _, object := range objects {
		data, err := yaml.Marshal(object)
		if err != nil {
			return err
		}
		documents.Write(data)
		documents.WriteString("\n---\n")
	}
	_, err := command(ctx, f.root, documents.Bytes(), "kubectl", "apply", "-f", "-")
	return err
}

func (f *fixture) pin(ctx context.Context, file, expression string) (string, error) {
	output, err := command(ctx, f.root, nil, "yq", "-r", expression, file)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(output))
	if value == "" || value == "null" {
		return "", errDependencyPin
	}
	return value, nil
}

type fixtureService struct {
	Name    string
	Image   string
	Port    int
	Command []string
	Args    []string
}

func (f *fixture) provision(ctx context.Context) error {
	pins := map[string]string{}
	for _, service := range []string{"postgres", fixtureDex, fixtureRegistry} {
		image, err := f.pin(ctx, "dev/compose.yaml", ".services."+service+".image")
		if err != nil {
			return err
		}
		pins[service] = image
	}
	s3, err := f.pin(ctx, "charts/loco-control-plane/values.yaml", ".openbao.snapshots.rcloneImage")
	if err != nil {
		return err
	}
	services := []fixtureService{
		{Name: "postgres", Image: pins["postgres"], Port: 5432},
		{
			Name:    fixtureDex,
			Image:   pins[fixtureDex],
			Port:    5556,
			Command: []string{fixtureDex, "serve", "/config/dex.yaml"},
		},
		{
			Name:  fixtureRegistry,
			Image: pins[fixtureRegistry],
			Port:  5000,
			Args:  []string{"serve", "/config/registry.json"},
		},
		{
			Name:  "s3",
			Image: s3,
			Port:  8080,
			Command: []string{
				"sh",
				"-c",
				"mkdir -p /data/backups && exec rclone serve s3 --addr :8080 --auth-key fixture-access,fixture-source-canary /data",
			},
		},
		{
			Name:  sourceService,
			Image: s3,
			Port:  8080,
			Command: []string{
				"sh",
				"-c",
				"mkdir -p /data/source && exec rclone serve s3 --force-path-style=false " +
					"--addr :8080 --auth-key fixture-access,fixture-source-canary /data",
			},
		},
	}
	registryData, err := f.registryConfiguration()
	if err != nil {
		return err
	}
	htpasswd, err := os.ReadFile(filepath.Join(f.root, "dev", fixtureRegistry, "htpasswd"))
	if err != nil {
		return err
	}
	dex, err := os.ReadFile(filepath.Join(f.root, "dev", "dex.yaml"))
	if err != nil {
		return err
	}
	hash := ""
	for line := range strings.SplitSeq(string(dex), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "hash:"); ok {
			hash, err = strconv.Unquote(strings.TrimSpace(value))
			if err != nil {
				return err
			}
			break
		}
	}
	if hash == "" {
		return errProviderPasswordPin
	}

	registryRevision := sha256.Sum256(registryData)
	parameters := map[string]any{
		"RegistryConfig": string(registryData),
		"ConfigRevision": hex.EncodeToString(registryRevision[:]),
		"Htpasswd":       string(htpasswd),
		"Email":          fixtureEmail,
		"PasswordHash":   hash,
		"Services":       services,
	}
	if checkErr := f.renderFixture(ctx, "services.yaml", parameters); checkErr != nil {
		return checkErr
	}
	for _, service := range services {
		if err := f.waitFixture(ctx, service.Name); err != nil {
			return err
		}
	}
	return f.registryRouting(ctx)
}

func metadata(name, namespace string) map[string]any {
	return map[string]any{"name": name, "namespace": namespace}
}

func (f *fixture) renderFixture(ctx context.Context, file string, parameters map[string]any) error {
	path := filepath.Join(f.root, "tests", "e2e", "fixtures", "installation", file)
	data, err := renderFixtureFile(path, parameters)
	if err != nil {
		return err
	}
	_, err = command(ctx, f.root, data, "kubectl", "apply", "-f", "-")
	return err
}

func renderFixtureFile(path string, parameters map[string]any) ([]byte, error) {
	functions := template.FuncMap{
		"indent": func(value string, width int) string {
			return strings.TrimRight(
				strings.Repeat(" ", width)+strings.ReplaceAll(value, "\n", "\n"+strings.Repeat(" ", width)),
				" ",
			)
		},
		"quote": strconv.Quote,
		"json":  func(value any) (string, error) { data, err := json.Marshal(value); return string(data), err },
	}
	fixture, err := template.New(filepath.Base(path)).Option("missingkey=error").Funcs(functions).ParseFiles(path)
	if err != nil {
		return nil, err
	}
	var data bytes.Buffer
	if checkErr := fixture.Execute(&data, parameters); checkErr != nil {
		return nil, checkErr
	}
	return data.Bytes(), nil
}

func (f *fixture) registryRouting(ctx context.Context) error {
	data, err := command(
		ctx,
		f.root,
		nil,
		"kubectl",
		"-n",
		fixtureNamespace,
		"get",
		"service",
		fixtureRegistry,
		"-o",
		"jsonpath={.spec.clusterIP}",
	)
	if err != nil {
		return err
	}
	address := strings.TrimSpace(string(data))
	if net.ParseIP(address) == nil {
		return errRegistryAddress
	}
	// CoreDNS makes the declared registry host available to API/build pods. Containerd
	// nodes use the same service IP through a registry mirror, without modifying host DNS.
	core, err := command(
		ctx,
		f.root,
		nil,
		"kubectl",
		"-n",
		"kube-system",
		"get",
		"configmap",
		"coredns",
		"-o",
		"jsonpath={.data.Corefile}",
	)
	if err != nil {
		return err
	}
	sourceIP, err := command(
		ctx,
		f.root,
		nil,
		"kubectl",
		"-n",
		fixtureNamespace,
		"get",
		"service",
		sourceService,
		"-o",
		"jsonpath={.spec.clusterIP}",
	)
	if err != nil {
		return err
	}
	text := string(core)
	if !strings.Contains(text, "registry.installation.localhost") {
		text = strings.Replace(
			text,
			"    kubernetes cluster.local",
			"    hosts {\n        "+address+" registry.installation.localhost\n        "+strings.TrimSpace(
				string(sourceIP),
			)+" s3.installation.localhost source.s3.installation.localhost\n"+
				"        fallthrough\n    }\n    kubernetes cluster.local",
			1,
		)
	}
	if checkErr := f.apply(
		ctx,
		map[string]any{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   metadata("coredns", "kube-system"),
			fluxData:     map[string]string{"Corefile": text},
		},
	); checkErr != nil {
		return checkErr
	}
	if checkErr := restartClusterDNS(ctx); checkErr != nil {
		return checkErr
	}
	if checkErr := waitRegistryDNS(ctx, address); checkErr != nil {
		return checkErr
	}
	return f.registryHosts(ctx, registryHost, fmt.Sprintf(
		"server = \"http://%s\"\n[host.\"http://%s:5000\"]\n  capabilities = [\"pull\", \"resolve\"]\n",
		registryHost,
		address,
	))
}

// mirrorDockerHub has every node pull Docker Hub images from the Docker Hub mirror, when one is
// set, and from Docker Hub when the mirror lacks them.
func (f *fixture) mirrorDockerHub(ctx context.Context) error {
	if f.dockerHubMirror == "" {
		return nil
	}
	return f.registryHosts(ctx, "docker.io", fmt.Sprintf(
		"[host.\"http://%s\"]\n  capabilities = [\"pull\", \"resolve\"]\n", f.dockerHubMirror,
	))
}

// registryHosts writes the containerd hosts.toml of host on every node.
func (f *fixture) registryHosts(ctx context.Context, host, config string) error {
	nodes, err := command(ctx, f.root, nil, "kind", "get", "nodes", "--name", f.name)
	if err != nil {
		return err
	}
	directory := "/etc/containerd/certs.d/" + host
	script := fmt.Sprintf("mkdir -p %[1]s && cat > %[1]s/hosts.toml", directory)
	for node := range strings.FieldsSeq(string(nodes)) {
		if _, err = command(ctx, f.root, []byte(config), "docker", "exec", "-i", node, "sh", "-c", script); err != nil {
			return err
		}
	}
	return nil
}

func (f *fixture) forwardRegistry(ctx context.Context) error {
	ports, err := f.lease.Ports(ctx, 1)
	if err != nil {
		return err
	}
	address := "127.0.0.1:" + strconv.Itoa(ports[0])
	if f.forward, err = forwardHost(ctx, address, fixtureNamespace, "service/registry", "5000"); err != nil {
		return err
	}
	f.registryURL = "http://" + address
	return waitRegistry(ctx, f.registryURL)
}

// forwardHost forwards address on the host to remotePort of target in namespace. The host address
// stays open; each connection goes through a kubectl port-forward, started again after kubectl
// loses the pod.
func forwardHost(ctx context.Context, address, namespace, target, remotePort string) (*portforward.Forward, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	forward, err := portforward.Start(ctx, listener, nil, []string{
		"-n", namespace, "port-forward", "--address=127.0.0.1", target, ":" + remotePort,
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("port-forward to %s/%s: %w", namespace, target, err), listener.Close())
	}
	return forward, nil
}

// stopForward stops forward and prints kubectl's output when kubectl restarted or a connection failed.
func stopForward(forward *portforward.Forward, name string) error {
	err := forward.Close()
	if restarts, failures, output := forward.Report(); restarts > 0 || failures > 0 {
		fmt.Printf("%s port-forward: %d restarts, %d failed connections; kubectl output:\n%s", name, restarts,
			failures, output)
	}
	return err
}

func waitRegistry(ctx context.Context, endpoint string) error {
	deadline, cancel := context.WithTimeout(ctx, registryForwardTimeout)
	defer cancel()
	client := &http.Client{Timeout: registryRequestTimeout}
	defer client.CloseIdleConnections()
	retry := time.NewTicker(registryProbeInterval)
	defer retry.Stop()
	for {
		request, err := http.NewRequestWithContext(deadline, http.MethodGet, endpoint+"/v2/", nil)
		if err != nil {
			return errRegistryReadinessEndpoint
		}
		response, requestErr := client.Do(request)
		if requestErr == nil {
			_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, fixtureResponseLimit))
			closeErr := response.Body.Close()
			ready := response.StatusCode == http.StatusOK || response.StatusCode == http.StatusUnauthorized
			if ready && readErr == nil && closeErr == nil {
				return nil
			}
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("wait for registry fixture: %w", deadline.Err())
		case <-retry.C:
		}
	}
}

func (f *fixture) registryConfiguration() ([]byte, error) {
	registryData, err := os.ReadFile(filepath.Join(f.root, "dev", fixtureRegistry, "config.json"))
	if err != nil {
		return nil, err
	}
	var registry map[string]any
	if checkErr := json.Unmarshal(registryData, &registry); checkErr != nil {
		return nil, checkErr
	}
	httpConfig, ok := registry["http"].(map[string]any)
	if !ok {
		return nil, errRegistryHTTPConfig
	}
	access, ok := httpConfig["accessControl"].(map[string]any)
	if !ok {
		return nil, errRegistryAccessConfig
	}
	repos, ok := access["repositories"].(map[string]any)
	if !ok {
		return nil, errRegistryRepositoryConfig
	}
	repos["platform/**"] = map[string]any{
		"anonymousPolicy": []string{registryReadAction},
		"defaultPolicy":   []string{registryReadAction},
		"policies": []any{
			map[string]any{
				"users":   []string{fixtureBuilder},
				"actions": []string{registryReadAction, "create", "update"},
			},
		},
	}
	httpConfig["auth"] = map[string]any{"htpasswd": map[string]string{"path": "/config/htpasswd"}}
	httpConfig["compat"] = []string{"docker2s2"}
	return json.Marshal(registry)
}
