package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// +kubebuilder:validation:Enum=build_failed;apply_failed;reconcile_failed;unschedulable;image_pull_failed;config_error;restarting;restarts_exhausted;out_of_memory;health_check_failing;deploy_timeout;unclean_shutdown;bucket_full;org_storage_full
type ProblemReason string

const (
	ProblemBuildFailed        ProblemReason = "build_failed"
	ProblemApplyFailed        ProblemReason = "apply_failed"
	ProblemReconcileFailed    ProblemReason = "reconcile_failed"
	ProblemUnschedulable      ProblemReason = "unschedulable"
	ProblemImagePullFailed    ProblemReason = "image_pull_failed"
	ProblemConfigError        ProblemReason = "config_error"
	ProblemRestarting         ProblemReason = "restarting"
	ProblemRestartsExhausted  ProblemReason = "restarts_exhausted"
	ProblemOutOfMemory        ProblemReason = "out_of_memory"
	ProblemHealthCheckFailing ProblemReason = "health_check_failing"
	ProblemDeployTimeout      ProblemReason = "deploy_timeout"
	ProblemUncleanShutdown    ProblemReason = "unclean_shutdown"
	ProblemBucketFull         ProblemReason = "bucket_full"
	ProblemOrgStorageFull     ProblemReason = "org_storage_full"
)

// Problems are ordered from highest to lowest priority.
var problems = []struct {
	Reason  ProblemReason
	Message string
	// Warning marks a problem the placement keeps serving through.
	Warning bool
}{
	{ProblemBuildFailed, "The build failed.", false},
	{ProblemApplyFailed, "Loco could not apply the deployment to the cluster.", false},
	{ProblemReconcileFailed, "The controller could not reconcile the deployment resources.", false},
	{ProblemRestartsExhausted, "A replica restarted more often than its restart policy allows. " +
		"A new version that does this while it rolls out is stopped. Check its logs.", false},
	{ProblemDeployTimeout, "The new version did not become healthy within its deploy timeout, so Loco stopped it. " +
		"Check its replicas and logs, then redeploy.", false},
	{ProblemConfigError, "The service could not start with this image and its settings.", false},
	{ProblemImagePullFailed, "Loco could not pull the image. Check the image name and registry access.", false},
	{ProblemOutOfMemory, "The service ran out of memory. Increase its memory limit or reduce memory usage.", false},
	{ProblemRestarting, "A replica keeps restarting. Check its logs.", false},
	{ProblemUnschedulable, "The service cannot be scheduled. " +
		"Check the region's capacity and the service's resource requests.", false},
	{ProblemHealthCheckFailing, "The service is failing its health check, " +
		"or without one is not accepting connections on its port. " +
		"Check its port, health check settings and logs.", false},
	{ProblemUncleanShutdown, "A replica didn't stop after SIGTERM and was killed.", false},
	{ProblemBucketFull, "Writes are paused because the bucket is over its size limit. Reads, lists and " +
		"deletes still work, and writes resume a few minutes after deletes bring it back under the limit.", true},
	{ProblemOrgStorageFull, "Writes are paused because the organization's buckets together are over its bucket " +
		"storage limit. Reads, lists and deletes still work, and writes resume a few minutes after deletes in any " +
		"of its buckets bring the organization back under the limit, or a Loco administrator raises it.", true},
}

// ProblemFacts are the numbers a problem reports; a fact the problem does not have is unset.
type ProblemFacts struct {
	// ExitCode is how the replica's container last exited.
	ExitCode *int32 `json:"exitCode,omitempty"`
	// Restarts is the replica's restarts since it last stayed up for the health window.
	Restarts *int32 `json:"restarts,omitempty"`
	// MaxRestarts is the restarts the restart policy allows; unset without a limit.
	MaxRestarts *int32 `json:"maxRestarts,omitempty"`
}

type Problem struct {
	Reason  ProblemReason `json:"reason"`
	Replica string        `json:"replica,omitempty"`
	// Detail is the cause in plain words; the facts hold its numbers.
	// +kubebuilder:validation:MaxLength=1024
	Detail string       `json:"detail,omitempty"`
	Facts  ProblemFacts `json:"facts,omitzero"`
	Since  *metav1.Time `json:"since,omitempty"`
}

func ProblemMessage(reason ProblemReason) (string, bool) {
	for _, problem := range problems {
		if problem.Reason == reason {
			return problem.Message, true
		}
	}
	return "", false
}

// ProblemIsWarning returns false for an unknown reason.
func ProblemIsWarning(reason ProblemReason) bool {
	for _, problem := range problems {
		if problem.Reason == reason {
			return problem.Warning
		}
	}
	return false
}

// ProblemHigherPriority returns false if either reason is unknown.
func ProblemHigherPriority(a, b ProblemReason) bool {
	aPriority, bPriority := -1, -1
	for i, problem := range problems {
		if problem.Reason == a {
			aPriority = i
		}
		if problem.Reason == b {
			bPriority = i
		}
	}
	return aPriority >= 0 && bPriority >= 0 && aPriority < bPriority
}
