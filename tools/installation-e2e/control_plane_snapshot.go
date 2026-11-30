package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
)

const snapshotUnrecognized = "unknown"

var snapshotName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$`)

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
			key := fmt.Sprintf(
				"object=%q/%q reason=%s",
				controlPlaneReason(object.InvolvedObject.Kind),
				controlPlaneName(object.InvolvedObject.Name),
				controlPlaneReason(object.Reason),
			)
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
	if pod.Status.Phase == snapshotSucceeded {
		return
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == snapshotReady && condition.Status == snapshotTrue {
			return
		}
	}
	phase := snapshotUnknown
	if slices.Contains(snapshotPodPhases, pod.Status.Phase) {
		phase = pod.Status.Phase
	}
	fmt.Printf("installation-e2e snapshot: control-plane pod/%s phase=%s\n", controlPlaneName(pod.Metadata.Name), phase)
	for _, container := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		fmt.Printf(
			"installation-e2e snapshot: container=%q ready=%t restarts=%d waiting=%s",
			controlPlaneName(
				container.Name,
			),
			container.Ready,
			container.RestartCount,
			controlPlaneReason(container.State.Waiting.Reason),
		)
		if terminated := container.State.Terminated; terminated.Reason != "" {
			fmt.Printf(" terminated=%s exitCode=%d", controlPlaneReason(terminated.Reason), terminated.ExitCode)
		}
		if terminated := container.LastState.Terminated; terminated.Reason != "" {
			fmt.Printf(
				" previousTerminated=%s previousExitCode=%d",
				controlPlaneReason(terminated.Reason),
				terminated.ExitCode,
			)
		}
		fmt.Println()
	}
}

func controlPlaneReason(reason string) string {
	if snapshotReason.MatchString(reason) {
		return reason
	}
	return snapshotUnrecognized
}

func controlPlaneName(name string) string {
	if snapshotName.MatchString(name) {
		return name
	}
	return snapshotUnrecognized
}
