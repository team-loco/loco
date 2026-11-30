package main

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestControlPlaneFailureSnapshot(t *testing.T) {
	fakeCommand(t, kubectlExecutable, `#!/bin/sh
case "$*" in
*'exec operator'*) echo 'installation-e2e phase: control-plane' >&2; exit 17 ;;
*'get pods,jobs,builds,events '*) /bin/cat <<'JSON'
{"items":[
{"kind":"Pod","metadata":{"name":"api-0","namespace":"loco-system"},
 "spec":{"containers":[{"env":[{"value":"private-spec-canary"}]}]},
 "status":{"phase":"Running","allocatable":{"cpu":"4000m","memory":"8Gi"},
 "conditions":[{"type":"Ready","status":"False"}],
 "initContainerStatuses":[{"name":"init-failed","state":{"terminated":{"reason":"Error","exitCode":2}}}],
 "containerStatuses":[{"name":"api","ready":false,"restartCount":2,
 "state":{"waiting":{"reason":"CrashLoopBackOff","message":"private-message-canary"}}},
 {"name":"sidecar","ready":true}]}},
{"kind":"Pod","metadata":{"name":"openbao-0","namespace":"loco-system"},
 "status":{"phase":"Running","containerStatuses":[{"name":"openbao","ready":false}]}},
{"kind":"Pod","metadata":{"name":"healthy","namespace":"loco-system"},
 "status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"kind":"Pod","metadata":{"name":"other-namespace","namespace":"other"},"status":{"phase":"Pending"}},
{"kind":"Event","metadata":{"namespace":"other"},"reason":"FailedCreate",
 "involvedObject":{"kind":"Pod","name":"other-namespace"}}
]}
JSON
;;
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
	for _, want := range []string{
		"control-plane pod/api-0 phase=Running",
		`container="init-failed" ready=false restarts=0 waiting=unknown terminated=Error exitCode=2`,
		`container="api" ready=false restarts=2 waiting=CrashLoopBackOff terminated=unknown exitCode=0`,
		`container="sidecar" ready=true restarts=0`,
		"control-plane pod/openbao-0 phase=Running",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("snapshot missing %q:\n%s", want, output)
		}
	}
	for _, private := range []string{
		"private-spec-canary", "private-message-canary", "allocatable", "control-plane pod/healthy", "other-namespace",
	} {
		if strings.Contains(output, private) {
			t.Errorf("snapshot exposed %q:\n%s", private, output)
		}
	}
	t.Logf("Synthetic control-plane failure snapshot (fake kubectl):\n%s", output)
}
