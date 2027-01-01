// Package platform brings up the Loco install an end-to-end test package runs against: a kind
// cluster with the loco-worker chart, the compose services, and the API, agent and observability
// proxy as host processes. Each shard package starts one from its TestMain, and its tests share it,
// each in its own organization and workspace.
package platform

import (
	"github.com/team-loco/loco/internal/githubtest"

	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	corev1 "k8s.io/api/core/v1"

	"github.com/team-loco/loco/internal/envconfig"
	"github.com/team-loco/loco/internal/rpc"
)

// Features selects the install of a shard.
type Features struct {
	// Name names the shard's kind cluster, compose project and run directory.
	Name                string
	Builds              bool
	Observability       bool
	RegistryToken       bool
	ApplicationFallback bool
	// FakeGitHub points the API's GitHub App at a fake host the tests seed through GitHub.
	FakeGitHub bool
	// Buckets runs the shared object store and makes bucket endpoints under the app domain reachable
	// from pods and the API.
	Buckets bool
	// Volumes runs a storage driver with snapshots and copies volumes to the run's S3 store.
	Volumes bool
}

const (
	setupTimeout   = 30 * time.Minute
	defaultVersion = "e2e"
)

var runIDPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,14}[a-z0-9])?$`)

// Platform is one running install and the clients its tests use.
type Platform struct {
	Features
	*Cluster

	// Namespace is the namespace the worker chart, controller and agent use.
	Namespace string
	// BuildNamespace is the namespace build Jobs run in.
	BuildNamespace string
	// Domain is the app domain the Gateway serves.
	Domain string
	// TargetPlatform is read from the kind worker nodes, independently of the API host.
	TargetPlatform string
	// Region is the region of the run's one cluster.
	Region string

	APIURL      string
	ObsProxyURL string
	OTLPURL     string
	GatewayURL  string
	RegistryURL string
	// RegistryHost is the registry as the kind nodes and builds reach it.
	RegistryHost string
	// RegistryRealm is the token endpoint the registry sends clients to in token mode.
	RegistryRealm   string
	RegistryService string
	S3Endpoint      string
	// PublicImage runs a web server on 8080; AlternatePortImage runs it on 9090.
	// CrashingImage exits a few seconds after it starts without listening; WorkerImage never listens.
	// LateCrashingImage serves on 8080 until /dev/shm/crash exists, then exits; /dev/shm lasts as long
	// as the pod, so every restarted container exits at once. VolumeImage is PublicImage with a VOLUME at
	// VolumeImageFolder.
	PublicImage        string
	AlternatePortImage string
	CrashingImage      string
	LateCrashingImage  string
	WorkerImage        string
	VolumeImage        string
	// PostgresImage is PostgreSQL's image.
	PostgresImage string
	// AWSCLIImage is the AWS CLI's image; with Buckets only.
	AWSCLIImage string
	// PostgresImage is PostgreSQL's image; with Volumes only.
	PostgresImage string

	// User and Admin call the API as the application user and the configured system admin.
	User      *rpc.Clients
	Admin     *rpc.Clients
	UserToken string
	UserID    string
	// ClusterID and ClusterKey identify the run's enrolled cluster; JoinToken enrolled it.
	ClusterID  string
	ClusterKey string
	JoinToken  string

	// Webhook receives the events the API delivers to its install webhook.
	Webhook *WebhookReceiver
	// GitHub is the fake host the API's GitHub App calls; nil without FakeGitHub.
	GitHub *githubtest.Server

	DB *pgxpool.Pool

	binDir          string
	logDir          string
	composeProject  string
	subnet          string
	ports           ports
	values          values
	adminHome       string
	userSession     session
	processes       processes
	runCtx          context.Context
	databaseURL     string
	transitAddr     string
	buildEgress     []egressRule
	buildkitdConfig string
	agentEnv        []corev1.EnvVar
	// appsProxy tunnels the API's requests to app domain hosts to the gateway at appsProxyURL.
	appsProxy    *http.Server
	appsProxyURL string
	// appsTransport is AppsClient's transport, made on first use.
	appsTransport   func() (*http.Transport, error)
	gatewayCertMade bool
}

type ports struct {
	api, obsProxy, s3, clickhouse, gateway, apiReplica, otlpHTTP, registry, auth, gatewayTLS int
	capacity, platformOTLP                                                                   int
}

const portCount = 12

// New reads the run's configuration for a shard, claims its lease and reserves its ports, the
// same ones for every run of the shard in this worktree. It starts nothing.
func New(features Features) *Platform {
	c := NewCluster(features.Name)
	if err := c.claim(); err != nil {
		panic(fmt.Sprintf("claim the lease of run %s: %v", c.run, err))
	}
	reserved, err := c.lease.Ports(context.Background(), portCount+1)
	if err != nil {
		panic(fmt.Sprintf("reserve the ports of run %s: %v", c.run, err))
	}
	// The first lease port belongs to kind's API server.
	reserved = reserved[1:]
	p := &Platform{
		Features:       features,
		Cluster:        c,
		binDir:         filepath.Join(c.dir, "bin"),
		logDir:         filepath.Join(c.dir, "logs"),
		composeProject: "loco-e2e-" + c.run,
		subnet:         os.Getenv("LOCO_TEST_SUBNET"),
		adminHome:      filepath.Join(c.dir, "admin-home"),
		ports: ports{
			api:          reserved[0],
			obsProxy:     reserved[1],
			s3:           reserved[2],
			clickhouse:   reserved[3],
			gateway:      reserved[4],
			apiReplica:   reserved[5],
			otlpHTTP:     reserved[6],
			registry:     reserved[7],
			auth:         reserved[8],
			gatewayTLS:   reserved[9],
			capacity:     reserved[10],
			platformOTLP: reserved[11],
		},
	}
	c.portMappings = map[int]int{gatewayHTTPNodePort: p.ports.gateway, gatewayHTTPSNodePort: p.ports.gatewayTLS}
	p.values = readValues(c.root)
	p.Namespace = locoNamespace
	p.BuildNamespace = p.values.buildNamespace
	p.Domain = appDomain
	p.Region = clusterRegion
	p.appsTransport = sync.OnceValues(p.newAppsTransport)
	p.APIURL = "http://127.0.0.1:" + strconv.Itoa(p.ports.api)
	p.ObsProxyURL = "http://127.0.0.1:" + strconv.Itoa(p.ports.obsProxy)
	p.OTLPURL = "http://127.0.0.1:" + strconv.Itoa(p.ports.otlpHTTP)
	p.GatewayURL = "http://127.0.0.1:" + strconv.Itoa(p.ports.gateway)
	p.RegistryURL = "http://127.0.0.1:" + strconv.Itoa(p.ports.registry)
	p.RegistryHost = p.registryAlias() + ":5000"
	p.RegistryService = p.registryAlias()
	p.RegistryRealm = "http://" + p.realmContainer() + ":" + strconv.Itoa(p.ports.api) + "/registry/token"
	p.S3Endpoint = "http://" + p.s3Alias() + ":" + strconv.Itoa(p.ports.s3)
	p.env = p.commandEnv()
	return p
}

// Run brings the platform up, runs the package's tests, checks the agent log of the whole run
// and tears the platform down, or leaves it running with E2E_KEEP. It returns the exit code.
func (p *Platform) Run(m *testing.M) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p.runCtx = ctx
	if envconfig.Bool("E2E_TEARDOWN_ONLY", false) {
		if err := p.teardown(ctx); err != nil {
			logf("teardown: %v", err)
			return 1
		}
		return 0
	}
	code := p.runTests(ctx, m)
	p.stopProcesses()
	if p.appsProxy != nil {
		if err := p.appsProxy.Close(); err != nil {
			logf("apps proxy: %v", err)
		}
	}
	if p.DB != nil {
		p.DB.Close()
	}
	if p.keep {
		logf(
			"Leaving run %s running (cluster %s, compose project %s); rerun it with mise run e2e --keep --skip-build %[4]s "+
				"and remove it with mise run e2e:teardown %[4]s",
			p.run,
			p.cluster,
			p.composeProject,
			p.Name,
		)
		return code
	}
	if err := p.teardown(context.WithoutCancel(ctx)); err != nil {
		logf("teardown: %v", err)
		return 1
	}
	return code
}

func (p *Platform) runTests(ctx context.Context, m *testing.M) int {
	setupCtx, cancel := context.WithTimeout(ctx, setupTimeout)
	err := p.up(setupCtx)
	cancel()
	if err != nil {
		logf("setup of run %s failed: %v", p.run, err)
		p.dumpCluster(ctx)
		p.dump(context.WithoutCancel(ctx))
		return 1
	}
	logf("Platform %s ready", p.run)
	code := m.Run()
	if code != 0 {
		p.dump(context.WithoutCancel(ctx))
	}
	return code
}

func hash(s string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(s))
	return h.Sum32()
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "%s %s\n", time.Now().Format(time.TimeOnly), fmt.Sprintf(format, args...))
}

var errNotYet = errors.New("not yet")
