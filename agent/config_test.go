package main

import (
	"errors"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/agent/pkg/telemetrytoken"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/endpointurl"
	"github.com/team-loco/loco/internal/loglevel"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/k8sapi/volumepool"
)

const (
	testAgentNamespace   = "loco-system"
	testControlPlaneURL  = "https://api.loco.test"
	testAgentVersion     = "sha-test"
	testStoreHostname    = "s3-us-ny-1.apps.test"
	testIngestSecret     = "loco-otlp-exporter" //nolint:gosec
	testIngestSecretKey  = "token"
	testIngestNamespaces = "observability,observability-node"
)

func agentEnv() map[string]string {
	return map[string]string{
		envControlPlaneURL:          testControlPlaneURL,
		envKeySecret:                "agent-identity",
		envAssertionLifetime:        "90s",
		envWorkspaceNamespacePrefix: "loco-ws-",
		envNamespace:                testAgentNamespace,

		envControllerDeployment:     "loco-controller",
		envBuildNamespace:           "loco-builds",
		envClusterRole:              "apps",
		envInventoryInterval:        "10m",
		envBuildRetention:           "1h",
		envBuildCollectInterval:     "5m",
		envClusterQueryTimeout:      "11s",
		envReconcileWorkers:         "8",
		envReconcileRetryBaseDelay:  "2s",
		envReconcileRetryMaxDelay:   "32s",
		envSyncOutboundBuffer:       "256",
		envBuildQueueSize:           "64",
		envBuildCreateRetryDelay:    "3s",
		envBuildCreateRetryAttempts: "5",
		envReconnectBaseDelay:       "4s",
		envReconnectMaxDelay:        "34s",
		envHealthyStreamDuration:    "2m",
		envLogLevel:                 "warn",
		envGateway:                  "ingress",
		envAppDomains:               "apps.test,other.test",
		envRegion:                   "us-ca-1",
		envObjectStore:              strconv.FormatBool(true),
		envObjectStoreHostname:      testStoreHostname,
		envVolumeStorageClass:       testStorageClass,
		envVolumeReservePercent:     "20",
		envVolumeBackups:            strconv.FormatBool(true),
		envRegistryAuth:             locoControllerV1.RegistryAuthToken,
		envRegistryCheckInterval:    "6m",
		envProbeAddress:             ":8081",
	}
}

func lookup(env map[string]string) func(string) string {
	return func(key string) string {
		return env[key]
	}
}

func TestParseAgentConfigReadsTheEnvironment(t *testing.T) {
	env := agentEnv()
	env[envKubeconfig] = "/tmp/kubeconfig"
	env[envJoinToken] = "loco_j_join"
	env[envCertificates] = "wildcard,other-wildcard"
	env[envOTLPEndpoint] = "http://collector.test:4318"
	cfg, err := parseAgentConfig(lookup(env), testAgentVersion)
	if err != nil {
		t.Fatalf("parseAgentConfig: %v", err)
	}
	want := Config{
		LogLevel:                 slog.LevelWarn,
		ControlPlaneURL:          testControlPlaneURL,
		JoinToken:                "loco_j_join",
		KeySecret:                "agent-identity",
		AssertionLifetime:        90 * time.Second,
		AgentVersion:             testAgentVersion,
		Namespace:                testAgentNamespace,
		WorkspaceNamespacePrefix: "loco-ws-",
		ControllerDeployment:     "loco-controller",
		BuildNamespace:           "loco-builds",
		Role:                     clusterv1.ClusterRole_CLUSTER_ROLE_APPS,
		InventoryInterval:        10 * time.Minute,
		BuildRetention:           time.Hour,
		BuildCollectInterval:     5 * time.Minute,
		ClusterQueryTimeout:      11 * time.Second,
		ReconcileWorkers:         8,
		ReconcileRetryBaseDelay:  2 * time.Second,
		ReconcileRetryMaxDelay:   32 * time.Second,
		SyncOutboundBuffer:       256,
		BuildQueueSize:           64,
		BuildCreateRetryDelay:    3 * time.Second,
		BuildCreateRetryAttempts: 5,
		ReconnectBaseDelay:       4 * time.Second,
		ReconnectMaxDelay:        34 * time.Second,
		HealthyStreamDuration:    2 * time.Minute,
		Kubeconfig:               "/tmp/kubeconfig",
		Gateway:                  "ingress",
		Certificates:             []string{"wildcard", "other-wildcard"},
		AppDomains:               []string{"apps.test", "other.test"},
		Region:                   "us-ca-1",
		RegistryAuth:             locoControllerV1.RegistryAuthToken,
		RegistryCheckInterval:    6 * time.Minute,
		ProbeAddress:             ":8081",
		Metrics:                  true,
		ObjectStore:              true,
		ObjectStoreHostname:      testStoreHostname,
		VolumeStorageClass:       testStorageClass,
		VolumeReservePercent:     20,
		VolumeBackups:            true,
	}
	if !reflect.DeepEqual(*cfg, want) {
		t.Errorf("config = %+v, want %+v", *cfg, want)
	}
}

func TestAgentReportsTheReleaseItWasInstalledFrom(t *testing.T) {
	env := agentEnv()
	env[envReleaseVersion] = "1.2.3"
	cfg, err := parseAgentConfig(lookup(env), testAgentVersion)
	if err != nil {
		t.Fatalf("parseAgentConfig: %v", err)
	}
	if cfg.AgentVersion != "1.2.3" {
		t.Errorf("agent version = %q, want 1.2.3", cfg.AgentVersion)
	}
}

func TestParseAgentConfigRejectsMissingValues(t *testing.T) {
	required := []string{
		envControlPlaneURL,
		envKeySecret,
		envAssertionLifetime,
		envNamespace,
		envControllerDeployment,
		envBuildNamespace,
		envClusterRole,
		envInventoryInterval,
		envBuildRetention,
		envBuildCollectInterval,
		envClusterQueryTimeout,
		envReconcileWorkers,
		envReconcileRetryBaseDelay,
		envReconcileRetryMaxDelay,
		envSyncOutboundBuffer,
		envBuildQueueSize,
		envBuildCreateRetryDelay,
		envBuildCreateRetryAttempts,
		envReconnectBaseDelay,
		envReconnectMaxDelay,
		envHealthyStreamDuration,
		envLogLevel,
		envGateway,
		envAppDomains,
		envRegion,
		envObjectStore,
		envRegistryAuth,
		envRegistryCheckInterval,
		envProbeAddress,
	}
	for _, name := range required {
		t.Run(name, func(t *testing.T) {
			env := agentEnv()
			delete(env, name)
			if _, err := parseAgentConfig(lookup(env), testAgentVersion); !errors.Is(err, errMissingEnv) {
				t.Errorf("parseAgentConfig without %s = %v, want errMissingEnv", name, err)
			}
		})
	}
}

func TestParseAgentConfigControlPlaneURL(t *testing.T) {
	for _, value := range []string{
		"http://localhost:8080",
		"https://api.loco.test:8443",
		"https://[::1]:8443",
		"https://api.loco.test/api",
		"https://api.loco.test/",
	} {
		t.Run(value, func(t *testing.T) {
			env := agentEnv()
			env[envControlPlaneURL] = value
			cfg, err := parseAgentConfig(lookup(env), testAgentVersion)
			if err != nil {
				t.Fatalf("%s=%q: %v", envControlPlaneURL, value, err)
			}
			if cfg.ControlPlaneURL != value {
				t.Errorf("%s = %q, want %q", envControlPlaneURL, cfg.ControlPlaneURL, value)
			}
		})
	}
	for _, value := range []string{
		"api.loco.test",
		"ftp://api.loco.test",
		"https://user:secret@api.loco.test",
		"https://api.loco.test?token=secret",
		"https://api.loco.test#secret",
		"https://api.loco.test/%zz",
	} {
		t.Run(value, func(t *testing.T) {
			env := agentEnv()
			env[envControlPlaneURL] = value
			_, err := parseAgentConfig(lookup(env), testAgentVersion)
			if !errors.Is(err, endpointurl.ErrInvalid) || !strings.Contains(err.Error(), envControlPlaneURL) {
				t.Fatalf("%s=%q: err = %v, want ErrInvalid naming the variable", envControlPlaneURL, value, err)
			}
			if strings.Contains(err.Error(), value) {
				t.Errorf("error %q echoes the rejected value", err)
			}
		})
	}
}

func TestParseAgentConfigControlPlaneAddress(t *testing.T) {
	for _, test := range []struct {
		url, address string
		want         error
	}{
		{testControlPlaneURL, "", nil},
		{testControlPlaneURL, "loco-control-plane.loco-system.svc:443", nil},
		{testControlPlaneURL, "10.96.0.10:443", nil},
		{testControlPlaneURL, "loco-control-plane.loco-system.svc", errInvalidAddress},
		{testControlPlaneURL, "https://gateway.loco-system.svc:443", errInvalidAddress},
		{testControlPlaneURL, "gateway.loco-system.svc:https", errInvalidAddress},
		{testControlPlaneURL, "gateway.loco-system.svc:0", errInvalidAddress},
		{testControlPlaneURL, "gateway.loco-system.svc:65536", errInvalidAddress},
		{testControlPlaneURL, "gateway_1:443", errInvalidAddress},
		{testControlPlaneURL, "gateway..svc:443", errInvalidAddress},
		{testControlPlaneURL, "[fd00::10]:443", errInvalidAddress},
		{testControlPlaneURL, ":443", errInvalidAddress},
		{"http://api.loco.test", "gateway.loco-system.svc:80", errAddressCleartext},
	} {
		t.Run(test.url+" at "+test.address, func(t *testing.T) {
			env := agentEnv()
			env[envControlPlaneURL], env[envControlPlaneAddress] = test.url, test.address
			cfg, err := parseAgentConfig(lookup(env), testAgentVersion)
			if !errors.Is(err, test.want) {
				t.Fatalf("err = %v, want %v", err, test.want)
			}
			if err != nil {
				if !strings.Contains(err.Error(), envControlPlaneAddress) {
					t.Errorf("err = %v, want it to name %s", err, envControlPlaneAddress)
				}
				return
			}
			if cfg.ControlPlaneAddress != test.address {
				t.Errorf("address = %q, want %q", cfg.ControlPlaneAddress, test.address)
			}
		})
	}
}

func TestIsCleartext(t *testing.T) {
	for value, want := range map[string]bool{
		"http://localhost:8080": true,
		"HTTP://localhost:8080": true,
		testControlPlaneURL:     false,
		"HTTPS://api.loco.test": false,
	} {
		if got := isCleartext(value); got != want {
			t.Errorf("isCleartext(%q) = %t, want %t", value, got, want)
		}
	}
}

func TestParseAgentConfigRejectsInvalidDurations(t *testing.T) {
	durations := []string{
		envInventoryInterval,
		envBuildRetention,
		envBuildCollectInterval,
		envClusterQueryTimeout,
		envReconcileRetryBaseDelay,
		envReconcileRetryMaxDelay,
		envBuildCreateRetryDelay,
		envReconnectBaseDelay,
		envReconnectMaxDelay,
		envHealthyStreamDuration,
		envAssertionLifetime,
		envRegistryCheckInterval,
	}
	for _, name := range durations {
		for _, value := range []string{"soon", "0s", "-1m", "5"} {
			t.Run(name+"="+value, func(t *testing.T) {
				env := agentEnv()
				env[name] = value
				if _, err := parseAgentConfig(lookup(env), testAgentVersion); !errors.Is(err, errInvalidDuration) {
					t.Errorf("parseAgentConfig with %s=%q = %v, want errInvalidDuration", name, value, err)
				}
			})
		}
	}
}

func TestParseAgentConfigRejectsInvalidIntegers(t *testing.T) {
	integers := []string{
		envReconcileWorkers,
		envSyncOutboundBuffer,
		envBuildQueueSize,
		envBuildCreateRetryAttempts,
	}
	for _, name := range integers {
		for _, value := range []string{"many", "0", "-1", "1.5", "1s"} {
			t.Run(name+"="+value, func(t *testing.T) {
				env := agentEnv()
				env[name] = value
				if _, err := parseAgentConfig(lookup(env), testAgentVersion); !errors.Is(err, errInvalidInteger) {
					t.Errorf("parseAgentConfig with %s=%q = %v, want errInvalidInteger", name, value, err)
				}
			})
		}
	}
}

func TestParseAgentConfigRejectsInvalidVolumeReserves(t *testing.T) {
	for _, value := range []string{"some", "-1", "91", "1.5"} {
		t.Run(value, func(t *testing.T) {
			env := agentEnv()
			env[envVolumeReservePercent] = value
			_, err := parseAgentConfig(lookup(env), testAgentVersion)
			if !errors.Is(err, volumepool.ErrInvalidReserve) {
				t.Errorf("parseAgentConfig with a reserve of %q = %v, want ErrInvalidReserve", value, err)
			}
		})
	}
}

func TestParseAgentConfigLeavesTheKubeconfigOptional(t *testing.T) {
	cfg, err := parseAgentConfig(lookup(agentEnv()), testAgentVersion)
	if err != nil {
		t.Fatalf("parseAgentConfig: %v", err)
	}
	if cfg.Kubeconfig != "" {
		t.Errorf("kubeconfig = %q, want it empty when %s is unset", cfg.Kubeconfig, envKubeconfig)
	}
}

func TestParseAgentConfigRejectsUnknownLogLevel(t *testing.T) {
	for _, value := range []string{"-4", "verbose"} {
		t.Run(value, func(t *testing.T) {
			env := agentEnv()
			env[envLogLevel] = value
			if _, err := parseAgentConfig(lookup(env), testAgentVersion); !errors.Is(err, loglevel.ErrUnknown) {
				t.Errorf("parseAgentConfig with %s=%s = %v, want loglevel.ErrUnknown", envLogLevel, value, err)
			}
		})
	}
}

func TestParseAgentConfigReadsTheIngestTokenSecret(t *testing.T) {
	cfg, err := parseAgentConfig(lookup(agentEnv()), testAgentVersion)
	if err != nil {
		t.Fatalf("parseAgentConfig: %v", err)
	}
	if !reflect.DeepEqual(cfg.IngestTokenSecret, telemetrytoken.Secret{}) {
		t.Fatalf("ingest token Secret = %+v, want none when %s is unset", cfg.IngestTokenSecret, envIngestTokenSecret)
	}
	env := agentEnv()
	env[envIngestTokenSecret] = testIngestSecret
	env[envIngestTokenSecretKey] = testIngestSecretKey
	env[envIngestTokenNamespaces] = testIngestNamespaces
	cfg, err = parseAgentConfig(lookup(env), testAgentVersion)
	if err != nil {
		t.Fatalf("parseAgentConfig: %v", err)
	}
	want := telemetrytoken.Secret{
		Namespaces: strings.Split(testIngestNamespaces, listSeparator),
		Name:       testIngestSecret,
		Key:        testIngestSecretKey,
	}
	if !reflect.DeepEqual(cfg.IngestTokenSecret, want) {
		t.Fatalf("ingest token Secret = %+v, want %+v", cfg.IngestTokenSecret, want)
	}
	for _, name := range []string{envIngestTokenSecretKey, envIngestTokenNamespaces} {
		missing := agentEnv()
		missing[envIngestTokenSecret] = testIngestSecret
		missing[envIngestTokenSecretKey] = testIngestSecretKey
		missing[envIngestTokenNamespaces] = testIngestNamespaces
		delete(missing, name)
		if _, err := parseAgentConfig(lookup(missing), testAgentVersion); !errors.Is(err, errMissingEnv) {
			t.Errorf("parseAgentConfig without %s = %v, want errMissingEnv", name, err)
		}
	}
}

func TestParseAgentConfigReadsTheRegistryAuthMode(t *testing.T) {
	cases := []struct {
		value     string
		tokenMode bool
	}{
		{value: locoControllerV1.RegistryAuthStatic, tokenMode: false},
		{value: locoControllerV1.RegistryAuthToken, tokenMode: true},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			env := agentEnv()
			env[envRegistryAuth] = tc.value
			cfg, err := parseAgentConfig(lookup(env), testAgentVersion)
			if err != nil {
				t.Fatalf("parseAgentConfig: %v", err)
			}
			if cfg.RegistryTokenMode() != tc.tokenMode {
				t.Errorf("token mode with %s=%s = %t, want %t",
					envRegistryAuth, tc.value, cfg.RegistryTokenMode(), tc.tokenMode)
			}
		})
	}
	for _, value := range []string{"Token", "htpasswd"} {
		t.Run(value, func(t *testing.T) {
			env := agentEnv()
			env[envRegistryAuth] = value
			if _, err := parseAgentConfig(lookup(env), testAgentVersion); !errors.Is(err, errInvalidAuth) {
				t.Errorf("parseAgentConfig with %s=%s = %v, want errInvalidAuth", envRegistryAuth, value, err)
			}
		})
	}
}

func TestParseAgentConfigReadsTheClusterRole(t *testing.T) {
	for value, builds := range map[string]bool{"apps": false, "builds": true, "all": true} {
		t.Run(value, func(t *testing.T) {
			env := agentEnv()
			env[envClusterRole] = value
			cfg, err := parseAgentConfig(lookup(env), testAgentVersion)
			if err != nil {
				t.Fatalf("parseAgentConfig: %v", err)
			}
			if cfg.Role != clusterRoles[value] || cfg.RunsBuilds() != builds {
				t.Errorf("%s=%s gives role %s, runs builds %t", envClusterRole, value, cfg.Role, cfg.RunsBuilds())
			}
		})
	}
	env := agentEnv()
	env[envClusterRole] = "everything"
	if _, err := parseAgentConfig(lookup(env), testAgentVersion); !errors.Is(err, errInvalidRole) {
		t.Errorf("parseAgentConfig with an unknown role = %v, want errInvalidRole", err)
	}
}

func TestJoinTokenFileConfiguration(t *testing.T) {
	env := agentEnv()
	env[envJoinTokenFile] = "/var/run/loco/join-token"
	cfg, err := parseAgentConfig(lookup(env), testAgentVersion)
	if err != nil || cfg.JoinTokenFile != env[envJoinTokenFile] {
		t.Fatalf("file config: %v, %v", cfg, err)
	}
	env[envJoinToken] = "token"
	if _, err := parseAgentConfig(lookup(env), testAgentVersion); err == nil {
		t.Fatal("accepted both join token sources")
	}
}
