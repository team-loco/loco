package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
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

func TestAReplicaWhoseVolumeDoesNotAttachSaysSo(t *testing.T) {
	for reason, want := range map[string]string{
		reasonSandboxFailed: detailNodeCannotStart, reasonAttachFailed: detailVolumeNotOnNode,
		reasonMountFailed: detailVolumeNotOnNode,
	} {
		e := &eventsv1.Event{Reason: reason, Regarding: corev1.ObjectReference{Kind: podKind}}
		if kindOfPodEvent(e) != podEventSandboxFailure {
			t.Errorf("%s is not a start failure", reason)
		}
		if got := (podEvent{volumeFailed: volumeFailed(e)}).startFailure(); got != want {
			t.Errorf("%s: start failure %q, want %q", reason, got, want)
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
