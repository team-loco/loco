package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"time"
)

func controlPlaneSnapshot(objects []snapshotObject) {
	events := map[string]int{}
	for _, object := range objects {
		if object.Kind == "HelmRelease" {
			if object.Metadata.Namespace != "flux-system" || object.Metadata.Name != controlPlaneRelease {
				continue
			}
			for _, condition := range object.Status.Conditions {
				if condition.Type == snapshotReady && slices.Contains(snapshotConditionStatuses, condition.Status) {
					fmt.Printf("installation-e2e snapshot: control-plane HelmRelease/%s Ready=%s reason=%s\n",
						controlPlaneRelease, condition.Status, controlPlaneReason(condition.Reason))
				}
			}
		}
		if object.Metadata.Namespace != controlNamespace {
			continue
		}
		switch object.Kind {
		case snapshotPod:
			printControlPlanePod(object)
		case "Event":
			key := fmt.Sprintf("object=%q/%q reason=%s", object.InvolvedObject.Kind, object.InvolvedObject.Name,
				controlPlaneReason(object.Reason))
			count := object.Count
			if object.Series.Count > 0 {
				count = object.Series.Count
			}
			events[key] += max(1, count)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(events)) {
		fmt.Printf("installation-e2e snapshot: control-plane event %s count=%d\n", key, events[key])
	}
}

func printControlPlanePod(pod snapshotObject) {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == snapshotReady && condition.Status == snapshotTrue {
			return
		}
	}
	phase := snapshotUnknown
	if slices.Contains(snapshotPodPhases, pod.Status.Phase) {
		phase = pod.Status.Phase
	}
	fmt.Printf("installation-e2e snapshot: control-plane pod/%s phase=%s\n", pod.Metadata.Name, phase)
	for _, container := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		fmt.Printf(
			"installation-e2e snapshot: container=%q ready=%t restarts=%d waiting=%s terminated=%s exitCode=%d\n",
			container.Name,
			container.Ready,
			container.RestartCount,
			controlPlaneReason(container.State.Waiting.Reason),
			controlPlaneReason(container.State.Terminated.Reason),
			container.State.Terminated.ExitCode,
		)
	}
}

func controlPlaneReason(reason string) string {
	if snapshotReason.MatchString(reason) {
		return reason
	}
	return "unknown"
}

func (f *fixture) snapshotQuery(ctx context.Context, args ...string) []byte {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, kubectlExecutable, append([]string{"--kubeconfig", f.kubeconfig}, args...)...)
	cmd.Dir = f.root
	var output boundedOutput
	// kubectl warnings and errors can contain private data and are not JSON.
	cmd.Stdout, cmd.Stderr = &output, io.Discard
	if err := cmd.Run(); err != nil || output.exceeded {
		return nil
	}
	return output.Bytes()
}
