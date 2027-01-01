package controller

import (
	"context"
	"fmt"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/internal/clip"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// stoppedRevision is the stop recorded for the Placement's current placement revision.
func stoppedRevision(app *loco.Placement) *loco.StoppedRevision {
	revision, ok := app.PlacementRevision()
	if !ok || app.Status.Rollout == nil || app.Status.Rollout.Stopped == nil ||
		app.Status.Rollout.Stopped.PlacementRevision != revision {
		return nil
	}
	return app.Status.Rollout.Stopped
}

// startupFailedRevision stops invalid image names before the deploy deadline.
func startupFailedRevision(current []observedReplica, revision int64, now time.Time) *loco.StoppedRevision {
	for _, replica := range current {
		for _, status := range replica.pod.Status.ContainerStatuses {
			waiting := status.State.Waiting
			if waiting == nil || waiting.Reason != reasonInvalidImageName {
				continue
			}
			return &loco.StoppedRevision{
				PlacementRevision: revision,
				Reason:            waitingProblemReason(waiting.Reason),
				Replica:           replica.status.Name,
				Detail:            clip.Bytes(fmt.Sprintf("%s: %s", waiting.Reason, waiting.Message), 1024),
				At:                metav1.NewTime(now),
			}
		}
	}
	return nil
}

// exhaustedRevision is the stop of the revision when one of its replicas restarted past its restart policy.
func exhaustedRevision(
	current []observedReplica,
	revision int64,
	policy loco.RestartPolicySpec,
	now time.Time,
) *loco.StoppedRevision {
	for _, replica := range current {
		status := replica.status
		if !restartsExhausted(status, policy) {
			continue
		}
		last := loco.ReplicaRestart{At: status.RestartsAt[len(status.RestartsAt)-1], Cause: loco.RestartExit}
		if status.LastRestart != nil {
			last = *status.LastRestart
		}
		restarts := int32(len(status.RestartsAt))
		cause, facts := restartProblemCause(&last, len(status.RestartsAt), policy)
		return &loco.StoppedRevision{
			PlacementRevision: revision,
			Reason:            loco.ProblemRestartsExhausted,
			Replica:           status.Name,
			Restarts:          restarts,
			LastRestart:       &last,
			Detail:            fullDiskCause(&replica.pod, cause),
			Facts:             facts,
			At:                metav1.NewTime(now),
		}
	}
	return nil
}

// timedOutRevision stops the revision when it is still not healthy at its deploy deadline. The
// detail carries the problem that held it back.
func timedOutRevision(
	revision int64,
	timeoutSeconds int32,
	problem *loco.Problem,
	now time.Time,
) *loco.StoppedRevision {
	detail := "not healthy within " + deployTimeout(timeoutSeconds)
	var facts loco.ProblemFacts
	if problem != nil {
		facts = problem.Facts
		if problem.Detail != "" {
			detail += ": " + problem.Detail
		}
	}
	return &loco.StoppedRevision{
		PlacementRevision: revision,
		Reason:            loco.ProblemDeployTimeout,
		Detail:            clip.Bytes(detail, 1024),
		Facts:             facts,
		At:                metav1.NewTime(now),
	}
}

// deployTimeout names a deploy timeout, as in "not healthy within 10 min".
func deployTimeout(seconds int32) string {
	if seconds%60 == 0 {
		return fmt.Sprintf("%d min", seconds/60)
	}
	return fmt.Sprintf("%d s", seconds)
}

// detailNothingServes ends the detail of a stopped version whose service has a volume.
const detailNothingServes = "nothing is serving, " +
	"because a version with a volume starts only after the previous version stopped"

const annotationDeploymentRevision = "deployment.kubernetes.io/revision"

// stoppedReplicaSets lists the Deployment's ReplicaSets of the stopped revision and the one that
// serves in its place: the newest ReplicaSet of another revision that still has replicas, else the
// proven revision's. The control plane releases a version's volume once a later revision is deployed, so
// from then on the deployed revision's ReplicaSet takes the place of a proven one that mounts a volume.
// It is nil when none exists.
func (r *PlacementReconciler) stoppedReplicaSets(
	ctx context.Context,
	namespace, name string,
	rollout *loco.RolloutStatus,
) ([]appsv1.ReplicaSet, *appsv1.ReplicaSet, error) {
	// The revisions this reconcile recorded must be seen, so the read skips the cache.
	sets, err := replicaSets(ctx, r.APIReader, namespace, name)
	if err != nil {
		return nil, nil, err
	}
	var current []appsv1.ReplicaSet
	var serving, provenSet, deployedSet *appsv1.ReplicaSet
	for i := range sets {
		set := &sets[i]
		switch setRevision := replicaSetRevision(set); {
		case setRevision == rollout.Stopped.PlacementRevision:
			current = append(current, *set)
		case ptr.Deref(set.Spec.Replicas, 0) > 0 &&
			(serving == nil || deploymentRevision(set) > deploymentRevision(serving)):
			serving = set
		case rollout.ProvenRevision != 0 && setRevision == rollout.ProvenRevision:
			provenSet = set
		case setRevision == rollout.DeployedRevision:
			deployedSet = set
		}
	}
	if serving != nil {
		return current, serving, nil
	}
	volumeReleased := provenSet != nil && mountsVolume(provenSet) &&
		rollout.DeployedRevision > rollout.ProvenRevision
	if volumeReleased {
		return current, deployedSet, nil
	}
	return current, provenSet, nil
}

func mountsVolume(set *appsv1.ReplicaSet) bool {
	return set.Spec.Template.Labels[locolabels.LabelVolumeID] != ""
}

func deploymentRevision(set *appsv1.ReplicaSet) int64 {
	revision, err := strconv.ParseInt(set.Annotations[annotationDeploymentRevision], 10, 64)
	if err != nil {
		return 0
	}
	return revision
}

// scale sets each ReplicaSet's desired replicas. With the stopped revision's ReplicaSets empty and
// the previous one scaled up, the paused Deployment has one active ReplicaSet, keeps it at the
// full count and leaves the empty ones alone.
func (r *PlacementReconciler) scale(ctx context.Context, sets []appsv1.ReplicaSet, replicas int32) error {
	for i := range sets {
		set := &sets[i]
		if ptr.Deref(set.Spec.Replicas, 0) == replicas {
			continue
		}
		patch := client.MergeFrom(set.DeepCopy())
		set.Spec.Replicas = new(replicas)
		if err := r.Patch(ctx, set, patch); err != nil {
			return fmt.Errorf("scale replica set %s/%s: %w", set.Namespace, set.Name, err)
		}
	}
	return nil
}
