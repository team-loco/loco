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
{"kind":"Pod","status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False",
 "reason":"Unschedulable","message":"Insufficient cpu, Insufficient memory credential-canary"}],
 "containerStatuses":[{"name":"credential-canary",
 "state":{"waiting":{"reason":"ImagePullBackOff","message":"sysfs information credential-canary"}}},
 {"state":{"terminated":{"reason":"OOMKilled","message":"credential-canary"}}},
 {"state":{"waiting":{"reason":"CrashLoopBackOff credential-canary"}}},
 {"state":{"waiting":null,"terminated":null}}]}},
{"kind":"Event","reason":"FailedScheduling","message":"Insufficient cpu credential-canary",
 "involvedObject":{"name":"credential-canary"}},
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
*'exec operator'*) printf 'installation-e2e phase: source-deploy\ncredential-canary\n'; exit 17 ;;
esac
case "$*" in
*'get helmrelease '*|*'get events '*) exit 0 ;;
*'get pods -o=json'*) printf '{"items":[]}'; exit 0 ;;
esac
if [ "$SNAPSHOT_TEST_FAIL" = 1 ]; then printf 'credential-canary' >&2; exit 42; fi
case "$*" in
*'get nodes'*) printf '%s' "$SNAPSHOT_TEST_NODES" ;;
*kustomizations*) printf '%s' "$SNAPSHOT_TEST_FLUX" ;;
*--all-namespaces*|*' -A '*) printf '%s' "$SNAPSHOT_TEST_WORKLOADS" ;;
*) printf '%s' "$SNAPSHOT_TEST_JSON" ;;
esac
`
	fakeCommand(t, kubectlExecutable, script)
	f := fixture{root: t.TempDir(), kubeconfig: "/owned/kubeconfig"}
	for _, tc := range []struct{ fail, snapshot string }{
		{"", `installation-e2e snapshot: BuildPhase=Running count=1
installation-e2e snapshot: ContainerTerminated=OOMKilled count=1
installation-e2e snapshot: ContainerWaiting=CreateContainerError count=1
installation-e2e snapshot: ContainerWaiting=ImagePullBackOff count=1
installation-e2e snapshot: EventReason=FailedCreatePodSandBox count=2
installation-e2e snapshot: EventReason=FailedScheduling count=1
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
installation-e2e snapshot: PodPhase=Pending count=2
installation-e2e snapshot: PodScheduledUnschedulable count=1
installation-e2e snapshot: SysfsMountDenied count=3
`},
		{"1", "installation-e2e snapshot: QueryUnavailable count=3\n"},
	} {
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
		summary, _, _ := strings.Cut(output, "installation-e2e snapshot: kubectl -n flux-system ")
		if summary != "installation-e2e phase: source-deploy\n"+tc.snapshot {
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
