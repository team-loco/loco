package v1alpha1

import (
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ResourceTypeJob is the Type of a Placement that runs its container to completion.
const ResourceTypeJob = "JOB"

// JobSpec runs the container as one Kubernetes Job per scheduled tick or manual run.
type JobSpec struct {
	// +required
	Container ContainerSpec `json:"container"`

	// +required
	Resources ContainerResources `json:"resources"`

	// Volume is the volume each run mounts.
	// +optional
	Volume *VolumeMount `json:"volume,omitempty"`

	// Schedule is a five-field cron expression or one of @yearly, @annually, @monthly, @weekly,
	// @daily, @midnight and @hourly. Empty runs only on request.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	Schedule string `json:"schedule,omitempty"`

	// TimeZone is the IANA zone the schedule is read in; empty means UTC.
	// +optional
	TimeZone string `json:"timeZone,omitempty"`

	// Suspend pauses the schedule: no scheduled run starts and no tick is recorded as missed; manual runs still start.
	// +optional
	Suspend bool `json:"suspend,omitzero"`

	// TimeoutSeconds bounds a whole run, retries included.
	// +required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=86400
	TimeoutSeconds int32 `json:"timeoutSeconds"`

	// Retries is how many more pods a failed run may start.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=5
	Retries int32 `json:"retries,omitzero"`

	// ManualRuns are the run ids the control plane wants started, oldest first.
	// +optional
	// +kubebuilder:validation:MaxItems=10
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=63
	// +listType=set
	ManualRuns []string `json:"manualRuns,omitempty"`

	// CancelRunIDs are the manual runs the control plane wants stopped, started or not.
	// +optional
	// +kubebuilder:validation:MaxItems=10
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=63
	// +listType=set
	CancelRunIDs []string `json:"cancelRunIds,omitempty"`

	// CancelJobUIDs are the Jobs whose runs the control plane wants stopped.
	// +optional
	// +kubebuilder:validation:MaxItems=20
	// +kubebuilder:validation:items:MinLength=1
	// +listType=set
	CancelJobUIDs []string `json:"cancelJobUids,omitempty"`
}

// Manual reports whether runs start only on request.
func (spec *JobSpec) Manual() bool {
	return spec.Schedule == ""
}

// The contract between the controller's run Jobs and the agent that reports them.
const (
	// AnnotationJobMissedSavedThrough is the latest missed tick the control plane has saved.
	AnnotationJobMissedSavedThrough = "loco.io/job-missed-saved-through"
	// FinalizerJobRunReport holds a run Job until the control plane has saved its result.
	FinalizerJobRunReport = "loco.io/job-run-report"
	// LabelJobRunID is the run a Job serves, on the Job and its pods; telemetry stores it as loco.run.id.
	LabelJobRunID = "loco.io/job-run-id"
	// AnnotationJobTrigger is the JobTrigger that started the Job's run.
	AnnotationJobTrigger = "loco.io/job-trigger"
	// AnnotationJobScheduledAt is the RFC 3339 tick of a scheduled Job, or when a manual Job was claimed.
	AnnotationJobScheduledAt = "loco.io/job-scheduled-at"
	// AnnotationJobAttempts is the JSON list of JobAttempt the Job's ended pods recorded.
	AnnotationJobAttempts = "loco.io/job-attempts"
	// AnnotationJobOutcome is the Job's JobOutcome, set once the run is final.
	AnnotationJobOutcome = "loco.io/job-outcome"
	// AnnotationDeploymentID is the deployment whose version the Job runs.
	AnnotationDeploymentID = "loco.io/deployment-id"
)

// JobTrigger is what started a run.
// +kubebuilder:validation:Enum=Schedule;Manual
type JobTrigger string

const (
	// JobTriggerSchedule is a run a scheduled tick started; the controller mints its run id.
	JobTriggerSchedule JobTrigger = "Schedule"
	// JobTriggerManual is a run the control plane requested through ManualRuns, under its id.
	JobTriggerManual JobTrigger = "Manual"
)

// JobOutcome is how a job run ended.
type JobOutcome string

const (
	JobSucceeded JobOutcome = "Succeeded"
	JobFailed    JobOutcome = "Failed"
	// JobTimedOut is a run stopped at its whole-run time limit.
	JobTimedOut JobOutcome = "TimedOut"
	// JobCanceled is a run the controller stopped on request, or a Job deleted before its run ended.
	JobCanceled JobOutcome = "Canceled"
)

// RunJobOutcome reads a run Job's terminal condition; a canceled Job without one ends canceled.
func RunJobOutcome(job *batchv1.Job, canceled bool) JobOutcome {
	for _, condition := range job.Status.Conditions {
		if condition.Status != corev1.ConditionTrue {
			continue
		}
		switch condition.Type {
		case batchv1.JobComplete:
			return JobSucceeded
		case batchv1.JobFailed:
			if condition.Reason == batchv1.JobReasonDeadlineExceeded {
				return JobTimedOut
			}
			return JobFailed
		}
	}
	if canceled {
		return JobCanceled
	}
	return ""
}

// JobAttempt is one ended pod of a run Job.
// +kubebuilder:object:generate=false
type JobAttempt struct {
	PodUID     string       `json:"podUid"`
	PodName    string       `json:"podName"`
	StartedAt  *metav1.Time `json:"startedAt,omitempty"`
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	ExitCode   *int32       `json:"exitCode,omitempty"`
	Reason     string       `json:"reason,omitempty"`
}

// JobMissedReason is why a scheduled tick started no run.
// +kubebuilder:validation:Enum=ClusterDown;StillRunning;Backlog;ScheduleChanged
type JobMissedReason string

const (
	// JobMissedClusterDown is a tick the controller reached too late to start.
	JobMissedClusterDown JobMissedReason = "ClusterDown"
	// JobMissedStillRunning is a tick that landed while another run of the job was active.
	JobMissedStillRunning JobMissedReason = "StillRunning"
	// JobMissedBacklog is a tick skipped while too many finished runs waited to be reported.
	JobMissedBacklog JobMissedReason = "Backlog"
	// JobMissedScheduleChanged is a tick of a schedule a newer one replaced before it ran.
	JobMissedScheduleChanged JobMissedReason = "ScheduleChanged"
)

// JobMissedTick is one scheduled tick that started no run.
type JobMissedTick struct {
	// +required
	At metav1.Time `json:"at"`
	// +required
	Reason JobMissedReason `json:"reason"`
	// BlockedBy is the Job of the run still going at a StillRunning tick.
	// +optional
	BlockedBy string `json:"blockedBy,omitempty"`
}

// JobRunRef names the one run of a job that holds the active claim.
type JobRunRef struct {
	// +required
	JobName string `json:"jobName"`
	// ScheduledAt is the tick of a scheduled run, or when the controller claimed a manual run.
	// +required
	ScheduledAt metav1.Time `json:"scheduledAt"`
	// RunID is the run the Job serves: a ManualRuns id, or one the controller minted for a tick.
	// +required
	RunID string `json:"runId"`
	// +required
	Trigger JobTrigger `json:"trigger"`
}

// RequestedManually reports whether the run is one the control plane requested.
func (ref *JobRunRef) RequestedManually() bool {
	return ref.Trigger == JobTriggerManual
}

// JobStatus is the controller's schedule cursor and run claim for a job Placement.
type JobStatus struct {
	// Schedule and TimeZone are the schedule LastTick belongs to.
	Schedule string `json:"schedule,omitempty"`
	TimeZone string `json:"timeZone,omitempty"`
	// LastTick is the newest tick the controller has handled, started or missed.
	LastTick *metav1.Time `json:"lastTick,omitempty"`
	// NextTick is the next scheduled tick; unset while suspended.
	NextTick *metav1.Time `json:"nextTick,omitempty"`
	// ActiveRun holds the one-run claim; a scheduled run whose ScheduledAt is after LastTick is still being created.
	ActiveRun *JobRunRef `json:"activeRun,omitempty"`
	// StartedManualRuns are the ManualRuns ids already turned into Jobs.
	// +listType=set
	StartedManualRuns []string `json:"startedManualRuns,omitempty"`
	// Missed holds the missed ticks the control plane has not acknowledged, oldest first.
	// +kubebuilder:validation:MaxItems=288
	Missed []JobMissedTick `json:"missed,omitempty"`
}
