package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailedOperatorSnapshotsOnlySafeStateAndKeepsExitError(t *testing.T) {
	state := `{"items":[
{"kind":"Build","metadata":{"name":"credential-canary"},
 "spec":{"token":"credential-canary"},"status":{"phase":"Running"}},
{"kind":"Build","status":{"phase":"Running credential-canary"}},
{"kind":"Job","status":{"conditions":[{"type":"Failed","status":"True",
 "reason":"DeadlineExceeded","message":"credential-canary"}]}},
{"kind":"Pod","metadata":{"name":"credential-canary/unsafe","namespace":"loco-system"},
 "spec":{"containers":[{"env":[{"value":"credential-canary"}]}]},
 "status":{"phase":"Pending","allocatable":{"cpu":"4000m","memory":"8Gi"},
 "conditions":[{"type":"PodScheduled","status":"False",
 "reason":"Unschedulable","message":"Insufficient cpu, Insufficient memory credential-canary"}],
 "initContainerStatuses":[{"name":"init-failed","state":{"terminated":{"reason":"Error","exitCode":2}}}],
 "containerStatuses":[{"name":"credential-canary/unsafe","ready":false,"restartCount":2,
 "state":{"waiting":{"reason":"ImagePullBackOff","message":"sysfs information credential-canary"}},
 "lastState":{"terminated":{"reason":"Error","exitCode":1,"message":"credential-canary"}}},
 {"name":"init","state":{"terminated":{"reason":"OOMKilled","exitCode":137,"message":"credential-canary"}}},
 {"name":"credential-canaryaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
 "state":{"waiting":{"reason":"CrashLoopBackOff credential-canary"}}},
 {"state":{"waiting":null,"terminated":null},"lastState":{"terminated":{"exitCode":99}}},
 {"name":"sidecar","ready":true}]}},
{"kind":"Event","metadata":{"namespace":"loco-system"},"count":3,
 "reason":"FailedScheduling","message":"Insufficient cpu credential-canary",
 "involvedObject":{"kind":"Pod","name":"api-0"}},
{"kind":"Event","metadata":{"namespace":"loco-system"},
 "involvedObject":{"kind":"Pod","name":"api-0"},"reason":"FailedScheduling","message":"credential-canary"},
{"kind":"Event","metadata":{"namespace":"loco-system"},"count":2,"series":{"count":12},
 "involvedObject":{"kind":"Pod","name":"api-0"},"reason":"FailedScheduling","message":"credential-canary"},
{"kind":"Event","metadata":{"namespace":"loco-system"},
 "involvedObject":{"kind":"Pod credential-canary","name":"credential-canary/unsafe"},
 "reason":"BackOff","message":"credential-canary"},
{"kind":"Pod","metadata":{"name":"completed","namespace":"loco-system"},"status":{"phase":"Succeeded"}},
{"kind":"Pod","metadata":{"name":"healthy","namespace":"loco-system"},
 "status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"kind":"Pod","metadata":{"name":"other-namespace","namespace":"other"},"status":{"phase":"Pending"}},
{"kind":"Event","metadata":{"namespace":"other"},"reason":"FailedCreate",
 "involvedObject":{"kind":"Pod","name":"other-namespace"}},
{"kind":"Event","reason":"BackOff credential-canary","message":"credential-canary"}
]}`
	nodes := `{"items":[
{"kind":"Node","metadata":{"name":"credential-canary"},"status":{
 "allocatable":{"cpu":"4000m","memory":"8Gi"},"conditions":[
 {"type":"Ready","status":"False","reason":"credential-canary","message":"credential-canary"},
 {"type":"MemoryPressure","status":"True"},{"type":"DiskPressure","status":"False"},
 {"type":"PIDPressure","status":"False"},{"type":"NetworkUnavailable","status":"Unknown"},
 {"type":"Ready credential-canary","status":"True"},{"type":"PIDPressure","status":"True credential-canary"}]}},
{"kind":"Node","status":{"allocatable":{"cpu":"credential-canary","memory":"8Gi credential-canary"}}}
]}`
	flux := `{"items":[
{"kind":"Kustomization","metadata":{"name":"loco-infra"},"status":{"conditions":[
 {"type":"Ready","status":"False","reason":"HealthCheckFailed","message":"credential-canary"}]}},
{"kind":"HelmRelease","metadata":{"name":"credential-canary"},"status":{"conditions":[
 {"type":"Ready","status":"Unknown","reason":"Progressing credential-canary"}]}},
{"kind":"HelmRelease","metadata":{"name":"loco-control-plane","namespace":"flux-system"},"status":{"conditions":[
 {"type":"Ready","status":"False","reason":"InstallFailed","message":"credential-canary"}]}},
{"kind":"OCIRepository","metadata":{"name":"platform-bundle"},"status":{"conditions":[
 {"type":"Ready","status":"True","reason":"Succeeded"}]}}
]}`
	t.Setenv("SNAPSHOT_TEST_FLUX", flux)
	t.Setenv("SNAPSHOT_TEST_JSON", state)
	workloads := strings.TrimSuffix(state, "\n]}") + `,
{"kind":"Pod","metadata":{"name":"credential-canary","namespace":"application-namespace"},
 "spec":{"token":"credential-canary"},"status":{"phase":"Pending",
 "conditions":[{"type":"Ready","status":"False","message":"credential-canary"},
 {"type":"Ready credential-canary","status":"True"}],
 "containerStatuses":[{"state":{"waiting":{"reason":"CreateContainerError",
 "message":"mount sysfs: operation not permitted credential-canary"}}}]}},
{"kind":"Event","reason":"FailedCreatePodSandBox",
 "message":"failed to mount sysfs: permission denied credential-canary"},
{"kind":"Event","reason":"FailedCreatePodSandBox",
 "note":"sysfs mount too revealing credential-canary"}
]}`
	t.Setenv("SNAPSHOT_TEST_WORKLOADS", workloads)
	t.Setenv("SNAPSHOT_TEST_NODES", nodes)
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("SNAPSHOT_TEST_CALLS", calls)
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$SNAPSHOT_TEST_CALLS"
case "$*" in
*'exec operator'*) printf 'installation-e2e phase: %s\ncredential-canary\n' "$SNAPSHOT_TEST_PHASE"; exit 17 ;;
esac
if [ "$SNAPSHOT_TEST_FAIL" = 1 ]; then printf 'credential-canary' >&2; exit 42; fi
printf 'credential-canary\n' >&2
case "$*" in
*'get nodes'*) printf '%s' "$SNAPSHOT_TEST_NODES" ;;
*kustomizations*) printf '%s' "$SNAPSHOT_TEST_FLUX" ;;
*--all-namespaces*|*' -A '*) printf '%s' "$SNAPSHOT_TEST_WORKLOADS" ;;
*) printf '%s' "$SNAPSHOT_TEST_JSON" ;;
esac
`
	fakeCommand(t, kubectlExecutable, script)
	f := fixture{root: t.TempDir(), kubeconfig: "/owned/kubeconfig"}
	summary := `installation-e2e snapshot: BuildPhase=Running count=1
installation-e2e snapshot: ContainerTerminated=OOMKilled count=1
installation-e2e snapshot: ContainerWaiting=CreateContainerError count=1
installation-e2e snapshot: ContainerWaiting=ImagePullBackOff count=1
installation-e2e snapshot: EventReason=BackOff count=1
installation-e2e snapshot: EventReason=FailedCreate count=1
installation-e2e snapshot: EventReason=FailedCreatePodSandBox count=2
installation-e2e snapshot: EventReason=FailedScheduling count=3
installation-e2e snapshot: Flux HelmRelease/loco-control-plane Ready=False reason=InstallFailed count=1
installation-e2e snapshot: Flux HelmRelease/other Ready=Unknown reason=unknown count=1
installation-e2e snapshot: Flux Kustomization/loco-infra Ready=False reason=HealthCheckFailed count=1
installation-e2e snapshot: InsufficientCPU count=2
installation-e2e snapshot: InsufficientMemory count=1
installation-e2e snapshot: JobFailedDeadlineExceeded count=1
installation-e2e snapshot: NodeAllocatable cpu=4000m memory=8Gi count=1
installation-e2e snapshot: NodeCondition=DiskPressure status=False count=1
installation-e2e snapshot: NodeCondition=MemoryPressure status=True count=1
installation-e2e snapshot: NodeCondition=NetworkUnavailable status=Unknown count=1
installation-e2e snapshot: NodeCondition=PIDPressure status=False count=1
installation-e2e snapshot: NodeCondition=Ready status=False count=1
installation-e2e snapshot: PodCondition=Ready status=False count=1
installation-e2e snapshot: PodCondition=Ready status=True count=1
installation-e2e snapshot: PodPhase=Pending count=3
installation-e2e snapshot: PodPhase=Running count=1
installation-e2e snapshot: PodPhase=Succeeded count=1
installation-e2e snapshot: PodScheduledUnschedulable count=1
installation-e2e snapshot: SysfsMountDenied count=3
`
	controlPlane := `installation-e2e snapshot: control-plane pod/unknown phase=Pending
installation-e2e snapshot: container="init-failed" ready=false restarts=0 waiting=unknown terminated=Error exitCode=2
installation-e2e snapshot: container="unknown" ready=false restarts=2 waiting=ImagePullBackOff` +
		` previousTerminated=Error previousExitCode=1
installation-e2e snapshot: container="init" ready=false restarts=0 waiting=unknown terminated=OOMKilled exitCode=137
installation-e2e snapshot: container="unknown" ready=false restarts=0 waiting=unknown
installation-e2e snapshot: container="unknown" ready=false restarts=0 waiting=unknown
installation-e2e snapshot: container="sidecar" ready=true restarts=0 waiting=unknown
installation-e2e snapshot: control-plane event object="Pod"/"api-0" reason=FailedScheduling count=16
installation-e2e snapshot: control-plane event object="unknown"/"unknown" reason=BackOff count=1
`
	cases := []struct{ phase, fail, snapshot string }{
		{phaseSourceDeploy, "", summary},
		{phaseControlPlane, "1", "installation-e2e snapshot: QueryUnavailable count=3\n"},
		{phaseControlPlane, "", summary + controlPlane},
	}
	for _, tc := range cases {
		t.Setenv("SNAPSHOT_TEST_PHASE", tc.phase)
		t.Setenv("SNAPSHOT_TEST_FAIL", tc.fail)
		var err error
		output := captureOutput(t, func() { err = f.runOperator(t.Context()) })
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 17 || strings.Contains(err.Error(), "credential-canary") {
			t.Fatalf("case %q lost the original exit status or exposed private output", tc.fail)
		}
		if strings.Contains(output, "credential-canary") {
			t.Fatal("snapshot exposed private fixture data")
		}
		if output != phasePrefix+tc.phase+"\n"+tc.snapshot {
			t.Fatalf("case %q: safe snapshot = %s, want %s", tc.fail, output, tc.snapshot)
		}
		t.Logf("Filtered failure snapshot, failing-query mode %q:\n%s", tc.fail, output)
	}
	invocations, readErr := os.ReadFile(calls)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for invocation := range strings.SplitSeq(strings.TrimSpace(string(invocations)), "\n") {
		isQuery := strings.HasPrefix(invocation, "get ") || strings.Contains(invocation, " get ")
		if isQuery && !strings.HasPrefix(invocation, "--kubeconfig /owned/kubeconfig ") {
			t.Errorf("snapshot queried outside its cluster: %q", invocation)
		}
	}
}
