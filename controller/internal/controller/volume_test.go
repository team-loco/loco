package controller

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func TestSchedulingDetailSaysWhatTheVolumeNeeds(t *testing.T) {
	const noCPU = "0/3 nodes are available: 3 Insufficient cpu."
	for message, want := range map[string]string{
		`0/3 nodes are available: persistentvolumeclaim "volume-a" not found.`:                 detailVolumeMissing,
		"0/3 nodes are available: pod has unbound immediate PersistentVolumeClaims. not found": detailVolumePending,
		"0/3 nodes are available: 1 node(s) unavailable due to PersistentVolumeClaim with ReadWriteOncePod access " +
			"mode already in-use by another pod, 2 node(s) didn't match PersistentVolume's node affinity.": detailVolumeInUse,
		"0/3 nodes are available: 3 node(s) did not have enough free storage.": detailVolumeNodeRoom,
		"0/3 nodes are available: 1 node(s) exceed max volume count, 2 node(s) didn't match " +
			"PersistentVolume's node affinity.": detailVolumeNodeSlots,
		"0/3 nodes are available: 1 Insufficient memory, 2 node(s) didn't match " +
			"PersistentVolume's node affinity.": detailVolumeNodeBusy,
		noCPU: noCPU,
	} {
		if got := schedulingDetail(message); got != want {
			t.Errorf("schedulingDetail(%q) = %q, want %q", message, got, want)
		}
	}
}

func TestWaitingForThePreviousReplicaIsAProblemOnceItsShutdownTimePassed(t *testing.T) {
	created := replicaTestNow
	pod := observationPod(created, false)
	pod.Status = corev1.PodStatus{Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
		LastTransitionTime: metav1.NewTime(created),
		Message: "0/2 nodes are available: 1 node(s) unavailable due to PersistentVolumeClaim with ReadWriteOncePod " +
			"access mode already in-use by another pod.",
	}}}
	r, app, dep := observationFixture(pod)
	next, err := r.observeReplicas(t.Context(), app, dep, created.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if problem := app.Status.Rollout.Problem; problem != nil {
		t.Fatalf("a replica that waits for the volume has the problem %+v", problem)
	}
	if allowed := created.Add(volumeReleaseTime); !next.at.Equal(allowed) {
		t.Fatalf("next observation at %s (%s), want %s", next.at, next.reason, allowed)
	}
	if _, err = r.observeReplicas(t.Context(), app, dep, next.at); err != nil {
		t.Fatal(err)
	}
	problem := app.Status.Rollout.Problem
	want := detailVolumeInUse + detailNodeDown
	if problem == nil || problem.Reason != loco.ProblemUnschedulable || problem.Detail != want {
		t.Fatalf("a replica that still waits for the volume has the problem %+v", problem)
	}
}

func TestAStoppedVersionSaysThatNothingServes(t *testing.T) {
	for cause, want := range map[string]string{
		"": "nothing is serving, because a version with a volume starts only after the previous version stopped",
		"not healthy within 10 min": "not healthy within 10 min; nothing is serving, because a version with a volume " +
			"starts only after the previous version stopped",
	} {
		rollout := &loco.RolloutStatus{Stopped: &loco.StoppedRevision{Detail: cause}}
		noteNothingServes(rollout, &loco.RolloutStatus{DeployedRevision: 1}, 2)
		if rollout.Stopped.Detail != want {
			t.Errorf("detail after %q = %q, want %q", cause, rollout.Stopped.Detail, want)
		}
	}
}

func TestGrowFailureReadsTheClaimsResizeStatus(t *testing.T) {
	failed := func(status corev1.ClaimResourceStatus, condition corev1.PersistentVolumeClaimConditionType) bool {
		_, failed := growFailure(&corev1.PersistentVolumeClaim{Status: corev1.PersistentVolumeClaimStatus{
			AllocatedResourceStatuses: map[corev1.ResourceName]corev1.ClaimResourceStatus{
				corev1.ResourceStorage: status,
			},
			Conditions: []corev1.PersistentVolumeClaimCondition{{Type: condition, Status: corev1.ConditionTrue}},
		}})
		return failed
	}
	if failed(corev1.PersistentVolumeClaimControllerResizeInProgress, corev1.PersistentVolumeClaimResizing) {
		t.Error("a disk that is growing reads as failed")
	}
	if !failed(corev1.PersistentVolumeClaimNodeResizeInfeasible, corev1.PersistentVolumeClaimResizing) ||
		!failed("", corev1.PersistentVolumeClaimControllerResizeError) {
		t.Error("a disk that cannot grow reads as growing")
	}
}
