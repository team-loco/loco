package controller

import (
	"cmp"
	"encoding/json"
	"testing"
	"time"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	corev1 "k8s.io/api/core/v1"
)

const (
	runtimePrivateDetail = "private detail"
	testHealthyAfter     = 5 * time.Minute
)

func TestReplicaProblemReason(t *testing.T) {
	now := time.Now()
	recent := &locov1alpha1.ReplicaRestart{At: metav1.NewTime(now.Add(-time.Minute)), Cause: locov1alpha1.RestartExit}
	tests := []struct {
		name    string
		status  corev1.PodStatus
		replica locov1alpha1.ReplicaStatus
		want    locov1alpha1.ProblemReason
	}{
		{
			"backing off before a restart",
			corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: reasonCrashLoopBackOff, Message: runtimePrivateDetail},
			}}}},
			locov1alpha1.ReplicaStatus{},
			locov1alpha1.ProblemRestarting,
		},
		{
			"exited",
			corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{ExitCode: 1},
			}}}},
			locov1alpha1.ReplicaStatus{},
			locov1alpha1.ProblemRestarting,
		},
		{
			"running after a recent restart",
			corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Ready: true}}},
			locov1alpha1.ReplicaStatus{LastRestart: recent},
			locov1alpha1.ProblemRestarting,
		},
		{
			"memory takes precedence",
			corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Ready: true}}},
			locov1alpha1.ReplicaStatus{LastRestart: &locov1alpha1.ReplicaRestart{
				At: recent.At, Cause: locov1alpha1.RestartOutOfMemory, ExitCode: 137,
			}},
			"out_of_memory",
		},
		{
			"image",
			corev1.PodStatus{
				ContainerStatuses: []corev1.ContainerStatus{
					{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImagePull"}}},
				},
			},
			locov1alpha1.ReplicaStatus{},
			"image_pull_failed",
		},
		{
			"capacity",
			corev1.PodStatus{
				Conditions: []corev1.PodCondition{
					{
						Type:    corev1.PodScheduled,
						Status:  corev1.ConditionFalse,
						Reason:  corev1.PodReasonUnschedulable,
						Message: runtimePrivateDetail,
					},
				},
			},
			locov1alpha1.ReplicaStatus{},
			"unschedulable",
		},
		{
			"quiet after the health window",
			corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Ready: true}}},
			locov1alpha1.ReplicaStatus{LastRestart: &locov1alpha1.ReplicaRestart{
				At: metav1.NewTime(now.Add(-testHealthyAfter)), Cause: locov1alpha1.RestartOutOfMemory,
			}},
			"",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reason := replicaProblemReason(corev1.Pod{Status: tt.status}, tt.replica, testHealthyAfter, now)
			if reason != tt.want {
				t.Fatalf("reason = %q, want %q", reason, tt.want)
			}
		})
	}
}

func TestRuntimePodRoutesToPlacement(t *testing.T) {
	application := testPlacement()
	deployment := desiredDeployment(
		application,
		testEnvironmentNamespace(application),
		envSecretMount{},
		testTelemetry(),
		testMinReadySeconds,
		testDrainSeconds,
	)
	pod := &corev1.Pod{Namespace: application.Namespace, Labels: deployment.Spec.Template.Labels}
	requests := placementForObject(t.Context(), pod)
	if len(requests) != 1 || requests[0].Name != application.Name || requests[0].Namespace != application.Namespace {
		t.Fatalf("pod watch requests = %v", requests)
	}
}

func TestStartingReplicaReportsAFailingHealthCheck(t *testing.T) {
	now := time.Now()
	configured := &locov1alpha1.HealthCheckSpec{Path: "/", Interval: 5, Timeout: 3, FailThreshold: 3}
	for _, tc := range []struct {
		name    string
		health  *locov1alpha1.HealthCheckSpec
		started time.Duration
		want    locov1alpha1.ProblemReason
	}{
		{"port check opening after 25s", nil, 25 * time.Second, ""},
		{"port check not listening after a minute", nil, time.Minute, locov1alpha1.ProblemHealthCheckFailing},
		{"configured check failing past its own window", configured, 20 * time.Second,
			locov1alpha1.ProblemHealthCheckFailing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := testPlacement()
			app.Spec.ServiceSpec.Deployment.HealthCheck = tc.health
			pod := corev1.Pod{Spec: appliedPodSpec(t, app)}
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
				Name:    pod.Spec.Containers[0].Name,
				Started: new(true),
				State: corev1.ContainerState{
					Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-tc.started))},
				},
			}}
			reason := replicaProblemReason(pod, locov1alpha1.ReplicaStatus{}, testHealthyAfter, now)
			if reason != tc.want {
				t.Fatalf("reason = %q, want %q", reason, tc.want)
			}
		})
	}
}

// appliedPodSpec is the pod a Deployment for app runs, with the probe failure threshold the API server defaults.
func appliedPodSpec(t *testing.T, app *locov1alpha1.Placement) corev1.PodSpec {
	t.Helper()
	deployment := desiredDeployment(app, testEnvironmentNamespace(app), envSecretMount{}, testTelemetry(),
		testMinReadySeconds, testDrainSeconds)
	encoded, err := json.Marshal(deployment.Spec.Template.Spec)
	if err != nil {
		t.Fatal(err)
	}
	var spec corev1.PodSpec
	if err := json.Unmarshal(encoded, &spec); err != nil {
		t.Fatal(err)
	}
	for i := range spec.Containers {
		for _, probe := range []*corev1.Probe{spec.Containers[i].ReadinessProbe, spec.Containers[i].LivenessProbe} {
			if probe != nil {
				probe.FailureThreshold = cmp.Or(probe.FailureThreshold, 3)
			}
		}
	}
	return spec
}

func TestRuntimeReadinessAllowsTheConfiguredStartupWindow(t *testing.T) {
	started := true
	pod := corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{
		{
			Name:           "runtime-service",
			ReadinessProbe: &corev1.Probe{InitialDelaySeconds: 60, PeriodSeconds: 10, FailureThreshold: 3},
		},
	}}, Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
		{
			Name:    "runtime-service",
			Started: &started,
			State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
		},
	}}}
	reason := replicaProblemReason(pod, locov1alpha1.ReplicaStatus{}, testHealthyAfter, time.Now())
	if reason != "" {
		t.Fatalf("startup reported %q", reason)
	}
	pod.Status.ContainerStatuses[0].State.Running.StartedAt = metav1.NewTime(time.Now().Add(-time.Hour))
	reason = replicaProblemReason(pod, locov1alpha1.ReplicaStatus{}, testHealthyAfter, time.Now())
	if reason != locov1alpha1.ProblemHealthCheckFailing {
		t.Fatalf("unready after grace reported %q", reason)
	}
}
