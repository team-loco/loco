package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"
)

func (f *fixture) controlPlaneSnapshot(ctx context.Context) {
	f.snapshotQuery(ctx, "-n", "flux-system", "get", "helmrelease", controlPlaneRelease,
		"-o=jsonpath={.status.conditions}")
	f.snapshotQuery(ctx, "-n", controlNamespace, "get", "events", "--sort-by=.metadata.creationTimestamp")
	data := f.snapshotQuery(ctx, "-n", controlNamespace, "get", "pods", "-o=json")
	var pods struct {
		Items []snapshotObject `json:"items"`
	}
	if err := json.Unmarshal(data, &pods); err != nil {
		fmt.Printf("installation-e2e snapshot: control-plane pod status unavailable: %v\n", err)
		return
	}
	for _, pod := range pods.Items {
		if pod.Status.Phase == snapshotSucceeded {
			continue
		}
		ready := false
		for _, condition := range pod.Status.Conditions {
			if condition.Type == snapshotReady && condition.Status == snapshotTrue {
				ready = true
			}
		}
		if ready {
			continue
		}
		status, err := json.Marshal(pod.Status)
		if err != nil {
			fmt.Printf("installation-e2e snapshot: pod/%s status unavailable: %v\n", pod.Metadata.Name, err)
			continue
		}
		fmt.Printf("installation-e2e snapshot: pod/%s status: %s\n", pod.Metadata.Name, status)
		for _, container := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
			if container.Ready {
				continue
			}
			if terminated := container.State.Terminated; terminated.Reason == "Completed" && terminated.ExitCode == 0 {
				continue
			}
			args := []string{"-n", controlNamespace, "logs", "pod/" + pod.Metadata.Name, "-c", container.Name,
				"--tail=200", "--limit-bytes=16384"}
			f.snapshotQuery(ctx, args...)
			if container.RestartCount > 0 {
				f.snapshotQuery(ctx, append(args, "--previous")...)
			}
		}
	}
}

func (f *fixture) snapshotQuery(ctx context.Context, args ...string) []byte {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, kubectlExecutable, append([]string{"--kubeconfig", f.kubeconfig}, args...)...)
	cmd.Dir = f.root
	var output boundedOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	data := output.Bytes()
	// Pod JSON stays private; only status fields are printed by the caller.
	if !slices.Contains(args, "-o=json") {
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		if len(lines) > 200 {
			lines = lines[len(lines)-200:]
		}
		fmt.Printf("installation-e2e snapshot: kubectl %s:\n%s\n", strings.Join(args, " "), strings.Join(lines, "\n"))
	}
	if err != nil || output.exceeded {
		fmt.Printf("installation-e2e snapshot: kubectl %s unavailable (output limit=%t): %v\n",
			strings.Join(args, " "), output.exceeded, err)
		return nil
	}
	return data
}
