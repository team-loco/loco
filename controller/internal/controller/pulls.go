package controller

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/team-loco/loco/internal/clip"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	podKind           = "Pod"
	pullReasonPulling = "Pulling"
	pullReasonPulled  = "Pulled"
)

// kubeletLivenessKill is in the note of the Killing event the kubelet records before it restarts a container.
const kubeletLivenessKill = "failed liveness probe"

const (
	reasonUnhealthy = "Unhealthy"
	// kubeletReadinessFailed opens the note of the Unhealthy event the kubelet records for a failed readiness probe.
	kubeletReadinessFailed = "Readiness probe failed:"
)

// reasonSandboxFailed is the event the kubelet records each time a pod's sandbox does not start.
const reasonSandboxFailed = "FailedCreatePodSandBox"

const (
	reasonAttachFailed = "FailedAttachVolume"
	reasonMountFailed  = "FailedMount"
)

// startFailures says why a pod has no sandbox, by the event its node recorded. A pod whose volume is not
// attached or mounted has none either.
var startFailures = map[string]string{
	reasonSandboxFailed: detailNodeCannotStart,
	reasonAttachFailed:  detailVolumeNotOnNode,
	reasonMountFailed:   detailVolumeNotOnNode,
}

// maxSandboxNoteBytes bounds the text of a cached sandbox failure; the kubelet sends any length.
const maxSandboxNoteBytes = 256

// podEvent holds the newest image pull, liveness kill, readiness probe failure and sandbox failure the kubelet
// reported for a pod.
type podEvent struct {
	uid               types.UID
	pull              string
	pulledAt          metav1.Time
	livenessKill      metav1.Time
	readinessFailure  string
	readinessFailedAt metav1.Time
	sandboxFailedAt   metav1.Time
	// startFailure is the newest sandbox failure, from startFailures.
	startFailure string
}

type podEventKind int

const (
	podEventIgnored podEventKind = iota
	podEventPull
	podEventLivenessKill
	podEventReadinessFailure
	podEventSandboxFailure
)

// kindOfPodEvent is what a kubelet event tells about a replica; a failed pull is left to the
// container status, which reports it as ErrImagePull or ImagePullBackOff.
func kindOfPodEvent(e *eventsv1.Event) podEventKind {
	switch {
	case e.Regarding.Kind != podKind:
		return podEventIgnored
	case e.Reason == pullReasonPulling || e.Reason == pullReasonPulled:
		return podEventPull
	case e.Reason == reasonKilling && strings.Contains(e.Note, kubeletLivenessKill):
		return podEventLivenessKill
	case e.Reason == reasonUnhealthy && strings.HasPrefix(e.Note, kubeletReadinessFailed):
		return podEventReadinessFailure
	case startFailures[e.Reason] != "":
		return podEventSandboxFailure
	default:
		return podEventIgnored
	}
}

// trimPodEvent keeps only the fields the replica explanations read, since the cache holds the pod
// events of every namespace.
func trimPodEvent(obj any) (any, error) {
	e, ok := obj.(*eventsv1.Event)
	if !ok {
		return obj, nil
	}
	trimmed := &eventsv1.Event{Name: e.Name, Namespace: e.Namespace, ResourceVersion: e.ResourceVersion}
	if kindOfPodEvent(e) == podEventIgnored {
		return trimmed, nil
	}
	trimmed.CreationTimestamp, trimmed.Reason, trimmed.Note = e.CreationTimestamp, e.Reason, e.Note
	if kindOfPodEvent(e) == podEventSandboxFailure {
		// The clone frees the rest of the text.
		trimmed.Note = strings.Clone(clip.Bytes(e.Note, maxSandboxNoteBytes))
	}
	trimmed.Regarding = corev1.ObjectReference{Kind: e.Regarding.Kind, Name: e.Regarding.Name, UID: e.Regarding.UID}
	trimmed.EventTime, trimmed.DeprecatedLastTimestamp = e.EventTime, e.DeprecatedLastTimestamp
	if e.Series != nil {
		trimmed.Series = &eventsv1.EventSeries{LastObservedTime: e.Series.LastObservedTime}
	}
	return trimmed, nil
}

func (r *PlacementReconciler) placementForPodEvent(ctx context.Context, obj client.Object) []reconcile.Request {
	e, ok := obj.(*eventsv1.Event)
	if !ok {
		return nil
	}
	kind := kindOfPodEvent(e)
	if kind == podEventIgnored {
		return nil
	}
	r.podEventsMu.Lock()
	defer r.podEventsMu.Unlock()
	ns := &corev1.Namespace{}
	if err := r.Get(ctx, client.ObjectKey{Name: e.Namespace}, ns); err != nil {
		if !apierrors.IsNotFound(err) {
			slog.WarnContext(ctx, "failed to resolve pull event namespace", "namespace", e.Namespace, "error", err)
		}
		return nil
	}
	if !ns.DeletionTimestamp.IsZero() {
		return nil
	}
	pod := &corev1.Pod{}
	key := client.ObjectKey{Namespace: e.Namespace, Name: e.Regarding.Name}
	if err := r.Get(ctx, key, pod); err != nil {
		if !apierrors.IsNotFound(err) {
			slog.WarnContext(ctx, "failed to resolve pull event pod", "pod", key, "error", err)
		}
		return nil
	}
	if pod.UID != e.Regarding.UID {
		return nil
	}
	requests := placementForObject(ctx, pod)
	if len(requests) == 0 {
		return nil
	}
	at := eventTime(e)
	application := requests[0].NamespacedName
	events := r.podEvents[application]
	index := slices.IndexFunc(events, func(recorded podEvent) bool { return recorded.uid == pod.UID })
	recorded := podEvent{uid: pod.UID}
	if index >= 0 {
		recorded = events[index]
	}
	switch {
	case kind == podEventLivenessKill && at.After(recorded.livenessKill.Time):
		recorded.livenessKill = at
	case kind == podEventReadinessFailure && at.After(recorded.readinessFailedAt.Time):
		recorded.readinessFailure, recorded.readinessFailedAt = e.Note, at
	case kind == podEventSandboxFailure && at.After(recorded.sandboxFailedAt.Time):
		recorded.sandboxFailedAt, recorded.startFailure = at, startFailures[e.Reason]
		slog.WarnContext(ctx, "node could not start a replica", "pod", key, "node", pod.Spec.NodeName, "error", e.Note)
	case kind == podEventPull && at.After(recorded.pulledAt.Time):
		recorded.pull, recorded.pulledAt = e.Reason, at
	default:
		return nil
	}
	if r.podEvents == nil {
		r.podEvents = make(map[types.NamespacedName][]podEvent)
	}
	if index < 0 {
		r.podEvents[application] = append(events, recorded)
	} else {
		events[index] = recorded
	}
	return requests
}

// currentReadinessFailure is the newest readiness probe failure reported since the pod's containers last started.
func (e podEvent) currentReadinessFailure(pod *corev1.Pod) string {
	for _, status := range pod.Status.ContainerStatuses {
		if running := status.State.Running; running != nil && e.readinessFailedAt.Before(&running.StartedAt) {
			return ""
		}
	}
	return e.readinessFailure
}

// sandboxFailing is whether the pod's sandbox failed to start and has not run since. A later pull proves that it
// ran: Kubernetes 1.35 leaves PodReadyToStartContainers false until the pull ends.
func (e podEvent) sandboxFailing(pod *corev1.Pod) bool {
	if e.sandboxFailedAt.IsZero() || e.pulledAt.After(e.sandboxFailedAt.Time) {
		return false
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReadyToStartContainers {
			return condition.Status != corev1.ConditionTrue && !e.sandboxFailedAt.Before(&condition.LastTransitionTime)
		}
	}
	return true
}

func firstEventTime(e *eventsv1.Event) time.Time {
	for _, at := range []time.Time{e.EventTime.Time, e.DeprecatedFirstTimestamp.Time} {
		if !at.IsZero() {
			return at
		}
	}
	return e.CreationTimestamp.Time
}

func eventTime(e *eventsv1.Event) metav1.Time {
	at := e.EventTime.Time
	if e.Series != nil && e.Series.LastObservedTime.After(at) {
		at = e.Series.LastObservedTime.Time
	}
	if e.DeprecatedLastTimestamp.After(at) {
		at = e.DeprecatedLastTimestamp.Time
	}
	if at.IsZero() {
		at = e.CreationTimestamp.Time
	}
	return metav1.NewTime(at)
}

func (r *PlacementReconciler) listRolloutPods(
	ctx context.Context,
	app *loco.Placement,
) ([]corev1.Pod, map[types.UID]podEvent, error) {
	// Serialize the list with event updates so pruning cannot discard a newer observation.
	r.podEventsMu.Lock()
	defer r.podEventsMu.Unlock()
	var listed corev1.PodList
	if err := r.List(ctx, &listed, client.InNamespace(app.Namespace),
		client.MatchingLabels{labelApp: loco.PlacementName(app.Spec.ResourceID)}); err != nil {
		return nil, nil, fmt.Errorf("list rollout replicas: %w", err)
	}
	application := client.ObjectKeyFromObject(app)
	recorded := r.podEvents[application]
	events := make(map[types.UID]podEvent, len(listed.Items))
	listedUIDs := make(map[types.UID]bool, len(listed.Items))
	for _, pod := range listed.Items {
		listedUIDs[pod.UID] = true
	}
	recorded = slices.DeleteFunc(recorded, func(e podEvent) bool {
		if !listedUIDs[e.uid] {
			return true
		}
		events[e.uid] = e
		return false
	})
	if len(recorded) == 0 {
		delete(r.podEvents, application)
	} else {
		r.podEvents[application] = recorded
	}
	// A failed Pod of a Deployment was evicted; its ReplicaSet already runs a replacement.
	live := slices.DeleteFunc(listed.Items, func(pod corev1.Pod) bool { return pod.Status.Phase == corev1.PodFailed })
	return live, events, nil
}
