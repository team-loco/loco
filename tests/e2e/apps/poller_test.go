package apps

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/team-loco/loco/tests/e2e/platform"
)

type traffic struct{ success, failures int }

// startPoller runs a pod that requests url five times a second and, once ten requests succeed,
// returns a function that counts the outcomes since then. A failed test logs the history, with
// curl's error for each failed request. With address set, the pod connects there without a DNS lookup.
func startPoller(t *testing.T, namespace, name, url, address string) func() traffic {
	t.Helper()
	connect := ""
	if address != "" {
		connect = "--connect-to ::" + address + ":"
	}
	p.StartPod(t, platform.ProbePod{Namespace: namespace, Name: name, Command: []string{
		"sh", "-c", fmt.Sprintf(
			`while :; do
  output=$(curl --insecure --fail --silent --show-error --max-time 2 --output /dev/null %s %q 2>&1)
  status=$?
  if [ "$status" -eq 0 ]; then echo ok
  else echo fail; printf 'curl exit=%%s: %%s\n' "$status" "$output"; fi
  sleep 0.2
done`,
			connect, url,
		),
	}})
	p.DeleteOnCleanup(t, "-n", namespace, "pod", name)
	// Cleanup runs in reverse order: capture the poller before DeleteOnCleanup removes it.
	t.Cleanup(func() {
		if t.Failed() {
			logs, err := p.Kubectl(context.WithoutCancel(t.Context()), "-n", namespace, "logs", name, "--timestamps")
			t.Logf("request history for %s:\n%s\n%v", name, logs, err)
		}
	})
	p.MustKubectl(t, "-n", namespace, "wait", "--for=condition=Ready", "pod/"+name, "--timeout=60s")
	var started corev1.Pod
	p.MustGet(t, &started, "-n", namespace, "pod", name)
	count := func() traffic {
		var current corev1.Pod
		p.MustGet(t, &current, "-n", namespace, "pod", name)
		if current.UID != started.UID || current.Status.Phase != corev1.PodRunning ||
			len(current.Status.ContainerStatuses) != 1 || current.Status.ContainerStatuses[0].RestartCount != 0 {
			t.Fatalf("poller %s changed identity or stopped: uid=%s phase=%s statuses=%+v", name,
				current.UID, current.Status.Phase, current.Status.ContainerStatuses)
		}
		logs := p.MustKubectl(t, "-n", namespace, "logs", name)
		var result traffic
		for line := range strings.SplitSeq(logs, "\n") {
			switch line {
			case "ok":
				result.success++
			case "fail":
				result.failures++
			}
		}
		return result
	}
	platform.Eventually(t, 2*time.Minute, name+" to serve requests", func(context.Context) error {
		if served := count().success; served < 10 {
			return fmt.Errorf("%d requests served", served)
		}
		return nil
	})
	warmUp := count()
	return func() traffic {
		current := count()
		return traffic{current.success - warmUp.success, current.failures - warmUp.failures}
	}
}

// gatewayIP is the gateway's cluster IP.
func gatewayIP(t *testing.T) string {
	t.Helper()
	gateway, err := p.GatewayService(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return serviceIP(t, p.Namespace, gateway)
}

func serviceIP(t *testing.T, namespace, service string) string {
	t.Helper()
	return strings.TrimSpace(p.MustKubectl(t, "-n", namespace, "get", "service", service,
		"-o", "jsonpath={.spec.clusterIP}"))
}
