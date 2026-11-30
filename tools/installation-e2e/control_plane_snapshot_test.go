package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestControlPlaneFailureSnapshot(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("SNAPSHOT_CALLS", calls)
	fakeCommand(t, kubectlExecutable, `#!/bin/sh
printf '%s\n' "$*" >> "$SNAPSHOT_CALLS"
case "$*" in
*'exec operator'*) echo 'installation-e2e phase: control-plane' >&2; exit 17 ;;
*'get helmrelease '*) echo 'InstallFailed: post-install hook openbao-init failed' ;;
*'get events '*) echo 'Warning Unhealthy openbao-0: health request timed out' ;;
*'get pods -o=json'*) /bin/cat <<'JSON'
{"items":[
{"metadata":{"name":"api-0"},"spec":{"containers":[{"env":[{"value":"private-spec-canary"}]}]},
 "status":{"phase":"Running","conditions":[{"type":"Ready","status":"False"}],
 "initContainerStatuses":[{"name":"init-done","state":{"terminated":{"reason":"Completed","exitCode":0}}},
 {"name":"init-failed","restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}},
 "lastState":{"terminated":{"reason":"Error","exitCode":2}}}],
 "containerStatuses":[{"name":"api","ready":false,"restartCount":2,
 "state":{"waiting":{"reason":"CrashLoopBackOff","message":"connection refused"}},
 "lastState":{"terminated":{"reason":"OOMKilled","exitCode":137}}},
 {"name":"sidecar","ready":true}]}},
{"metadata":{"name":"openbao-0"},"status":{"phase":"Running",
 "containerStatuses":[{"name":"openbao","ready":false,"state":{"running":{}}}]}},
{"metadata":{"name":"healthy"},"status":{"phase":"Running",
 "conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"name":"healthy","ready":true}]}},
{"metadata":{"name":"job-done"},"status":{"phase":"Succeeded","containerStatuses":[{"name":"done"}]}}
]}
JSON
;;
*'logs pod/api-0 -c api '*'--previous'*) echo 'api panic: database connection refused' ;;
*'logs pod/openbao-0 '*) echo 'health handler: context deadline exceeded' ;;
*'logs '*) echo 'container startup failed'; exit 1 ;;
*) echo '{"items":[]}' ;;
esac
`)
	f := fixture{root: t.TempDir(), kubeconfig: "/owned/kubeconfig"}
	var err error
	output := captureOutput(t, func() { err = f.runOperator(t.Context()) })
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("lost operator exit error: %v", err)
	}
	for _, want := range []string{"InstallFailed: post-install hook openbao-init failed",
		"Warning Unhealthy openbao-0: health request timed out", "pod/api-0 status:",
		`"lastState":{"terminated":{"reason":"OOMKilled","exitCode":137}`,
		"connection refused", "api panic: database connection refused",
		`"state":{"running":{}}`, "health handler: context deadline exceeded", "container startup failed"} {
		if !strings.Contains(output, want) {
			t.Errorf("snapshot missing %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "private-spec-canary") {
		t.Fatal("snapshot exposed pod spec")
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for invocation := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if strings.Contains(invocation, "exec operator") {
			continue
		}
		if !strings.HasPrefix(invocation, "--kubeconfig /owned/kubeconfig ") {
			t.Errorf("query outside owned cluster: %s", invocation)
		}
		if strings.Contains(invocation, "logs ") {
			for _, unwanted := range []string{"healthy", "job-done", "init-done", "sidecar"} {
				if strings.Contains(invocation, unwanted) {
					t.Errorf("logged successful container: %s", invocation)
				}
			}
			if !strings.Contains(invocation, "-n loco-system") ||
				!strings.Contains(invocation, "--tail=200 --limit-bytes=16384") {
				t.Errorf("unbounded or unscoped logs: %s", invocation)
			}
		}
	}
	t.Logf("Synthetic control-plane failure snapshot (fake kubectl):\n%s", output)
}
