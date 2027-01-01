package controller

import (
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	"k8s.io/utils/ptr"

	"github.com/team-loco/loco/internal/clip"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const replicaDetailBytes = 512

// exitSIGTERM is the exit code of a process that ended on SIGTERM.
const exitSIGTERM = 143

const (
	detailWaitingForReadiness = "waiting for readiness"
	detailNodeCannotStart     = "the replica's node could not start it"
	reasonContainerCreating   = "ContainerCreating"
	reasonPodInitializing     = "PodInitializing"
)

func replicaState(pod *corev1.Pod, events *podEvent, now time.Time) loco.ReplicaStatus {
	result := classifyReplica(pod, events, now)
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			result.Ready = condition.Status == corev1.ConditionTrue && pod.DeletionTimestamp == nil
		}
	}
	result.DeploymentID = deploymentID(pod.Spec.Containers)
	result.StartedAt = pod.CreationTimestamp.DeepCopy()
	if pod.Status.StartTime != nil {
		result.StartedAt = pod.Status.StartTime.DeepCopy()
	}
	result.LastExit = lastExit(pod)
	var livenessKill metav1.Time
	if events != nil {
		livenessKill = events.livenessKill
	}
	result.LastRestart = lastRestart(pod, livenessKill)
	result.Detail = clip.Bytes(result.Detail, replicaDetailBytes)
	return result
}

// deploymentID is the version the containers run, "" when they do not say.
func deploymentID(containers []corev1.Container) string {
	var id string
	for _, container := range containers {
		for _, env := range container.Env {
			if env.Name == envDeploymentID {
				id = env.Value
			}
		}
	}
	return id
}

// lastExit is the newest container termination the kubelet recorded for the pod.
func lastExit(pod *corev1.Pod) *loco.ReplicaExit {
	var newest *loco.ReplicaExit
	for _, status := range pod.Status.ContainerStatuses {
		for _, exit := range []*corev1.ContainerStateTerminated{
			status.LastTerminationState.Terminated,
			status.State.Terminated,
		} {
			if exit != nil && (newest == nil || exit.FinishedAt.After(newest.FinishedAt.Time)) {
				newest = &loco.ReplicaExit{Reason: exit.Reason, ExitCode: exit.ExitCode, FinishedAt: exit.FinishedAt}
			}
		}
	}
	return newest
}

func classifyReplica(pod *corev1.Pod, events *podEvent, now time.Time) loco.ReplicaStatus {
	result := loco.ReplicaStatus{State: loco.ReplicaUnknown, StateSince: pod.CreationTimestamp.DeepCopy()}
	for _, status := range pod.Status.ContainerStatuses {
		result.Restarts += status.RestartCount
	}
	if pod.DeletionTimestamp != nil {
		return shutdownOutcome(pod, now, result)
	}

	for _, status := range pod.Status.ContainerStatuses {
		waiting := status.State.Waiting
		if waiting != nil {
			if waitingProblemReason(waiting.Reason) != "" {
				result.State = loco.ReplicaFailing
				result.Detail = waiting.Reason + ": " + waiting.Message
				return result
			}
		}
		if status.State.Terminated != nil || waiting != nil && waiting.Reason == reasonCrashLoopBackOff {
			result.State = loco.ReplicaFailing
			return result
		}
	}
	scheduled := false
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled {
			scheduled = condition.Status == corev1.ConditionTrue
			if !scheduled {
				result.Detail = schedulingDetail(condition.Message)
				result.StateSince = condition.LastTransitionTime.DeepCopy()
			}
		}
	}
	if !scheduled {
		result.State = loco.ReplicaScheduling
		return result
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.State.Waiting != nil || status.State.Running != nil && !status.Ready {
			result.State = loco.ReplicaStarting
			if status.State.Waiting != nil {
				result.Detail = status.State.Waiting.Message
				reason := status.State.Waiting.Reason
				creating := reason == reasonContainerCreating || reason == reasonPodInitializing
				switch {
				case !creating || events == nil:
				case events.sandboxFailing(pod):
					result.Detail = events.startFailure
				case events.pull == pullReasonPulling:
					result.State = loco.ReplicaPulling
					result.StateSince = events.pulledAt.DeepCopy()
				}
			} else {
				result.StateSince = status.State.Running.StartedAt.DeepCopy()
				result.Detail = detailWaitingForReadiness
			}
			return result
		}
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			result.StateSince = condition.LastTransitionTime.DeepCopy()
			switch condition.Status {
			case corev1.ConditionTrue:
				result.State = loco.ReplicaServing
			case corev1.ConditionFalse:
				result.State = loco.ReplicaStarting
				result.Detail = detailWaitingForReadiness
			}
			return result
		}
	}
	result.Detail = string(pod.Status.Phase)
	if why := strings.TrimSpace(pod.Status.Reason + " " + pod.Status.Message); why != "" {
		result.Detail += ": " + why
	}
	return result
}

// rolloutAvailable counts a service's ready replicas, which its readiness probe gates, and a worker's available ones.
func rolloutAvailable(dep *appsv1ac.DeploymentApplyConfiguration, app *loco.Placement) bool {
	return rolloutCounted(dep, app, app.Spec.ServiceSpec.Deployment.Port != nil)
}

// rolloutSettled is whether every desired replica has stayed ready for minReadySeconds.
func rolloutSettled(dep *appsv1ac.DeploymentApplyConfiguration, app *loco.Placement) bool {
	return rolloutCounted(dep, app, false)
}

func rolloutCounted(dep *appsv1ac.DeploymentApplyConfiguration, app *loco.Placement, ready bool) bool {
	revision, ok := app.PlacementRevision()
	return ok && app.Status.ObservedPlacementRevision == revision &&
		deploymentReady(dep, ptr.Deref(dep.Spec.Replicas, 0), ready)
}

func shutdownOutcome(pod *corev1.Pod, now time.Time, result loco.ReplicaStatus) loco.ReplicaStatus {
	deadline := pod.DeletionTimestamp.Time
	grace := time.Duration(ptr.Deref(pod.DeletionGracePeriodSeconds, int64(0))) * time.Second
	request := deadline.Add(-grace)
	drainEnd := request
	drained := false
	for _, container := range pod.Spec.Containers {
		if container.Lifecycle != nil && container.Lifecycle.PreStop != nil &&
			container.Lifecycle.PreStop.Sleep != nil {
			drained = true
			end := request.Add(time.Duration(container.Lifecycle.PreStop.Sleep.Seconds) * time.Second)
			if end.After(drainEnd) {
				drainEnd = end
			}
		}
	}
	result.StateSince = new(metav1.NewTime(request))
	allTerminated := true
	for _, status := range pod.Status.ContainerStatuses {
		exit := status.State.Terminated
		if exit == nil {
			allTerminated = status.State.Running == nil && allTerminated
			continue
		}
		if exit.ExitCode == 137 && exit.Reason != reasonOOMKilled &&
			!exit.FinishedAt.Before(&metav1.Time{Time: deadline.Add(-time.Second)}) {
			result.State = loco.ReplicaKilled
			result.StateSince = exit.FinishedAt.DeepCopy()
			result.Detail = fmt.Sprintf("SIGKILL at the %.0f s grace limit", grace.Seconds())
			return result
		}
	}
	if allTerminated {
		result.State = loco.ReplicaStopped
		result.Detail = "no exit code seen"
		for _, status := range pod.Status.ContainerStatuses {
			exit := status.State.Terminated
			if exit == nil {
				continue
			}
			result.StateSince = exit.FinishedAt.DeepCopy()
			result.Detail = ""
			switch {
			case exit.ExitCode != 0 && exit.ExitCode != exitSIGTERM:
				result.Detail = fmt.Sprintf("exited with code %d", exit.ExitCode)
			case drained:
				result.Detail = "during the drain"
				if after := exit.FinishedAt.Sub(drainEnd); after >= 0 {
					result.Detail = fmt.Sprintf("%.0f s after the drain", after.Seconds())
				}
			}
			if exit.Reason == reasonOOMKilled {
				result.Detail = reasonOOMKilled
			}
		}
		return result
	}
	result.State = loco.ReplicaStopping
	end := deadline
	result.Detail = "SIGTERM sent"
	if now.Before(drainEnd) {
		end = drainEnd
		result.Detail = "draining"
	}
	result.StateDeadline = new(metav1.NewTime(end))
	return result
}
