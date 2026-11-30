package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/guardrails"
	"github.com/team-loco/loco/api/pkg/registryclient"
	"github.com/team-loco/loco/api/pkg/registrytoken"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/transit"
	"github.com/team-loco/loco/api/service"
	"github.com/team-loco/loco/api/sweepers"
	"github.com/team-loco/loco/api/webhooks"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/envconfig"
	"github.com/team-loco/loco/internal/workloadplatform"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	clickHouseURLEnv     = "CLICKHOUSE_URL"
	clickHouseDBEnv      = "CLICKHOUSE_DB"
	clickHouseTimeoutEnv = "CLICKHOUSE_QUERY_TIMEOUT"
	clickHouseConnsEnv   = "CLICKHOUSE_MAX_CONNS"
	maxLimitEnv          = "LOCO_OBSERVABILITY_MAX_LIMIT"
	maxTimeRangeEnv      = "LOCO_OBSERVABILITY_MAX_TIME_RANGE"
	testClickHouseURL    = "clickhouse://loco_reader@clickhouse.loco.test:9000"
	testClickHouseDB     = "loco_obs"
)

const (
	maxReplicasEnv      = "LOCO_DEFAULT_MAX_REPLICAS"
	registryHostEnv     = "LOCO_REGISTRY_HOST"
	registryURLEnv      = "LOCO_REGISTRY_URL"
	registryUserEnv     = "LOCO_REGISTRY_USERNAME"
	registryPassEnv     = "LOCO_REGISTRY_PASSWORD"
	testRegistryHost    = "registry.loco.test"
	testRegistryUser    = "api"
	testRegistryPass    = "secret"
	retentionEnv        = "EVENTS_RETENTION"
	installHooksEnv     = "INSTALL_WEBHOOKS"
	webhookTimeoutEnv   = "WEBHOOK_TIMEOUT"
	webhookBatchEnv     = "WEBHOOK_BATCH"
	webhookRetryEnv     = "WEBHOOK_RETRY_DELAYS"
	webhookPollEnv      = "WEBHOOK_POLL_INTERVAL"
	orgLinksEnv         = "ORG_LINKS"
	authIssuersEnv      = "AUTH_ISSUERS"
	testIssuer          = "https://issuer.loco.test"
	testHookURL         = "https://hooks.loco.test/events"
	testHTTPHookURL     = "http://hooks.loco.test/events"
	testDatabaseURL     = "postgres://db.loco.test:5432/loco"
	testHookSecret      = "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	transitAddrEnv      = "LOCO_SECRETS_TRANSIT_ADDR"
	transitMountEnv     = "LOCO_SECRETS_TRANSIT_MOUNT"
	transitKeyEnv       = "LOCO_SECRETS_TRANSIT_KEY"
	transitMethodEnv    = "LOCO_SECRETS_TRANSIT_AUTH"
	transitAuthEnv      = "LOCO_SECRETS_TRANSIT_TOKEN"
	transitKubeMount    = "LOCO_SECRETS_TRANSIT_KUBERNETES_MOUNT"
	transitKubeRole     = "LOCO_SECRETS_TRANSIT_KUBERNETES_ROLE"
	transitKubeJWTFile  = "LOCO_SECRETS_TRANSIT_KUBERNETES_TOKEN_FILE"
	transitCAEnv        = "LOCO_SECRETS_TRANSIT_CA_FILE"
	transitTimeEnv      = "LOCO_SECRETS_TRANSIT_TIMEOUT"
	transitStartupEnv   = "LOCO_SECRETS_TRANSIT_STARTUP_TIMEOUT"
	transitMarginEnv    = "LOCO_SECRETS_TRANSIT_RENEW_MARGIN"
	transitRetryEnv     = "LOCO_SECRETS_TRANSIT_RENEW_RETRY"
	transitCacheEnv     = "LOCO_SECRETS_TRANSIT_CACHE_TTL"
	ingestKeyEnv        = "LOCO_INGEST_TRANSIT_KEY"
	ingestLifetimeEnv   = "LOCO_INGEST_TOKEN_LIFETIME"
	testIngestKey       = "loco-ingest"
	registryAuthEnv     = "LOCO_REGISTRY_AUTH"
	registryKeyEnv      = "LOCO_REGISTRY_TRANSIT_KEY"
	registryVersionEnv  = "LOCO_REGISTRY_TRANSIT_KEY_VERSION"
	registryServiceEnv  = "LOCO_REGISTRY_TOKEN_SERVICE"
	registryAccessEnv   = "LOCO_REGISTRY_ACCESS_TOKEN_LIFETIME"
	registryPullEnv     = "LOCO_REGISTRY_PULL_CREDENTIAL_LIFETIME"
	registrySweepEnv    = "LOCO_REGISTRY_CREDENTIAL_SWEEP_INTERVAL"
	testRegistryService = "loco-registry-service"
	testRegistryKey     = "loco-registry"
	testTransitAddr     = "https://bao.loco.test:8200"
	testTransitKey      = "loco-dek"
	testTransitAuth     = "s.transit"
	testTransitRole     = "loco-api"
	testTransitKube     = "kubernetes"
	testTransitJWT      = "/var/run/secrets/openbao/token"
)

func clearAPIConfigEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		for _, prefix := range []string{
			"LOCO_", "DATABASE_", "CLICKHOUSE_", "OTEL_", "APP_", "WEB_", "WEBHOOK_",
			"AUTH_", "INSTALL_", "MIN_CLI_", "ORG_", "INVITATION_", "EVENTS_", "AUDIT_", "LOG_", "CORS_", "PPROF_",
		} {
			if strings.HasPrefix(name, prefix) {
				t.Setenv(name, "")
				break
			}
		}
	}
	t.Setenv("DATABASE_URL", testDatabaseURL)
	t.Setenv(transitAddrEnv, testTransitAddr)
	t.Setenv(transitKeyEnv, testTransitKey)
	t.Setenv(transitMethodEnv, transit.AuthToken)
	t.Setenv(transitAuthEnv, testTransitAuth)
	t.Setenv(ingestKeyEnv, testIngestKey)
}

func TestNewAPIConfigReadsObservability(t *testing.T) {
	clearAPIConfigEnv(t)
	ac := newAPIConfig()
	wantClickHouse := ClickHouseConfig{MaxConns: defaultClickHouseMaxConns, QueryTimeout: defaultClickHouseQueryTimeout}
	if ac.ClickHouse != wantClickHouse {
		t.Errorf("default clickhouse = %+v, want %+v", ac.ClickHouse, wantClickHouse)
	}
	wantLimits := service.ObservabilityConfig{
		Limits: guardrails.Limits{
			DefaultLimit: defaultObservabilityLimit,
			MaxLimit:     defaultObservabilityMaxLimit,
			MaxTimeRange: defaultObservabilityMaxTimeRange,
			MaxBuckets:   defaultObservabilityMaxBuckets,
		},
		MaxTailDuration: defaultObservabilityMaxTail,
		RequestMetricsLimits: chClient.RequestMetricsLimits{
			MaxGroups:      defaultRequestMetricsMaxGroups,
			MaxMemoryBytes: defaultRequestMetricsMaxMemory,
			MaxRowsRead:    defaultRequestMetricsMaxRowsRead,
		},
	}
	if ac.Observability != wantLimits {
		t.Errorf("default observability = %+v, want %+v", ac.Observability, wantLimits)
	}

	for name, value := range map[string]string{
		clickHouseURLEnv:                        testClickHouseURL,
		clickHouseDBEnv:                         testClickHouseDB,
		clickHouseConnsEnv:                      "3",
		clickHouseTimeoutEnv:                    "7s",
		"LOCO_OBSERVABILITY_DEFAULT_LIMIT":      "10",
		maxLimitEnv:                             "20",
		maxTimeRangeEnv:                         "48h",
		"LOCO_OBSERVABILITY_MAX_TAIL_DURATION":  "5m",
		"LOCO_OBSERVABILITY_MAX_BUCKETS":        "30",
		"LOCO_REQUEST_METRICS_MAX_GROUPS":       "200",
		"LOCO_REQUEST_METRICS_MAX_MEMORY_BYTES": "67108864",
		"LOCO_REQUEST_METRICS_MAX_ROWS_READ":    "5000",
	} {
		t.Setenv(name, value)
	}
	ac = newAPIConfig()
	wantClickHouse = ClickHouseConfig{
		URL: testClickHouseURL, Database: testClickHouseDB, MaxConns: 3, QueryTimeout: 7 * time.Second,
	}
	if ac.ClickHouse != wantClickHouse {
		t.Errorf("clickhouse = %+v, want %+v", ac.ClickHouse, wantClickHouse)
	}
	wantLimits = service.ObservabilityConfig{
		Limits: guardrails.Limits{
			DefaultLimit: 10,
			MaxLimit:     20,
			MaxTimeRange: 48 * time.Hour,
			MaxBuckets:   30,
		},
		MaxTailDuration: 5 * time.Minute,
		RequestMetricsLimits: chClient.RequestMetricsLimits{
			MaxGroups:      200,
			MaxMemoryBytes: 67108864,
			MaxRowsRead:    5000,
		},
	}
	if ac.Observability != wantLimits {
		t.Errorf("observability = %+v, want %+v", ac.Observability, wantLimits)
	}
}

func TestNewAPIConfigReadsSystemRoles(t *testing.T) {
	clearAPIConfigEnv(t)
	if ac := newAPIConfig(); len(ac.SystemRoles.Admins)+len(ac.SystemRoles.Readers) != 0 {
		t.Fatalf("system roles = %v without %s or %s", ac.SystemRoles, systemAdminsEnv, systemReadersEnv)
	}
	t.Setenv(systemAdminsEnv, "Ada@Example.test, grace@example.test,ada@example.test")
	t.Setenv(systemReadersEnv, "Linus@example.test")
	ac := newAPIConfig()
	if want := []string{"ada@example.test", "grace@example.test"}; !slices.Equal(ac.SystemRoles.Admins, want) {
		t.Fatalf("system admins = %v, want %v", ac.SystemRoles.Admins, want)
	}
	if want := []string{"linus@example.test"}; !slices.Equal(ac.SystemRoles.Readers, want) {
		t.Fatalf("system readers = %v, want %v", ac.SystemRoles.Readers, want)
	}
}

func TestNewAPIConfigReadsCountLimits(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(limits.WorkspacesPerOrg.Env, "250")
	t.Setenv(limits.SecretsPerEnvironment.Env, "8")
	counts := newAPIConfig().CountLimits
	if got := limits.WorkspacesPerOrg.Value(counts); got != 250 {
		t.Errorf("workspaces per org = %d, want 250", got)
	}
	if got := limits.SecretsPerEnvironment.Value(counts); got != 8 {
		t.Errorf("secrets per resource = %d, want 8", got)
	}
	if got, want := limits.DeploymentHistory.Value(
		counts,
	), limits.DeploymentHistory.Value(
		limits.Defaults(),
	); got != want {
		t.Errorf("deployment history = %d, want the default %d", got, want)
	}
	for _, limit := range limits.All {
		t.Run(limit.Env, func(t *testing.T) {
			t.Setenv(limit.Env, "0")
			err := panicValue(t, func() { newAPIConfig() })
			if !errors.Is(err, envconfig.ErrNotPositive) {
				t.Errorf("panic = %v, want %v", err, envconfig.ErrNotPositive)
			}
		})
	}
}

func TestNewAPIConfigReadsSecretLimits(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv("LOCO_SECRETS_MAX_VALUE_BYTES", "1024")
	t.Setenv("LOCO_SECRETS_MAX_PLACEMENT_BYTES", "4096")
	t.Setenv("LOCO_SECRETS_LOCK_TIMEOUT", "250ms")
	secretLimits := newAPIConfig().SecretLimits
	want := service.SecretConfig{
		MaxValueBytes:     1024,
		MaxPlacementBytes: 4096,
		LockTimeout:       250 * time.Millisecond,
	}
	if secretLimits != want {
		t.Errorf("secret limits = %+v, want %+v", secretLimits, want)
	}
	for _, name := range []string{
		"LOCO_SECRETS_MAX_PLACEMENT_BYTES",
		"LOCO_SECRETS_LOCK_TIMEOUT",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "0")
			err := panicValue(t, func() { newAPIConfig() })
			if !errors.Is(err, envconfig.ErrNotPositive) {
				t.Errorf("panic = %v, want %v", err, envconfig.ErrNotPositive)
			}
		})
	}
}

func TestNewAPIConfigReadsEventsRetention(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(retentionEnv, "168h")
	ac := newAPIConfig()
	if ac.EventsRetention != 168*time.Hour {
		t.Errorf("events retention = %v, want 168h", ac.EventsRetention)
	}
}

func TestNewAPIConfigDefaultsAuditRetentionToAYear(t *testing.T) {
	clearAPIConfigEnv(t)
	if got := newAPIConfig().AuditRetention; got != 365*24*time.Hour {
		t.Errorf("audit retention = %v, want 8760h", got)
	}
}

func TestNewAPIConfigRefusesAuditRetentionShorterThanEventsRetention(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(retentionEnv, "720h")
	t.Setenv("AUDIT_RETENTION", "168h")
	defer func() {
		if got, ok := recover().(error); !ok || !errors.Is(got, errAuditRetention) {
			t.Fatalf("panic = %v, want %v", got, errAuditRetention)
		}
	}()
	newAPIConfig()
	t.Fatal("newAPIConfig accepted audit retention shorter than events retention")
}

func TestNewAPIConfigAcceptsAuditRetentionEqualToEventsRetention(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(retentionEnv, "720h")
	t.Setenv("AUDIT_RETENTION", "720h")
	if got := newAPIConfig().AuditRetention; got != 720*time.Hour {
		t.Errorf("audit retention = %v, want 720h", got)
	}
}

func TestNewAPIConfigCapsDefaultDatabaseMinConnsAtMax(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv("DATABASE_MAX_CONNS", "4")
	if got := newAPIConfig().Database.MinConns; got != 4 {
		t.Errorf("database min conns = %d, want 4", got)
	}
}

func TestNewAPIConfigPanicsWithoutDatabaseURL(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv("DATABASE_URL", "")
	if err := panicValue(t, func() { newAPIConfig() }); !errors.Is(err, errDatabaseURLMissing) {
		t.Fatalf("panic = %v, want %v", err, errDatabaseURLMissing)
	}
}

func TestNewAPIConfigReadsWebhookDelivery(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(webhookTimeoutEnv, "3s")
	t.Setenv(webhookBatchEnv, "7")
	t.Setenv(webhookRetryEnv, "1s, 1m")
	t.Setenv(webhookPollEnv, "500ms")
	got := newAPIConfig().Webhooks
	want := webhooks.Config{
		RequestTimeout: 3 * time.Second,
		ClaimBatch:     7,
		RetryDelays:    []time.Duration{time.Second, time.Minute},
		PollInterval:   500 * time.Millisecond,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("webhooks = %+v, want %+v", got, want)
	}
}

func TestNewAPIConfigReadsInstallWebhooks(t *testing.T) {
	clearAPIConfigEnv(t)
	hooks := `[{"url":"` + testHookURL + `","secret":"` + testHookSecret + `","eventTypes":["deployment.ready"]}]`
	t.Setenv(installHooksEnv, hooks)
	ac := newAPIConfig()
	if len(ac.InstallWebhooks) != 1 {
		t.Fatalf("install webhooks = %+v, want one", ac.InstallWebhooks)
	}
	hook := ac.InstallWebhooks[0]
	wantTypes := []string{"deployment.ready"}
	if hook.URL != testHookURL || hook.Secret != testHookSecret || !slices.Equal(hook.EventTypes, wantTypes) {
		t.Errorf("install webhook = %+v", hook)
	}
}

func TestNewAPIConfigReadsOrgLinks(t *testing.T) {
	clearAPIConfigEnv(t)
	if ac := newAPIConfig(); len(ac.OrgLinks) != 0 {
		t.Fatalf("org links = %+v without %s", ac.OrgLinks, orgLinksEnv)
	}
	t.Setenv(orgLinksEnv, `[{"label":"Support","url":"https://support.loco.test/orgs/{orgId}"}]`)
	ac := newAPIConfig()
	want := []service.OrgLink{{Label: "Support", URL: "https://support.loco.test/orgs/{orgId}"}}
	if !slices.Equal(ac.OrgLinks, want) {
		t.Errorf("org links = %+v, want %+v", ac.OrgLinks, want)
	}
}

func TestNewAPIConfigReadsClosedSignup(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv("AUTH_SIGNUP_MODE", "closed")
	ac := newAPIConfig()
	if !ac.SignupPolicy.Closed {
		t.Errorf("signup policy = %+v", ac.SignupPolicy)
	}
}

func TestNewAPIConfigReadsDeploymentMode(t *testing.T) {
	tests := []struct {
		raw  string
		want configv1.DeploymentMode
	}{
		{"", configv1.DeploymentMode_DEPLOYMENT_MODE_SELF_HOSTED},
		{"self-hosted", configv1.DeploymentMode_DEPLOYMENT_MODE_SELF_HOSTED},
		{"dedicated", configv1.DeploymentMode_DEPLOYMENT_MODE_DEDICATED},
		{"multi-tenant", configv1.DeploymentMode_DEPLOYMENT_MODE_MULTI_TENANT},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			clearAPIConfigEnv(t)
			t.Setenv("LOCO_DEPLOYMENT_MODE", tt.raw)
			if got := newAPIConfig().DeploymentMode; got != tt.want {
				t.Errorf("deployment mode = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNewAPIConfigReadsRegistryCleanup(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(registryHostEnv, testRegistryHost)
	t.Setenv("LOCO_REGISTRY_PREFIX", "builds")
	t.Setenv(registryUserEnv, testRegistryUser)
	t.Setenv(registryPassEnv, testRegistryPass)
	t.Setenv("LOCO_IMAGE_RETENTION", "2")
	t.Setenv("LOCO_IMAGE_SWEEP_INTERVAL", "30s")
	t.Setenv("LOCO_IMAGE_SWEEP_BUILD_BATCH", "10")
	t.Setenv("LOCO_IMAGE_SWEEP_REPOSITORY_BATCH", "20")
	t.Setenv("LOCO_IMAGE_SWEEP_TAG_BATCH", "30")
	t.Setenv("LOCO_IMAGE_SWEEP_TAG_MIN_AGE", "2h")
	ac := newAPIConfig()
	wantRegistry := registryclient.Config{
		URL:      "https://" + testRegistryHost,
		Username: testRegistryUser,
		Password: testRegistryPass,
		Timeout:  defaultRegistryTimeout,
	}
	if !reflect.DeepEqual(ac.Registry, wantRegistry) {
		t.Errorf("registry = %+v, want %+v", ac.Registry, wantRegistry)
	}
	wantSweep := sweepers.ImageSweepConfig{
		RegistryHost:    testRegistryHost,
		RegistryPrefix:  "builds",
		Retention:       2,
		Interval:        30 * time.Second,
		BuildBatch:      10,
		RepositoryBatch: 20,
		TagBatch:        30,
		TagMinAge:       2 * time.Hour,
	}
	if ac.ImageSweep != wantSweep {
		t.Errorf("image sweep = %+v, want %+v", ac.ImageSweep, wantSweep)
	}

	t.Setenv(registryURLEnv, "http://localhost:5001")
	t.Setenv("LOCO_REGISTRY_TIMEOUT", "5s")
	ac = newAPIConfig()
	if ac.Registry.URL != "http://localhost:5001" || ac.Registry.Timeout != 5*time.Second {
		t.Errorf("registry = %+v, want the overridden url and timeout", ac.Registry)
	}
}

func TestImageRetentionZeroDisablesCleanup(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(registryHostEnv, testRegistryHost)
	t.Setenv(registryUserEnv, testRegistryUser)
	t.Setenv(registryPassEnv, testRegistryPass)
	t.Setenv("LOCO_IMAGE_RETENTION", "0")
	ac := newAPIConfig()
	if ac.ImageSweep.Retention != imageRetentionDisabled {
		t.Fatalf("retention = %d, want %d", ac.ImageSweep.Retention, imageRetentionDisabled)
	}
	disabled, err := newImageRegistry(ac.Registry, ac.ImageSweep.Retention)
	if err != nil {
		t.Fatalf("new image registry: %v", err)
	}
	if disabled != nil {
		t.Fatal("retention 0 created a registry client, so the image sweeper would start")
	}

	t.Setenv("LOCO_IMAGE_RETENTION", "1")
	ac = newAPIConfig()
	enabled, err := newImageRegistry(ac.Registry, ac.ImageSweep.Retention)
	if err != nil {
		t.Fatalf("new image registry: %v", err)
	}
	if enabled == nil {
		t.Fatal("retention 1 with credentials created no registry client")
	}
}

func TestTokenModeImageRegistryNeedsNoCredentials(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(registryAuthEnv, locoControllerV1.RegistryAuthToken)
	t.Setenv(registryHostEnv, testRegistryHost)
	t.Setenv(registryKeyEnv, testRegistryKey)
	t.Setenv(registryVersionEnv, "1")
	t.Setenv(registryServiceEnv, testRegistryService)
	ac := newAPIConfig()
	without, err := newImageRegistry(ac.Registry, ac.ImageSweep.Retention)
	if err != nil {
		t.Fatalf("new image registry: %v", err)
	}
	if without != nil {
		t.Fatal("a registry without credentials or a token source created a registry client")
	}
	tokenConfig := ac.Registry
	tokenConfig.TokenSource = func(context.Context, []registrytoken.Access) (string, error) {
		return "", nil
	}
	registry, err := newImageRegistry(tokenConfig, ac.ImageSweep.Retention)
	if err != nil {
		t.Fatalf("new image registry: %v", err)
	}
	if registry == nil {
		t.Fatal("token mode without a registry username created no registry client")
	}
}

func TestNewAPIConfigReadsServiceDefaults(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv("LOCO_DEFAULT_CPU_TARGET", "65")
	t.Setenv("LOCO_DEFAULT_CPU", "250m")
	t.Setenv("LOCO_DEFAULT_MEMORY", "512Mi")
	t.Setenv("LOCO_DEFAULT_MIN_REPLICAS", "2")
	t.Setenv(maxReplicasEnv, "4")
	t.Setenv("LOCO_DEFAULT_PATH_PREFIX", "/app")
	t.Setenv("LOCO_DEFAULT_IDLE_TIMEOUT", "120")
	t.Setenv("LOCO_DEFAULT_HEALTH_PATH", "/healthz")
	t.Setenv("LOCO_DEFAULT_HEALTH_INTERVAL", "10")
	t.Setenv("LOCO_DEFAULT_HEALTH_TIMEOUT", "2")
	t.Setenv("LOCO_DEFAULT_HEALTH_FAIL_THRESHOLD", "5")
	t.Setenv("LOCO_DEFAULT_HEALTH_STARTUP_GRACE_PERIOD", "15")
	t.Setenv("LOCO_APPLY_ATTEMPTS", "4")
	t.Setenv("LOCO_APPLY_RETRY_DELAY", "60")
	t.Setenv("LOCO_DEFAULT_MAX_RESTARTS", "3")
	t.Setenv("LOCO_DEFAULT_DEPLOY_TIMEOUT", "120")
	ac := newAPIConfig()
	want := servicedefaults.Defaults{
		TargetPlatform:           workloadplatform.AMD64,
		CPU:                      "250m",
		CPUTarget:                65,
		Memory:                   "512Mi",
		MinReplicas:              2,
		MaxReplicas:              4,
		PathPrefix:               "/app",
		IdleTimeout:              120,
		HealthPath:               "/healthz",
		HealthInterval:           10,
		HealthTimeout:            2,
		HealthFailThreshold:      5,
		HealthStartupGracePeriod: 15,
		MaxRestarts:              3,
		DeployTimeout:            120,
	}
	if ac.ServiceDefaults != want {
		t.Errorf("service defaults = %+v, want %+v", ac.ServiceDefaults, want)
	}
	if ac.Agent.ApplyAttempts != 4 || ac.Agent.ApplyRetryDelay != 60 {
		t.Errorf(
			"agent apply retry = %d attempts, %ds apart; want 4, 60s",
			ac.Agent.ApplyAttempts,
			ac.Agent.ApplyRetryDelay,
		)
	}
}

func TestNewAPIConfigPanicsOnInvalidConfig(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want error
	}{
		{"unknown deployment mode", map[string]string{"LOCO_DEPLOYMENT_MODE": "saas"}, errInvalidDeploymentMode},
		{"non-numeric source max bytes", map[string]string{"LOCO_SOURCE_MAX_BYTES": "lots"}, errInvalidSourceBytes},
		{"zero source max bytes", map[string]string{"LOCO_SOURCE_MAX_BYTES": "0"}, errInvalidSourceBytes},
		{
			"non-boolean force path style",
			map[string]string{"LOCO_SOURCE_BUCKET_FORCE_PATH_STYLE": "sometimes"},
			envconfig.ErrInvalidBool,
		},
		{
			"non-boolean webhook private networks",
			map[string]string{"WEBHOOK_ALLOW_PRIVATE_NETWORKS": "sometimes"},
			envconfig.ErrInvalidBool,
		},
		{"invalid default cpu", map[string]string{"LOCO_DEFAULT_CPU": "lots"}, errInvalidServiceDefault},
		{"invalid default memory", map[string]string{"LOCO_DEFAULT_MEMORY": "-1Gi"}, errInvalidServiceDefault},
		{"zero default replicas", map[string]string{"LOCO_DEFAULT_MIN_REPLICAS": "0"}, errInvalidServiceDefault},
		{"non-numeric default replicas", map[string]string{maxReplicasEnv: "many"}, envconfig.ErrInvalidInt32},
		{
			"default max below min",
			map[string]string{"LOCO_DEFAULT_MIN_REPLICAS": "3", maxReplicasEnv: "2"},
			errInvalidServiceDefault,
		},
		{
			"relative default path prefix",
			map[string]string{"LOCO_DEFAULT_PATH_PREFIX": "app"},
			errInvalidServiceDefault,
		},
		{"zero default idle timeout", map[string]string{"LOCO_DEFAULT_IDLE_TIMEOUT": "0"}, errInvalidServiceDefault},
		{
			"default cpu below the controller minimum",
			map[string]string{"LOCO_DEFAULT_CPU": "50m"},
			errInvalidServiceDefault,
		},
		{
			"default memory above the controller maximum",
			map[string]string{"LOCO_DEFAULT_MEMORY": "8Gi"},
			errInvalidServiceDefault,
		},
		{
			"default max replicas above the controller maximum",
			map[string]string{maxReplicasEnv: "12"},
			errInvalidServiceDefault,
		},
		{"negative image retention", map[string]string{"LOCO_IMAGE_RETENTION": "-1"}, errNegative},
		{"non-numeric image retention", map[string]string{"LOCO_IMAGE_RETENTION": "all"}, envconfig.ErrInvalidInt32},
		{
			"non-duration sweep interval",
			map[string]string{"LOCO_IMAGE_SWEEP_INTERVAL": "10"},
			envconfig.ErrInvalidDuration,
		},
		{"negative sweep interval", map[string]string{"LOCO_IMAGE_SWEEP_INTERVAL": "-1m"}, envconfig.ErrNotPositive},
		{"zero build batch", map[string]string{"LOCO_IMAGE_SWEEP_BUILD_BATCH": "0"}, envconfig.ErrNotPositive},
		{
			"zero repository batch",
			map[string]string{"LOCO_IMAGE_SWEEP_REPOSITORY_BATCH": "0"},
			envconfig.ErrNotPositive,
		},
		{"zero tag batch", map[string]string{"LOCO_IMAGE_SWEEP_TAG_BATCH": "0"}, envconfig.ErrNotPositive},
		{"zero tag min age", map[string]string{"LOCO_IMAGE_SWEEP_TAG_MIN_AGE": "0s"}, envconfig.ErrNotPositive},
		{
			"non-duration source sweep interval",
			map[string]string{"LOCO_SOURCE_SWEEP_INTERVAL": "5"},
			envconfig.ErrInvalidDuration,
		},
		{"zero upload grace", map[string]string{"LOCO_SOURCE_SWEEP_UPLOAD_GRACE": "0s"}, envconfig.ErrNotPositive},
		{
			"negative orphan min age",
			map[string]string{"LOCO_SOURCE_SWEEP_ORPHAN_MIN_AGE": "-1h"},
			envconfig.ErrNotPositive,
		},
		{"zero source build batch", map[string]string{"LOCO_SOURCE_SWEEP_BUILD_BATCH": "0"}, envconfig.ErrNotPositive},
		{
			"zero orphan page size",
			map[string]string{"LOCO_SOURCE_SWEEP_ORPHAN_PAGE_SIZE": "0"},
			envconfig.ErrNotPositive,
		},
		{
			"non-numeric orphan max pages",
			map[string]string{"LOCO_SOURCE_SWEEP_ORPHAN_MAX_PAGES": "x"},
			envconfig.ErrInvalidInt32,
		},
		{"zero registry timeout", map[string]string{"LOCO_REGISTRY_TIMEOUT": "0s"}, envconfig.ErrNotPositive},
		{"zero events retention", map[string]string{retentionEnv: "0s"}, envconfig.ErrNotPositive},
		{"non-duration events retention", map[string]string{retentionEnv: "90"}, envconfig.ErrInvalidDuration},
		{"zero webhook retry delay", map[string]string{webhookRetryEnv: "30s,0s"}, envconfig.ErrNotPositive},
		{
			"non-duration webhook retry delay",
			map[string]string{webhookRetryEnv: "30s,soon"},
			envconfig.ErrInvalidDuration,
		},
		{
			"database min conns above max",
			map[string]string{"DATABASE_MIN_CONNS": "10", "DATABASE_MAX_CONNS": "5"},
			errDatabasePoolSize,
		},
		{
			"clickhouse url without a database",
			map[string]string{clickHouseURLEnv: testClickHouseURL},
			errClickHouseDatabase,
		},
		{
			"clickhouse database that is not an identifier",
			map[string]string{clickHouseURLEnv: testClickHouseURL, clickHouseDBEnv: "loco-obs"},
			errClickHouseDatabase,
		},
		{
			"fractional clickhouse query timeout",
			map[string]string{clickHouseTimeoutEnv: "1500ms"},
			errClickHouseTimeout,
		},
		{"zero clickhouse conns", map[string]string{clickHouseConnsEnv: "0"}, envconfig.ErrNotPositive},
		{"zero path group limit", map[string]string{"LOCO_REQUEST_METRICS_MAX_GROUPS": "0"}, envconfig.ErrNotPositive},
		{
			"zero path memory limit",
			map[string]string{"LOCO_REQUEST_METRICS_MAX_MEMORY_BYTES": "0"},
			envconfig.ErrNotPositive,
		},
		{
			"zero path scan limit",
			map[string]string{"LOCO_REQUEST_METRICS_MAX_ROWS_READ": "0"},
			envconfig.ErrNotPositive,
		},
		{"zero observability limit", map[string]string{maxLimitEnv: "0"}, envconfig.ErrNotPositive},
		{
			"zero observability time range",
			map[string]string{maxTimeRangeEnv: "0s"},
			envconfig.ErrNotPositive,
		},
		{"malformed install webhooks", map[string]string{installHooksEnv: "{"}, errInvalidInstallWebhooks},
		{
			"install webhook without a secret",
			map[string]string{installHooksEnv: `[{"url":"` + testHookURL + `"}]`},
			errInvalidInstallWebhooks,
		},
		{
			"org link with an unknown placeholder",
			map[string]string{orgLinksEnv: `[{"label":"Support","url":"https://support.loco.test/{userId}"}]`},
			errInvalidOrgLinks,
		},
		{"system admin that is not an email", map[string]string{systemAdminsEnv: "admin"}, errInvalidSystemRoles},
		{
			"system admin with a display name",
			map[string]string{systemAdminsEnv: "Ada <ada@example.test>"},
			errInvalidSystemRoles,
		},
		{"empty system admin entry", map[string]string{systemAdminsEnv: "ada@example.test,"}, errInvalidSystemRoles},
		{"system reader that is not an email", map[string]string{systemReadersEnv: "reader"}, errInvalidSystemRoles},
		{
			"email listed as both admin and reader",
			map[string]string{systemAdminsEnv: "ada@example.test", systemReadersEnv: "Ada@example.test"},
			errInvalidSystemRoles,
		},
		{"malformed auth issuers", map[string]string{authIssuersEnv: "["}, errInvalidAuthIssuers},
		{"non-semver min cli version", map[string]string{"MIN_CLI_VERSION": "0.0.61"}, errInvalidMinCLIVersion},
		{
			"registry username without password",
			map[string]string{registryHostEnv: testRegistryHost, registryUserEnv: testRegistryUser},
			errRegistryAuthPartial,
		},
		{
			"registry password without username",
			map[string]string{registryHostEnv: testRegistryHost, registryPassEnv: testRegistryPass},
			errRegistryAuthPartial,
		},
		{
			"registry credentials without host",
			map[string]string{registryUserEnv: testRegistryUser, registryPassEnv: testRegistryPass},
			errRegistryAuthNoHost,
		},
		{
			"registry url with a path",
			map[string]string{
				registryHostEnv: testRegistryHost,
				registryUserEnv: testRegistryUser,
				registryPassEnv: testRegistryPass,
				registryURLEnv:  "https://registry.loco.test/v2",
			},
			errInvalidRegistry,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAPIConfigEnv(t)
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			err := panicValue(t, func() { newAPIConfig() })
			if !errors.Is(err, tt.want) {
				t.Errorf("panic = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestNewAPIConfigPanicsWithoutTransit(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(transitAddrEnv, "")
	t.Setenv(transitKeyEnv, "")
	t.Setenv(transitAuthEnv, "")
	t.Setenv(transitMountEnv, "kms/transit")
	err := panicValue(t, func() { newAPIConfig() })
	if !errors.Is(err, errInvalidSecretsTransit) {
		t.Errorf("panic = %v, want %v", err, errInvalidSecretsTransit)
	}
}

func TestNewAPIConfigReadsTransitProvider(t *testing.T) {
	clearAPIConfigEnv(t)
	ac := newAPIConfig()
	got := ac.Transit
	want := transit.Config{
		Address:        testTransitAddr,
		Mount:          defaultSecretsTransitMount,
		Auth:           transit.AuthToken,
		Token:          testTransitAuth,
		Timeout:        defaultSecretsTransitTimeout,
		StartupTimeout: defaultSecretsTransitStartup,
		RenewMargin:    defaultSecretsTransitMargin,
		RenewRetry:     defaultSecretsTransitRetry,
	}
	if got != want {
		t.Errorf("transit config = %+v, want %+v", got, want)
	}
	wantSecrets := secretkeys.Config{Key: testTransitKey, CacheTTL: defaultSecretsTransitDEKTTL}
	if ac.Secrets != wantSecrets {
		t.Errorf("secrets config = %+v, want %+v", ac.Secrets, wantSecrets)
	}

	t.Setenv(transitMountEnv, "kms/transit")
	t.Setenv(transitCAEnv, "/etc/loco/bao-ca.pem")
	t.Setenv(transitTimeEnv, "3s")
	t.Setenv(transitStartupEnv, "45s")
	t.Setenv(transitMarginEnv, "1m")
	t.Setenv(transitRetryEnv, "2s")
	t.Setenv(transitCacheEnv, "30s")
	ac = newAPIConfig()
	got = ac.Transit
	want.Mount = "kms/transit"
	want.CAFile = "/etc/loco/bao-ca.pem"
	want.Timeout = 3 * time.Second
	want.StartupTimeout = 45 * time.Second
	want.RenewMargin = time.Minute
	want.RenewRetry = 2 * time.Second
	wantSecrets.CacheTTL = 30 * time.Second
	if got != want {
		t.Errorf("transit config = %+v, want %+v", got, want)
	}
	if ac.Secrets != wantSecrets {
		t.Errorf("secrets config = %+v, want %+v", ac.Secrets, wantSecrets)
	}
}

func TestNewAPIConfigReadsTransitKubernetesAuth(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(transitMethodEnv, transit.AuthKubernetes)
	t.Setenv(transitAuthEnv, "")
	t.Setenv(transitKubeMount, testTransitKube)
	t.Setenv(transitKubeRole, testTransitRole)
	t.Setenv(transitKubeJWTFile, testTransitJWT)
	got := newAPIConfig().Transit
	want := transit.KubernetesConfig{Mount: testTransitKube, Role: testTransitRole, TokenFile: testTransitJWT}
	if got.Auth != transit.AuthKubernetes || got.Token != "" || got.Kubernetes != want {
		t.Errorf("transit config = %+v, want kubernetes auth with %+v", got, want)
	}
}

func TestNewAPIConfigPanicsOnPartialTransit(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want error
	}{
		{
			"transit without an address",
			map[string]string{
				transitAddrEnv: "",
			},
			transit.ErrAddress,
		},
		{
			"transit without a token",
			map[string]string{
				transitAuthEnv: "",
			},
			transit.ErrToken,
		},
		{
			"transit without an auth method",
			map[string]string{
				transitMethodEnv: "",
			},
			transit.ErrAuth,
		},
		{
			"kubernetes auth without a role",
			map[string]string{
				transitMethodEnv:   transit.AuthKubernetes,
				transitAuthEnv:     "",
				transitKubeMount:   testTransitKube,
				transitKubeJWTFile: testTransitJWT,
			},
			transit.ErrKubernetes,
		},
		{
			"kubernetes auth with a token",
			map[string]string{
				transitMethodEnv:   transit.AuthKubernetes,
				transitKubeMount:   testTransitKube,
				transitKubeRole:    testTransitRole,
				transitKubeJWTFile: testTransitJWT,
			},
			transit.ErrKubernetes,
		},
		{
			"transit without a key",
			map[string]string{
				transitKeyEnv: "",
			},
			transit.ErrKeyName,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAPIConfigEnv(t)
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			err := panicValue(t, func() { newAPIConfig() })
			if !errors.Is(err, tt.want) {
				t.Errorf("panic = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestNewAPIConfigPanicsOnPartialSourceBucket(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv("LOCO_SOURCE_BUCKET", "loco-sources")
	err := panicValue(t, func() { newAPIConfig() })
	if !strings.Contains(err.Error(), "source bucket") {
		t.Errorf("panic = %v, want a source bucket error", err)
	}
}

func TestNewAPIConfigReadsSchemaURL(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv("LOCO_SCHEMA_URL", "https://loco.test/schemas/loco.v1.json")
	ac := newAPIConfig()
	if ac.SchemaURL != "https://loco.test/schemas/loco.v1.json" {
		t.Errorf("schema url = %q, want the configured value", ac.SchemaURL)
	}
}

func TestDatabaseListenURLDefaultsAndOverride(t *testing.T) {
	t.Setenv("DATABASE_LISTEN_URL", "")
	fallback := newDatabaseListenConfig(testDatabaseURL)
	if fallback.Host != "db.loco.test" {
		t.Fatalf("default listener host = %s", fallback.Host)
	}
	const directURL = "postgres://direct.loco.test:5432/loco"
	t.Setenv("DATABASE_LISTEN_URL", directURL)
	direct := newDatabaseListenConfig(testDatabaseURL)
	if direct.Host != "direct.loco.test" {
		t.Fatalf("listener host = %s, want direct.loco.test", direct.Host)
	}
	t.Setenv("DATABASE_LISTEN_URL", "://invalid")
	if err := panicValue(t, func() { newDatabaseListenConfig(testDatabaseURL) }); err == nil {
		t.Fatal("invalid listener URL accepted")
	}
}

func TestApplyRetryAndRestartPolicyBounds(t *testing.T) {
	clearAPIConfigEnv(t)
	for _, tc := range []struct {
		env      string
		accepted []string
		rejected []string
		read     func()
	}{
		{"LOCO_APPLY_ATTEMPTS", []string{"1", "10"}, []string{"0", "11", "-1", "5m"},
			func() { newAgentConfig(servicedefaults.Defaults{}) }},
		{"LOCO_APPLY_RETRY_DELAY", []string{"1"}, []string{"0", "5m"},
			func() { newAgentConfig(servicedefaults.Defaults{}) }},
		{"LOCO_WORKSPACE_NAMESPACE_GRACE", []string{"1h", "30m"}, []string{"0", "-2h", "soon"},
			func() { newAgentConfig(servicedefaults.Defaults{}) }},
		{"LOCO_DEFAULT_MAX_RESTARTS", []string{"1", "5"}, []string{"0", "6", "-1", "5m"}, func() { newServiceDefaults() }},
		{"LOCO_DEFAULT_DEPLOY_TIMEOUT", []string{"60", "3600"}, []string{"59", "3601", "0", "10m"},
			func() { newServiceDefaults() }},
	} {
		for _, value := range tc.accepted {
			t.Setenv(tc.env, value)
			tc.read()
		}
		for _, value := range tc.rejected {
			t.Setenv(tc.env, value)
			if err := panicValue(t, tc.read); err == nil {
				t.Fatalf("%s=%s accepted", tc.env, value)
			}
		}
		t.Setenv(tc.env, "")
	}
}

func TestClusterEnrollmentDurations(t *testing.T) {
	for _, tc := range []struct {
		env      string
		fallback time.Duration
		read     func(service.AgentConfig) time.Duration
	}{
		{"LOCO_CLUSTER_JOIN_TOKEN_TTL", defaultClusterJoinTokenTTL, func(c service.AgentConfig) time.Duration {
			return c.JoinTokenTTL
		}},
		{"LOCO_AGENT_ASSERTION_MAX_LIFETIME", defaultAgentAssertionMaxLifetime, func(c service.AgentConfig) time.Duration {
			return c.AssertionMaxLifetime
		}},
	} {
		t.Setenv(tc.env, "")
		if got := tc.read(newAgentConfig(servicedefaults.Defaults{})); got != tc.fallback {
			t.Fatalf("%s default = %v, want %v", tc.env, got, tc.fallback)
		}
		t.Setenv(tc.env, "10m")
		if got := tc.read(newAgentConfig(servicedefaults.Defaults{})); got != 10*time.Minute {
			t.Fatalf("%s = %v, want 10m", tc.env, got)
		}
		t.Setenv(tc.env, "0s")
		if err := panicValue(t, func() { newAgentConfig(servicedefaults.Defaults{}) }); err == nil {
			t.Fatalf("%s accepted 0s", tc.env)
		}
		t.Setenv(tc.env, "")
	}
}

func TestDashboardIssuerRequiresWebURL(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(authIssuersEnv, `[{"issuer":"https://provider.test","audience":"loco","web":{"clientId":"loco"}}]`)
	for _, invalid := range []string{"", "/dashboard", "https://example.test/dashboard", "https://example.test/?query"} {
		t.Setenv("WEB_URL", invalid)
		if err := panicValue(t, func() { newAPIConfig() }); err == nil {
			t.Fatalf("WEB_URL %q accepted", invalid)
		}
	}
	t.Setenv("WEB_URL", "https://example.test/")
	if got := newAPIConfig().WebURL; got != "https://example.test/" {
		t.Fatalf("WEB_URL = %q", got)
	}
}

func TestNewAPIConfigReadsInvitations(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv("WEB_URL", "https://app.loco.test")
	ac := newAPIConfig()
	if ac.Invitations.TTL != defaultInvitationTTL || ac.Invitations.WebURL != "https://app.loco.test" {
		t.Fatalf("invitations = %+v", ac.Invitations)
	}
	t.Setenv("INVITATION_TTL", "24h")
	if got := newAPIConfig().Invitations.TTL; got != 24*time.Hour {
		t.Fatalf("ttl = %v", got)
	}
	t.Setenv("INVITATION_TTL", "-1h")
	if err := panicValue(t, func() { newAPIConfig() }); err == nil {
		t.Fatal("negative ttl did not panic")
	}
}

func TestIngestTokenConfiguration(t *testing.T) {
	clearAPIConfigEnv(t)
	defaults := newAPIConfig().Ingest
	if defaults.TransitKey != testIngestKey || defaults.TokenLifetime != defaultIngestTokenLifetime {
		t.Fatalf("defaults = %+v", defaults)
	}
	t.Setenv(ingestLifetimeEnv, "15m")
	if set := newIngestConfig(); set.TokenLifetime != 15*time.Minute {
		t.Fatalf("configured = %+v", set)
	}
	for env, value := range map[string]string{
		ingestKeyEnv:      "",
		ingestLifetimeEnv: "0s",
	} {
		t.Run(env+"="+value, func(t *testing.T) {
			t.Setenv(env, value)
			if err := panicValue(t, func() { newAPIConfig() }); err == nil {
				t.Fatalf("invalid %s %q accepted", env, value)
			}
		})
	}
	t.Setenv(ingestLifetimeEnv, "")
	t.Setenv(ingestKeyEnv, "transit/"+testIngestKey)
	if err := panicValue(t, func() { newIngestConfig() }); !errors.Is(err, transit.ErrKeyName) {
		t.Fatalf("key name with a slash = %v", err)
	}
}

func TestRegistryAuthDefaultsToStatic(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(registryKeyEnv, testRegistryKey)
	t.Setenv(registryHostEnv, testRegistryHost)
	t.Setenv(registryUserEnv, testRegistryUser)
	t.Setenv(registryPassEnv, testRegistryPass)
	ac := newAPIConfig()
	want := RegistryAuthConfig{Mode: locoControllerV1.RegistryAuthStatic}
	if ac.RegistryAuth != want {
		t.Fatalf("registry auth = %+v, want %+v", ac.RegistryAuth, want)
	}
	if ac.Agent.RegistryTokenMode {
		t.Fatal("static registry auth sends builds registry credentials")
	}
	if ac.Registry.Username != testRegistryUser || ac.Registry.Password != testRegistryPass {
		t.Fatalf("registry = %+v, want the static credentials", ac.Registry)
	}
}

func TestRegistryAuthTokenPinsTheTransitKeyVersion(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(registryAuthEnv, locoControllerV1.RegistryAuthToken)
	t.Setenv(registryHostEnv, testRegistryHost)
	t.Setenv(registryKeyEnv, testRegistryKey)
	t.Setenv(registryVersionEnv, "3")
	t.Setenv(registryServiceEnv, testRegistryService)
	want := RegistryAuthConfig{
		Mode:                   locoControllerV1.RegistryAuthToken,
		TransitKey:             transit.PinnedKey{Name: testRegistryKey, Version: 3},
		Service:                testRegistryService,
		AccessTokenLifetime:    5 * time.Minute,
		PullCredentialLifetime: 24 * time.Hour,
		CredentialSweep:        10 * time.Minute,
	}
	ac := newAPIConfig()
	if ac.RegistryAuth != want {
		t.Fatalf("registry auth = %+v, want %+v", ac.RegistryAuth, want)
	}
	if !ac.Agent.RegistryTokenMode {
		t.Fatal("token registry auth sends builds no registry credentials")
	}
}

func TestRegistryAuthTokenReadsTheLifetimes(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv(registryAuthEnv, locoControllerV1.RegistryAuthToken)
	t.Setenv(registryHostEnv, testRegistryHost)
	t.Setenv(registryKeyEnv, testRegistryKey)
	t.Setenv(registryVersionEnv, "1")
	t.Setenv(registryServiceEnv, testRegistryService)
	t.Setenv(registryAccessEnv, "90s")
	t.Setenv(registryPullEnv, "2m")
	t.Setenv(registrySweepEnv, "30s")
	got := newAPIConfig().RegistryAuth
	if got.AccessTokenLifetime != 90*time.Second || got.PullCredentialLifetime != 2*time.Minute {
		t.Fatalf("lifetimes = %s and %s, want 1m30s and 2m", got.AccessTokenLifetime, got.PullCredentialLifetime)
	}
	if got.CredentialSweep != 30*time.Second {
		t.Fatalf("credential sweep interval = %s, want 30s", got.CredentialSweep)
	}
}

func TestRegistryAuthPanicsOnInvalidConfiguration(t *testing.T) {
	token := map[string]string{
		registryAuthEnv:    locoControllerV1.RegistryAuthToken,
		registryHostEnv:    testRegistryHost,
		registryKeyEnv:     testRegistryKey,
		registryVersionEnv: "1",
		registryServiceEnv: testRegistryService,
	}
	tests := []struct {
		name string
		env  map[string]string
		want error
	}{
		{"unknown mode", map[string]string{registryAuthEnv: "bearer"}, errInvalidRegistryAuth},
		{"mode in capitals", map[string]string{registryAuthEnv: "Token"}, errInvalidRegistryAuth},
		{"token without a key", map[string]string{registryKeyEnv: ""}, transit.ErrKeyName},
		{
			"token with a key path",
			map[string]string{registryKeyEnv: "transit/" + testRegistryKey},
			errInvalidRegistryKey,
		},
		{"token with the ingest key", map[string]string{registryKeyEnv: testIngestKey}, errRegistryKeyShared},
		{"token with the secrets key", map[string]string{registryKeyEnv: testTransitKey}, errRegistryKeyShared},
		{"token without a version", map[string]string{registryVersionEnv: ""}, errInvalidRegistryVersion},
		{"token with version zero", map[string]string{registryVersionEnv: "0"}, errInvalidRegistryVersion},
		{"token with a negative version", map[string]string{registryVersionEnv: "-1"}, errInvalidRegistryVersion},
		{"token with a version name", map[string]string{registryVersionEnv: "v1"}, envconfig.ErrInvalidInt32},
		{"token without a service", map[string]string{registryServiceEnv: ""}, errMissingRegistryService},
		{"token without a registry host", map[string]string{registryHostEnv: ""}, errRegistryTokenNoHost},
		{
			"token with a registry url path",
			map[string]string{registryURLEnv: "https://" + testRegistryHost + "/v2"},
			registryclient.ErrURLInvalid,
		},
		{
			"token with an ftp registry url",
			map[string]string{registryURLEnv: "ftp://" + testRegistryHost},
			errInvalidRegistry,
		},
		{
			"token with a zero registry timeout",
			map[string]string{"LOCO_REGISTRY_TIMEOUT": "0s"},
			envconfig.ErrNotPositive,
		},
		{"token with a zero access lifetime", map[string]string{registryAccessEnv: "0s"}, envconfig.ErrNotPositive},
		{"token with a negative pull lifetime", map[string]string{registryPullEnv: "-1h"}, envconfig.ErrNotPositive},
		{"token with a pull lifetime in hours", map[string]string{registryPullEnv: "24"}, envconfig.ErrInvalidDuration},
		{"token with a zero sweep interval", map[string]string{registrySweepEnv: "0s"}, envconfig.ErrNotPositive},
		{
			"token with static credentials",
			map[string]string{
				registryHostEnv: testRegistryHost,
				registryUserEnv: testRegistryUser,
				registryPassEnv: testRegistryPass,
			},
			errRegistryStaticOnly,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAPIConfigEnv(t)
			for key, value := range token {
				t.Setenv(key, value)
			}
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			err := panicValue(t, func() { newAPIConfig() })
			if !errors.Is(err, tt.want) {
				t.Errorf("panic = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestImageResolveTimeoutConfiguration(t *testing.T) {
	clearAPIConfigEnv(t)
	if got := newAPIConfig().ImageResolveTimeout; got != 15*time.Second {
		t.Fatalf("default image resolve timeout = %s", got)
	}
	t.Setenv("LOCO_IMAGE_RESOLVE_TIMEOUT", "25s")
	if got := newAPIConfig().ImageResolveTimeout; got != 25*time.Second {
		t.Fatalf("configured image resolve timeout = %s", got)
	}
	t.Setenv("LOCO_IMAGE_RESOLVE_TIMEOUT", "0s")
	if err := panicValue(t, func() { newAPIConfig() }); !errors.Is(err, envconfig.ErrNotPositive) {
		t.Fatalf("panic = %v, want positive duration validation", err)
	}
}

func TestNewAPIConfigTokenMaximum(t *testing.T) {
	clearAPIConfigEnv(t)
	if got := newAPIConfig().Tokens.MaxAPITokenDuration; got != defaultAPITokenMaxLifetime {
		t.Fatalf("maximum = %s", got)
	}
	t.Setenv("LOCO_API_TOKEN_MAX_LIFETIME", "42h")
	if got := newAPIConfig().Tokens.MaxAPITokenDuration; got != 42*time.Hour {
		t.Fatalf("maximum = %s, want 42h", got)
	}
	t.Setenv("LOCO_API_TOKEN_MAX_LIFETIME", "500ms")
	defer func() {
		if got, ok := recover().(error); !ok || !errors.Is(got, errAPITokenLifetime) {
			t.Fatalf("panic = %v", got)
		}
	}()
	newAPIConfig()
}

func TestPublicImageSizeConfiguration(t *testing.T) {
	clearAPIConfigEnv(t)
	if got := newAPIConfig().PublicImageMaxBytes; got != 1<<30 {
		t.Fatalf("default public image budget = %d", got)
	}
	t.Setenv("LOCO_PUBLIC_IMAGE_MAX_BYTES", "500")
	if got := newAPIConfig().PublicImageMaxBytes; got != 500 {
		t.Fatalf("configured budget = %d", got)
	}
	for _, value := range []string{"0", "-1", "1Gi", "9223372036854775808"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("LOCO_PUBLIC_IMAGE_MAX_BYTES", value)
			if err := panicValue(t, func() { newAPIConfig() }); !errors.Is(err, errInvalidPublicImageBytes) {
				t.Fatalf("panic = %v", err)
			}
		})
	}
}

func TestJoinTokenMaximumTTL(t *testing.T) {
	t.Setenv("LOCO_CLUSTER_JOIN_TOKEN_TTL", "1h")
	t.Setenv("LOCO_CLUSTER_JOIN_TOKEN_MAX_TTL", "")
	if got := newAgentConfig(servicedefaults.Defaults{}).JoinTokenMaxTTL; got != 7*24*time.Hour {
		t.Fatalf("maximum ttl = %v, want 7d", got)
	}
	t.Setenv("LOCO_CLUSTER_JOIN_TOKEN_MAX_TTL", "72h")
	if got := newAgentConfig(servicedefaults.Defaults{}).JoinTokenMaxTTL; got != 72*time.Hour {
		t.Fatalf("maximum ttl = %v, want 72h", got)
	}
	for _, invalid := range []string{"0s", "-2h", "30m", "bad"} {
		t.Setenv("LOCO_CLUSTER_JOIN_TOKEN_MAX_TTL", invalid)
		if err := panicValue(t, func() { newAgentConfig(servicedefaults.Defaults{}) }); err == nil {
			t.Fatalf("accepted maximum ttl %s", invalid)
		}
	}
}

func TestApplicationTargetPlatformConfiguration(t *testing.T) {
	clearAPIConfigEnv(t)
	for _, target := range []string{"linux/amd64", "linux/arm64"} {
		t.Setenv("LOCO_TARGET_PLATFORM", target)
		if got := string(newAPIConfig().TargetPlatform); got != target {
			t.Fatalf("platform %q, want %q", got, target)
		}
	}
	t.Setenv("LOCO_TARGET_PLATFORM", "darwin/arm64")
	if got := panicValue(t, func() { newAPIConfig() }); got == nil {
		t.Fatal("unsupported target accepted")
	}
}

func TestDefaultObservabilityAllowsDashboardRanges(t *testing.T) {
	clearAPIConfigEnv(t)
	queryLimits := newAPIConfig().Observability.Limits
	end := time.Now()
	for _, days := range []int{7, 30} {
		t.Run(fmt.Sprintf("%dd", days), func(t *testing.T) {
			req := &observabilityv1.QueryMetricsRequest{
				StartTime: timestamppb.New(end.Add(-time.Duration(days) * 24 * time.Hour)),
				EndTime:   timestamppb.New(end),
			}
			if err := guardrails.ValidateMetricsRequest(req, queryLimits); err != nil {
				t.Fatal(err)
			}
		})
	}
}
