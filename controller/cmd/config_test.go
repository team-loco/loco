package main

import (
	"errors"
	"testing"
	"time"

	"github.com/team-loco/loco/controller/internal/controller"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func TestOperatorConfigReadsTheTelemetrySettings(t *testing.T) {
	t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
	t.Setenv(envObservabilityNamespace, "telemetry")
	t.Setenv(envOTelCollectorService, "collector")
	t.Setenv(envOTelCollectorGRPCPort, "14317")
	t.Setenv(envOTelCollectorHTTPPort, "14318")

	telemetry := newOperatorConfig().Telemetry
	if telemetry.Namespace != "telemetry" || telemetry.CollectorService != "collector" {
		t.Errorf("telemetry = %+v", telemetry)
	}
	if telemetry.GRPCPort != 14317 || telemetry.HTTPPort != 14318 {
		t.Errorf("ports = %d, %d, want 14317, 14318", telemetry.GRPCPort, telemetry.HTTPPort)
	}
}

func TestOperatorConfigEnablesTracingAndMetricsWithTheirOTLPEndpoints(t *testing.T) {
	for name, tc := range map[string]struct {
		env         string
		wantTracing bool
		wantMetrics bool
	}{
		"no endpoint":      {},
		"shared endpoint":  {env: envOTLPEndpoint, wantTracing: true, wantMetrics: true},
		"traces endpoint":  {env: envOTLPTracesEndpoint, wantTracing: true},
		"metrics endpoint": {env: envOTLPMetricsEndpoint, wantMetrics: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
			for _, variable := range []string{
				envOTLPEndpoint, envOTLPTracesEndpoint, envOTLPMetricsEndpoint,
			} {
				t.Setenv(variable, "")
			}
			if tc.env != "" {
				t.Setenv(tc.env, "http://collector.loco.test:4318")
			}
			operator := newOperatorConfig()
			if operator.Tracing != tc.wantTracing {
				t.Errorf("tracing = %t, want %t", operator.Tracing, tc.wantTracing)
			}
			if operator.Metrics != tc.wantMetrics {
				t.Errorf("metrics = %t, want %t", operator.Metrics, tc.wantMetrics)
			}
		})
	}
}

func TestOperatorConfigReadsTheGatewayAndWorkspacePrefix(t *testing.T) {
	t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
	t.Setenv(envGateway, "edge")
	operator := newOperatorConfig()
	if operator.Gateway != "edge" {
		t.Errorf("gateway = %q", operator.Gateway)
	}
}

func TestOperatorConfigReadsMinReadySeconds(t *testing.T) {
	t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
	t.Setenv(envMinReadySeconds, "0")
	if got := newOperatorConfig().MinReadySeconds; got == nil || *got != 0 {
		t.Errorf("MinReadySeconds = %v, want 0", got)
	}
	t.Setenv(envMinReadySeconds, "")
	if got := newOperatorConfig().MinReadySeconds; got != nil {
		t.Errorf("unset MinReadySeconds = %d, want nil", *got)
	}
}

func TestOperatorConfigPanicsOnInvalidMinReadySeconds(t *testing.T) {
	for _, value := range []string{"10s", "-1", "4294967296"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
			t.Setenv(envMinReadySeconds, value)
			defer func() {
				if recover() == nil {
					t.Errorf("newOperatorConfig accepted min ready seconds %q", value)
				}
			}()
			newOperatorConfig()
		})
	}
}

func TestOperatorConfigReadsDrainSeconds(t *testing.T) {
	t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
	t.Setenv(envDrainSeconds, "7")
	if got := newOperatorConfig().DrainSeconds; got == nil || *got != 7 {
		t.Errorf("DrainSeconds = %v, want 7", got)
	}
	t.Setenv(envDrainSeconds, "")
	if got := newOperatorConfig().DrainSeconds; got != nil {
		t.Errorf("unset DrainSeconds = %d, want nil", *got)
	}
}

func TestOperatorConfigPanicsOnInvalidDrainSeconds(t *testing.T) {
	for _, value := range []string{"0", "-1", "7s", "2147483648"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
			t.Setenv(envDrainSeconds, value)
			defer func() {
				if recover() == nil {
					t.Errorf("newOperatorConfig accepted drain seconds %q", value)
				}
			}()
			newOperatorConfig()
		})
	}
}

func TestOperatorConfigLeavesUnsetPortsZero(t *testing.T) {
	t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
	t.Setenv(envOTelCollectorGRPCPort, "")
	t.Setenv(envOTelCollectorHTTPPort, "")
	telemetry := newOperatorConfig().Telemetry
	if telemetry.GRPCPort != 0 || telemetry.HTTPPort != 0 {
		t.Errorf("ports = %d, %d, want 0, 0", telemetry.GRPCPort, telemetry.HTTPPort)
	}
}

func TestOperatorConfigPanicsOnAnInvalidPort(t *testing.T) {
	for _, value := range []string{"http", "-1", "70000"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
			t.Setenv(envOTelCollectorHTTPPort, value)
			defer func() {
				if recover() == nil {
					t.Errorf("newOperatorConfig accepted port %q", value)
				}
			}()
			newOperatorConfig()
		})
	}
}

func TestOperatorConfigReadsTheRegistryAuthMode(t *testing.T) {
	cases := map[string]bool{locov1alpha1.RegistryAuthStatic: false, locov1alpha1.RegistryAuthToken: true}
	for value, want := range cases {
		t.Run(value, func(t *testing.T) {
			t.Setenv(envRegistryAuth, value)
			if got := newOperatorConfig().RegistryTokenMode; got != want {
				t.Errorf("RegistryTokenMode = %v, want %v", got, want)
			}
		})
	}
}

func TestOperatorConfigPanicsOnAnInvalidRegistryAuthMode(t *testing.T) {
	for _, value := range []string{"", "htpasswd", "Token"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(envRegistryAuth, value)
			defer func() {
				err, ok := recover().(error)
				if !ok || !errors.Is(err, errInvalidRegistryAuth) {
					t.Errorf(
						"newOperatorConfig with %s=%q: recovered %v, want %v",
						envRegistryAuth, value, err, errInvalidRegistryAuth,
					)
				}
			}()
			newOperatorConfig()
		})
	}
}

func TestOperatorConfigReadsTheObjectStore(t *testing.T) {
	t.Setenv(envRegistryAuth, locov1alpha1.RegistryAuthStatic)
	t.Setenv(envObjectStoreEndpoint, "http://loco-object-store.loco.svc:9000")
	t.Setenv(envObjectStoreRootSecret, "loco-object-store-root")
	t.Setenv(envObjectStoreRegion, "us-ca-1")
	t.Setenv(envObjectStoreUsage, "5m")
	want := controller.ObjectStoreConfig{
		Endpoint: "http://loco-object-store.loco.svc:9000", RootSecret: "loco-object-store-root", Region: "us-ca-1",
		UsageInterval: 5 * time.Minute,
	}
	got := newOperatorConfig().ObjectStore
	if got.HTTP == nil {
		t.Error("ObjectStore has no HTTP client")
	}
	got.HTTP = nil
	if got != want {
		t.Errorf("ObjectStore = %+v, want %+v", got, want)
	}
	for name, value := range map[string]string{envObjectStoreRegion: "", envObjectStoreUsage: "0s"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			defer func() {
				if recover() == nil {
					t.Errorf("newOperatorConfig accepted an object store with %s=%q", name, value)
				}
			}()
			newOperatorConfig()
		})
	}
}
