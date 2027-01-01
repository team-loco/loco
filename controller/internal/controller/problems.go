package controller

import (
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	reasonOOMKilled                  = "OOMKilled"
	reasonCreateContainerConfigError = "CreateContainerConfigError"
	reasonImagePullBackOff           = "ImagePullBackOff"
	reasonErrImagePull               = "ErrImagePull"
	reasonInvalidImageName           = "InvalidImageName"
	reasonCrashLoopBackOff           = "CrashLoopBackOff"
)

func replicaProblemReason(
	pod corev1.Pod,
	replica loco.ReplicaStatus,
	healthyAfter time.Duration,
	now time.Time,
) loco.ProblemReason {
	var best loco.ProblemReason
	found := func(reason loco.ProblemReason) {
		if best == "" || loco.ProblemHigherPriority(reason, best) {
			best = reason
		}
	}
	if at, unschedulable := unschedulableAt(pod); unschedulable && !now.Before(at) {
		found(loco.ProblemUnschedulable)
	}
	if restartedWithin(replica, healthyAfter, now) {
		found(loco.ProblemRestarting)
		if replica.LastRestart.Cause == loco.RestartOutOfMemory {
			found(loco.ProblemOutOfMemory)
		}
	}
	for _, status := range pod.Status.ContainerStatuses {
		if waiting := status.State.Waiting; waiting != nil {
			if reason := waitingProblemReason(waiting.Reason); reason != "" {
				found(reason)
			}
			if waiting.Reason == reasonCrashLoopBackOff {
				found(loco.ProblemRestarting)
			}
		}
		if exit := status.State.Terminated; exit != nil {
			found(loco.ProblemRestarting)
			if exit.Reason == reasonOOMKilled {
				found(loco.ProblemOutOfMemory)
			}
		}
		deadline := readinessFailureAt(pod, status)
		if !deadline.IsZero() && !now.Before(deadline) {
			found(loco.ProblemHealthCheckFailing)
		}
	}
	return best
}

// unschedulableAt is when a pod without a node is a problem: at once, or after volumeReleaseTime while the
// previous replica releases the volume. It is false for a pod the scheduler did not refuse.
func unschedulableAt(pod corev1.Pod) (time.Time, bool) {
	index := slices.IndexFunc(pod.Status.Conditions, refusedByScheduler)
	if index < 0 {
		return time.Time{}, false
	}
	condition := pod.Status.Conditions[index]
	at := condition.LastTransitionTime.Time
	if schedulingDetail(condition.Message) == detailVolumeInUse {
		at = at.Add(volumeReleaseTime)
	}
	return at, true
}

func refusedByScheduler(condition corev1.PodCondition) bool {
	notScheduled := condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse
	return notScheduled && condition.Reason == corev1.PodReasonUnschedulable
}

func waitingProblemReason(reason string) loco.ProblemReason {
	switch reason {
	case reasonCreateContainerConfigError:
		return loco.ProblemConfigError
	case reasonImagePullBackOff, reasonErrImagePull, reasonInvalidImageName:
		return loco.ProblemImagePullFailed
	default:
		return ""
	}
}

// startWindow is the least time to become ready without a liveness probe, as with the port check Loco adds.
const startWindow = 30 * time.Second

func readinessFailureAt(pod corev1.Pod, status corev1.ContainerStatus) time.Time {
	if status.Ready || status.State.Running == nil {
		return time.Time{}
	}
	if !ptr.Deref(status.Started, false) {
		return time.Time{}
	}
	startedAt := status.State.Running.StartedAt
	if startedAt.IsZero() {
		return time.Time{}
	}
	for _, container := range pod.Spec.Containers {
		probe := container.ReadinessProbe
		if container.Name != status.Name || probe == nil {
			continue
		}
		failing := time.Duration(probe.InitialDelaySeconds)*time.Second +
			time.Duration(probe.PeriodSeconds)*time.Duration(probe.FailureThreshold)*time.Second
		if container.LivenessProbe == nil {
			failing = max(startWindow, failing)
		}
		return startedAt.Add(failing)
	}
	return time.Time{}
}
