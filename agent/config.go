package main

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/team-loco/loco/agent/pkg/telemetrytoken"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/buildinfo"
	"github.com/team-loco/loco/internal/endpointurl"
	"github.com/team-loco/loco/internal/loglevel"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	envControlPlaneURL          = "CONTROL_PLANE_URL"
	envControlPlaneAddress      = "LOCO_CONTROL_PLANE_ADDRESS"
	envJoinTokenFile            = "LOCO_JOIN_TOKEN_FILE"  //nolint:gosec
	envJoinToken                = "LOCO_JOIN_TOKEN"       //nolint:gosec
	envKeySecret                = "LOCO_AGENT_KEY_SECRET" //nolint:gosec
	envAssertionLifetime        = "LOCO_ASSERTION_LIFETIME"
	envKubeconfig               = "KUBECONFIG"
	envWorkspaceNamespacePrefix = "LOCO_WORKSPACE_NAMESPACE_PREFIX"
	envNamespace                = "LOCO_NAMESPACE"
	envControllerDeployment     = "LOCO_CONTROLLER_DEPLOYMENT"
	envBuildNamespace           = "LOCO_BUILD_NAMESPACE"
	envClusterRole              = "LOCO_CLUSTER_ROLE"
	envInventoryInterval        = "LOCO_INVENTORY_INTERVAL"
	envBuildRetention           = "LOCO_BUILD_RETENTION"
	envBuildCollectInterval     = "LOCO_BUILD_COLLECT_INTERVAL"
	envClusterQueryTimeout      = "LOCO_CLUSTER_QUERY_TIMEOUT"
	envReconcileWorkers         = "LOCO_RECONCILE_WORKERS"
	envReconcileRetryBaseDelay  = "LOCO_RECONCILE_RETRY_BASE_DELAY"
	envReconcileRetryMaxDelay   = "LOCO_RECONCILE_RETRY_MAX_DELAY"
	envSyncOutboundBuffer       = "LOCO_SYNC_OUTBOUND_BUFFER"
	envBuildQueueSize           = "LOCO_BUILD_QUEUE_SIZE"
	envBuildCreateRetryDelay    = "LOCO_BUILD_CREATE_RETRY_DELAY"
	envBuildCreateRetryAttempts = "LOCO_BUILD_CREATE_RETRY_ATTEMPTS"
	envReconnectBaseDelay       = "LOCO_RECONNECT_BASE_DELAY"
	envReconnectMaxDelay        = "LOCO_RECONNECT_MAX_DELAY"
	envHealthyStreamDuration    = "LOCO_HEALTHY_STREAM_DURATION"
	envReleaseVersion           = "LOCO_RELEASE_VERSION"
	envLogLevel                 = "LOG_LEVEL"
	envGateway                  = "LOCO_GATEWAY"
	envCertificates             = "LOCO_CERTIFICATES"
	envAppDomains               = "LOCO_APP_DOMAINS"
	envRegion                   = "LOCO_REGION"
	envObjectStore              = "LOCO_OBJECT_STORE"
	envObjectStoreHostname      = "LOCO_OBJECT_STORE_HOSTNAME"
	envVolumeStorageClass       = "LOCO_VOLUME_STORAGE_CLASS"
	envVolumeReservePercent     = "LOCO_VOLUME_RESERVE_PERCENT"
	envVolumeBackups            = "LOCO_VOLUME_BACKUPS"
	listSeparator               = ","
	envIngestTokenSecret        = "LOCO_INGEST_TOKEN_SECRET"     //nolint:gosec
	envIngestTokenSecretKey     = "LOCO_INGEST_TOKEN_SECRET_KEY" //nolint:gosec
	envIngestTokenNamespaces    = "LOCO_INGEST_TOKEN_NAMESPACES" //nolint:gosec
	envRegistryAuth             = "LOCO_REGISTRY_AUTH"
	envRegistryCheckInterval    = "LOCO_REGISTRY_CREDENTIAL_CHECK_INTERVAL"
	envCapacityMetricsAddress   = "LOCO_CAPACITY_METRICS_ADDRESS"
	envProbeAddress             = "LOCO_PROBE_ADDRESS"
	envOTLPEndpoint             = "OTEL_EXPORTER_OTLP_ENDPOINT"
	envOTLPMetricsEndpoint      = "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"
)

// maxReservePercent leaves a storage pool some room for volumes.
const maxReservePercent = 90

var (
	errMissingEnv      = errors.New("is required")
	errInvalidDuration = errors.New("must be a positive duration")
	errInvalidInteger  = errors.New("must be a positive integer")
	errInvalidPercent  = errors.New("must be a whole number from 0 to 90")
	errInvalidAuth     = errors.New("must be static or token")
	errInvalidRole     = errors.New("must be apps, builds or all")
	errInvalidAddress  = errors.New(
		"must be a DNS name or IPv4 address and a port, such as gateway.loco-system.svc:443",
	)
	errAddressCleartext = errors.New("needs an https:// " + envControlPlaneURL)
)

var version string

// clusterRoles keys are the loco-worker chart's cluster.role values.
var clusterRoles = map[string]clusterv1.ClusterRole{
	"apps":   clusterv1.ClusterRole_CLUSTER_ROLE_APPS,
	"builds": clusterv1.ClusterRole_CLUSTER_ROLE_BUILDS,
	"all":    clusterv1.ClusterRole_CLUSTER_ROLE_ALL,
}

type Config struct {
	LogLevel        slog.Level
	ControlPlaneURL string
	// ControlPlaneAddress is the host:port the agent connects to for ControlPlaneURL, empty for the URL's own.
	ControlPlaneAddress      string
	JoinToken                string
	JoinTokenFile            string
	KeySecret                string
	AssertionLifetime        time.Duration
	AgentVersion             string
	Kubeconfig               string
	Namespace                string
	WorkspaceNamespacePrefix string
	ControllerDeployment     string
	BuildNamespace           string
	Role                     clusterv1.ClusterRole
	InventoryInterval        time.Duration
	BuildRetention           time.Duration
	BuildCollectInterval     time.Duration
	ClusterQueryTimeout      time.Duration
	ReconcileWorkers         int
	ReconcileRetryBaseDelay  time.Duration
	ReconcileRetryMaxDelay   time.Duration
	SyncOutboundBuffer       int
	BuildQueueSize           int
	BuildCreateRetryDelay    time.Duration
	BuildCreateRetryAttempts int
	ReconnectBaseDelay       time.Duration
	ReconnectMaxDelay        time.Duration
	HealthyStreamDuration    time.Duration
	Gateway                  string
	Certificates             []string
	AppDomains               []string
	Region                   string
	IngestTokenSecret        telemetrytoken.Secret
	RegistryAuth             string
	RegistryCheckInterval    time.Duration
	// CapacityMetricsAddress serves pod reservations for the cluster collector; empty disables it.
	CapacityMetricsAddress string
	// ProbeAddress serves the readiness probe.
	ProbeAddress string
	// Metrics exports the agent's own metrics over OTLP.
	Metrics bool
	// ObjectStore reports that the cluster runs the shared pool that holds buckets.
	ObjectStore bool
	// ObjectStoreHostname is the one hostname that serves its buckets, empty for the names under each app domain.
	ObjectStoreHostname string
	// VolumeStorageClass is the storage class volumes get their disks from, empty for a cluster without volumes.
	VolumeStorageClass string
	// VolumeReservePercent is the share of each storage pool that volumes are never promised.
	VolumeReservePercent int64
	// VolumeBackups is whether the cluster copies its volumes to backup storage.
	VolumeBackups bool
}

func (c *Config) RunsBuilds() bool {
	return c.Role == clusterv1.ClusterRole_CLUSTER_ROLE_BUILDS || c.Role == clusterv1.ClusterRole_CLUSTER_ROLE_ALL
}

func (c *Config) RegistryTokenMode() bool {
	return c.RegistryAuth == locoControllerV1.RegistryAuthToken
}

func isHostPort(address string) bool {
	host, rawPort, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	port, err := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || port == 0 {
		return false
	}
	return len(validation.IsDNS1123Subdomain(host)) == 0
}

func newAgentConfig() *Config {
	agentVersion := buildinfo.Version(version)
	cfg, err := parseAgentConfig(os.Getenv, agentVersion)
	if err != nil {
		panic(err)
	}
	return cfg
}

func parseAgentConfig(getenv func(string) string, agentVersion string) (*Config, error) {
	cfg := &Config{
		AgentVersion:  cmp.Or(getenv(envReleaseVersion), agentVersion),
		Kubeconfig:    getenv(envKubeconfig),
		JoinToken:     getenv(envJoinToken),
		JoinTokenFile: getenv(envJoinTokenFile),

		CapacityMetricsAddress: getenv(envCapacityMetricsAddress),
		Metrics:                getenv(envOTLPEndpoint) != "" || getenv(envOTLPMetricsEndpoint) != "",
	}
	if cfg.JoinToken != "" && cfg.JoinTokenFile != "" {
		return nil, errors.New("LOCO_JOIN_TOKEN and LOCO_JOIN_TOKEN_FILE are mutually exclusive")
	}
	required := map[string]*string{
		envControlPlaneURL:          &cfg.ControlPlaneURL,
		envKeySecret:                &cfg.KeySecret,
		envWorkspaceNamespacePrefix: &cfg.WorkspaceNamespacePrefix,
		envNamespace:                &cfg.Namespace,
		envControllerDeployment:     &cfg.ControllerDeployment,
		envBuildNamespace:           &cfg.BuildNamespace,
		envGateway:                  &cfg.Gateway,
		envRegion:                   &cfg.Region,
		envProbeAddress:             &cfg.ProbeAddress,
	}
	for name, field := range required {
		value, err := requireEnv(getenv, name)
		if err != nil {
			return nil, err
		}
		*field = value
	}
	if _, err := endpointurl.Parse(cfg.ControlPlaneURL); err != nil {
		return nil, fmt.Errorf("%s: %w", envControlPlaneURL, err)
	}
	if cfg.ControlPlaneAddress = getenv(envControlPlaneAddress); cfg.ControlPlaneAddress != "" {
		if isCleartext(cfg.ControlPlaneURL) {
			return nil, fmt.Errorf("%s %w", envControlPlaneAddress, errAddressCleartext)
		}
		if !isHostPort(cfg.ControlPlaneAddress) {
			return nil, fmt.Errorf("%s %q %w", envControlPlaneAddress, cfg.ControlPlaneAddress, errInvalidAddress)
		}
	}
	appDomains, err := requireEnv(getenv, envAppDomains)
	if err != nil {
		return nil, err
	}
	cfg.AppDomains = strings.Split(appDomains, listSeparator)
	if cfg.ObjectStore, err = requireBool(getenv, envObjectStore); err != nil {
		return nil, err
	}
	cfg.ObjectStoreHostname = getenv(envObjectStoreHostname)
	if err = parseVolumeStorage(getenv, cfg); err != nil {
		return nil, err
	}
	if certificates := getenv(envCertificates); certificates != "" {
		cfg.Certificates = strings.Split(certificates, listSeparator)
	}
	rawLevel, err := requireEnv(getenv, envLogLevel)
	if err != nil {
		return nil, err
	}
	level, err := loglevel.Parse(rawLevel)
	if err != nil {
		return nil, fmt.Errorf("%s %w", envLogLevel, err)
	}
	cfg.LogLevel = level
	cfg.RegistryAuth, err = requireEnv(getenv, envRegistryAuth)
	if err != nil {
		return nil, err
	}
	switch cfg.RegistryAuth {
	case locoControllerV1.RegistryAuthStatic:
	case locoControllerV1.RegistryAuthToken:
	default:
		return nil, fmt.Errorf("%s %q %w", envRegistryAuth, cfg.RegistryAuth, errInvalidAuth)
	}
	rawRole, err := requireEnv(getenv, envClusterRole)
	if err != nil {
		return nil, err
	}
	role, ok := clusterRoles[rawRole]
	if !ok {
		return nil, fmt.Errorf("%s %q %w", envClusterRole, rawRole, errInvalidRole)
	}
	cfg.Role = role

	durations := map[string]*time.Duration{
		envInventoryInterval:       &cfg.InventoryInterval,
		envBuildRetention:          &cfg.BuildRetention,
		envBuildCollectInterval:    &cfg.BuildCollectInterval,
		envClusterQueryTimeout:     &cfg.ClusterQueryTimeout,
		envReconcileRetryBaseDelay: &cfg.ReconcileRetryBaseDelay,
		envReconcileRetryMaxDelay:  &cfg.ReconcileRetryMaxDelay,
		envBuildCreateRetryDelay:   &cfg.BuildCreateRetryDelay,
		envReconnectBaseDelay:      &cfg.ReconnectBaseDelay,
		envReconnectMaxDelay:       &cfg.ReconnectMaxDelay,
		envHealthyStreamDuration:   &cfg.HealthyStreamDuration,
		envAssertionLifetime:       &cfg.AssertionLifetime,
		envRegistryCheckInterval:   &cfg.RegistryCheckInterval,
	}
	for name, field := range durations {
		raw, err := requireEnv(getenv, name)
		if err != nil {
			return nil, err
		}
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return nil, fmt.Errorf("%s %q %w", name, raw, errInvalidDuration)
		}
		*field = parsed
	}

	integers := map[string]*int{
		envReconcileWorkers:         &cfg.ReconcileWorkers,
		envSyncOutboundBuffer:       &cfg.SyncOutboundBuffer,
		envBuildQueueSize:           &cfg.BuildQueueSize,
		envBuildCreateRetryAttempts: &cfg.BuildCreateRetryAttempts,
	}
	for name, field := range integers {
		raw, err := requireEnv(getenv, name)
		if err != nil {
			return nil, err
		}
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return nil, fmt.Errorf("%s %q %w", name, raw, errInvalidInteger)
		}
		*field = parsed
	}
	ingestSecret, secretErr := parseIngestTokenSecret(getenv)
	if secretErr != nil {
		return nil, secretErr
	}
	cfg.IngestTokenSecret = ingestSecret
	return cfg, nil
}

func parseVolumeStorage(getenv func(string) string, cfg *Config) error {
	var err error
	if cfg.VolumeBackups, err = requireBool(getenv, envVolumeBackups); err != nil {
		return err
	}
	if cfg.VolumeStorageClass = getenv(envVolumeStorageClass); cfg.VolumeStorageClass == "" {
		return nil
	}
	cfg.VolumeReservePercent, err = requirePercent(getenv, envVolumeReservePercent)
	return err
}

func parseIngestTokenSecret(getenv func(string) string) (telemetrytoken.Secret, error) {
	secret := telemetrytoken.Secret{Name: getenv(envIngestTokenSecret)}
	if secret.Name == "" {
		return secret, nil
	}
	var err error
	if secret.Key, err = requireEnv(getenv, envIngestTokenSecretKey); err != nil {
		return secret, err
	}
	namespaces, err := requireEnv(getenv, envIngestTokenNamespaces)
	if err != nil {
		return secret, err
	}
	secret.Namespaces = strings.Split(namespaces, listSeparator)
	return secret, nil
}

func requireBool(getenv func(string) string, name string) (bool, error) {
	raw, err := requireEnv(getenv, name)
	if err != nil {
		return false, err
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s %q: %w", name, raw, err)
	}
	return value, nil
}

func requirePercent(getenv func(string) string, name string) (int64, error) {
	raw, err := requireEnv(getenv, name)
	if err != nil {
		return 0, err
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w: %w", name, errInvalidPercent, err)
	}
	if value < 0 || value > maxReservePercent {
		return 0, fmt.Errorf("%s %d %w", name, value, errInvalidPercent)
	}
	return value, nil
}

func requireEnv(getenv func(string) string, name string) (string, error) {
	value := getenv(name)
	if value == "" {
		return "", fmt.Errorf("%s %w", name, errMissingEnv)
	}
	return value, nil
}
