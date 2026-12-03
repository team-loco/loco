package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testMinReadySeconds = int32(10)
	testDrainSeconds    = int32(7)
)

func TestDesiredDeploymentProbesReadiness(t *testing.T) {
	health := &locov1alpha1.HealthCheckSpec{
		Path:               "/healthz",
		Interval:           10,
		Timeout:            2,
		FailThreshold:      3,
		StartupGracePeriod: 5,
	}
	for _, tc := range []struct {
		name   string
		health *locov1alpha1.HealthCheckSpec
	}{
		{name: "process only"},
		{name: "http", health: health},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := testPlacement()
			app.Spec.ServiceSpec.Deployment.HealthCheck = tc.health
			deployment := desiredDeployment(
				app,
				testEnvironmentNamespace(app),
				envSecretMount{},
				testTelemetry(),
				testMinReadySeconds,
				testDrainSeconds,
			)
			pod := deployment.Spec.Template.Spec
			if pod.RestartPolicy == nil || *pod.RestartPolicy != corev1.RestartPolicyAlways {
				t.Fatal("pod must restart exited processes")
			}
			container := pod.Containers[0]
			if tc.health == nil {
				if container.LivenessProbe != nil {
					t.Errorf("omitted health produced liveness probe %+v", container.LivenessProbe)
				}
				readiness := container.ReadinessProbe
				if readiness == nil || readiness.TCPSocket == nil || readiness.HTTPGet != nil ||
					readiness.TCPSocket.Port.IntVal != *app.Spec.ServiceSpec.Deployment.Port {
					t.Errorf("readiness probe = %+v, want a TCP check on the service port", readiness)
				}
				if readiness.PeriodSeconds == nil || *readiness.PeriodSeconds != listeningProbePeriodSeconds {
					t.Errorf("readiness period is not %ds", listeningProbePeriodSeconds)
				}
				return
			}
			for _, probe := range []*corev1ac.ProbeApplyConfiguration{container.LivenessProbe, container.ReadinessProbe} {
				if probe == nil || probe.HTTPGet == nil ||
					*probe.HTTPGet.Path != health.Path ||
					probe.HTTPGet.Port.IntVal != *app.Spec.ServiceSpec.Deployment.Port ||
					*probe.PeriodSeconds != health.Interval ||
					*probe.TimeoutSeconds != health.Timeout ||
					*probe.FailureThreshold != health.FailThreshold ||
					*probe.InitialDelaySeconds != health.StartupGracePeriod {
					t.Errorf("probe = %+v, want configured HTTP check", probe)
				}
			}
		})
	}
}

func TestDesiredDeploymentKeepsOldReplicasUntilNewOnesStayReady(t *testing.T) {
	app := testPlacement()
	deployment := desiredDeployment(
		app,
		testEnvironmentNamespace(app),
		envSecretMount{},
		testTelemetry(),
		17,
		testDrainSeconds,
	)
	spec := deployment.Spec
	if spec.MinReadySeconds == nil || *spec.MinReadySeconds != 17 {
		t.Errorf("minReadySeconds = %v, want 17", spec.MinReadySeconds)
	}
	rolling := spec.Strategy.RollingUpdate
	if rolling.MaxUnavailable == nil || rolling.MaxUnavailable.IntValue() != 0 ||
		rolling.MaxUnavailable.Type != intstr.Int {
		t.Errorf("maxUnavailable = %v, want 0", rolling.MaxUnavailable)
	}
	if rolling.MaxSurge == nil || rolling.MaxSurge.String() != "25%" {
		t.Errorf("maxSurge = %v, want 25%%", rolling.MaxSurge)
	}
}

func TestDesiredDeploymentReservesDrainTimeBeforeProcessShutdown(t *testing.T) {
	for _, drain := range []int32{testDrainSeconds, 1<<31 - 1} {
		app := testPlacement()
		deployment := desiredDeployment(
			app, testEnvironmentNamespace(app), envSecretMount{}, testTelemetry(), testMinReadySeconds, drain,
		)
		pod := deployment.Spec.Template.Spec
		lifecycle := pod.Containers[0].Lifecycle
		if lifecycle == nil || lifecycle.PreStop == nil || lifecycle.PreStop.Sleep == nil ||
			lifecycle.PreStop.Sleep.Seconds == nil || *lifecycle.PreStop.Sleep.Seconds != int64(drain) {
			t.Fatalf("drain %d: lifecycle = %+v, want native preStop sleep", drain, lifecycle)
		}
		wantGrace := int64(corev1.DefaultTerminationGracePeriodSeconds) + int64(drain)
		if pod.TerminationGracePeriodSeconds == nil || *pod.TerminationGracePeriodSeconds != wantGrace {
			t.Errorf("drain %d: termination grace = %v, want %d", drain, pod.TerminationGracePeriodSeconds, wantGrace)
		}
	}
}

func TestDesiredDeploymentDoesNotDelayPortlessWorkerShutdown(t *testing.T) {
	app := testPlacement()
	app.Spec.ServiceSpec.Deployment.Port = nil
	deployment := desiredDeployment(
		app, testEnvironmentNamespace(app), envSecretMount{}, testTelemetry(), testMinReadySeconds, testDrainSeconds,
	)
	pod := deployment.Spec.Template.Spec
	if pod.Containers[0].Lifecycle != nil || pod.TerminationGracePeriodSeconds != nil {
		t.Errorf("worker shutdown overrides Kubernetes defaults: lifecycle=%+v grace=%v",
			pod.Containers[0].Lifecycle, pod.TerminationGracePeriodSeconds)
	}
}

func TestDesiredDeploymentLetsNonRootPodsBindLowPorts(t *testing.T) {
	app := testPlacement()
	deployment := desiredDeployment(
		app,
		testEnvironmentNamespace(app),
		envSecretMount{},
		testTelemetry(),
		testMinReadySeconds,
		testDrainSeconds,
	)
	security := deployment.Spec.Template.Spec.SecurityContext
	if len(security.Sysctls) != 1 || *security.Sysctls[0].Name != "net.ipv4.ip_unprivileged_port_start" ||
		*security.Sysctls[0].Value != "0" {
		t.Errorf("sysctls = %+v, want net.ipv4.ip_unprivileged_port_start=0", security.Sysctls)
	}
}
