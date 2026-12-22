package builds

import (
	"strings"
	"testing"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

func TestTruncateMessageStartsOnARuneBoundary(t *testing.T) {
	message := "€" + strings.Repeat("a", maxBuildMessageLength-1)

	got := truncateMessage(message)

	if !utf8.ValidString(got) {
		t.Fatalf("truncated message is not valid UTF-8: %q", got)
	}
	if want := "..." + strings.Repeat("a", maxBuildMessageLength-1); got != want {
		t.Fatalf("got %d bytes, want %d", len(got), len(want))
	}
}

func TestFailureMessageSaysWhenAStepRanOutOfMemory(t *testing.T) {
	for reason, want := range map[string]string{
		"OOMKilled":  "fetch step ran out of memory: source extracted",
		"StartError": "fetch step failed with exit code 137: source extracted",
		"Error":      "fetch step failed with exit code 137: source extracted",
	} {
		pod := &corev1.Pod{Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
			Name: buildContainerFetch,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				ExitCode: 137, Reason: reason, Message: "source extracted",
			}},
		}}}}
		if got := new(Reconciler).failureMessage(&batchv1.JobCondition{}, pod); got != want {
			t.Errorf("reason %s: got %q, want %q", reason, got, want)
		}
	}
}
