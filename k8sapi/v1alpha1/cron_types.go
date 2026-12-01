package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// ResourceTypeCron is the Type of an Application that runs its container on a schedule.
const ResourceTypeCron = "CRON"

// CronSpec runs the container as one Kubernetes Job per scheduled tick or manual run.
type CronSpec struct {
	// +required
	Container ContainerSpec `json:"container"`

	// +required
	Resources ContainerResources `json:"resources"`

	// Schedule is a five-field cron expression or one of @yearly, @annually, @monthly, @weekly,
	// @daily, @midnight and @hourly.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Schedule string `json:"schedule"`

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

// The contract between the controller's cron Jobs and the agent that reports them.
const (
	// AnnotationCronMissedSavedThrough is the latest missed tick the control plane has saved.
	AnnotationCronMissedSavedThrough = "loco.io/missed-saved-through"
	// FinalizerCronRunReport holds a cron Job until the control plane has saved its result.
	FinalizerCronRunReport = "loco.io/run-report"
	// LabelCronRunID is the manual run a Job serves; scheduled Jobs have none.
	LabelCronRunID = "loco.io/run-id"
	// AnnotationCronScheduledAt is the RFC 3339 tick of a scheduled Job, or when a manual Job was claimed.
	AnnotationCronScheduledAt = "loco.io/scheduled-at"
	// AnnotationCronAttempts is the JSON list of CronAttempt the Job's ended pods recorded.
	AnnotationCronAttempts = "loco.io/attempts"
	// AnnotationCronOutcome is the Job's CronOutcome, set once the run is final.
	AnnotationCronOutcome = "loco.io/outcome"
	// AnnotationDeploymentID is the deployment whose version the Job runs.
	AnnotationDeploymentID = "loco.io/deployment-id"
)

// CronOutcome is how a cron run ended.
type CronOutcome string

const (
	CronSucceeded CronOutcome = "Succeeded"
	CronFailed    CronOutcome = "Failed"
	// CronTimedOut is a run stopped at its whole-run time limit.
	CronTimedOut CronOutcome = "TimedOut"
	// CronCanceled is a run the controller stopped on request or on the Application's deletion.
	CronCanceled CronOutcome = "Canceled"
)

// CronAttempt is one ended pod of a cron Job.
// +kubebuilder:object:generate=false
type CronAttempt struct {
	PodUID     string       `json:"podUid"`
	PodName    string       `json:"podName"`
	StartedAt  *metav1.Time `json:"startedAt,omitempty"`
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	ExitCode   *int32       `json:"exitCode,omitempty"`
	Reason     string       `json:"reason,omitempty"`
}

// CronMissedReason is why a scheduled tick started no run.
// +kubebuilder:validation:Enum=ClusterDown;StillRunning;Backlog;ScheduleChanged
type CronMissedReason string

const (
	// CronMissedClusterDown is a tick the controller reached too late to start.
	CronMissedClusterDown CronMissedReason = "ClusterDown"
	// CronMissedStillRunning is a tick that landed while another run of the job was active.
	CronMissedStillRunning CronMissedReason = "StillRunning"
	// CronMissedBacklog is a tick skipped while too many finished runs waited to be reported.
	CronMissedBacklog CronMissedReason = "Backlog"
	// CronMissedScheduleChanged is a tick of a schedule a newer one replaced before it ran.
	CronMissedScheduleChanged CronMissedReason = "ScheduleChanged"
)

// CronMissedTick is one scheduled tick that started no run.
type CronMissedTick struct {
	// +required
	At metav1.Time `json:"at"`
	// +required
	Reason CronMissedReason `json:"reason"`
	// BlockedBy is the Job of the run still going at a StillRunning tick.
	// +optional
	BlockedBy string `json:"blockedBy,omitempty"`
}

// CronRunRef names the one run of a cron job that holds the active claim.
type CronRunRef struct {
	// +required
	JobName string `json:"jobName"`
	// ScheduledAt is the tick of a scheduled run, or when the controller claimed a manual run.
	// +required
	ScheduledAt metav1.Time `json:"scheduledAt"`
	// RunID is the manual run the Job serves; empty for a scheduled run.
	// +optional
	RunID string `json:"runId,omitempty"`
}

// CronStatus is the controller's schedule cursor and run claim for a cron Application.
type CronStatus struct {
	// Schedule and TimeZone are the schedule LastTick belongs to.
	Schedule string `json:"schedule,omitempty"`
	TimeZone string `json:"timeZone,omitempty"`
	// LastTick is the newest tick the controller has handled, started or missed.
	LastTick *metav1.Time `json:"lastTick,omitempty"`
	// NextTick is the next scheduled tick; unset while suspended.
	NextTick *metav1.Time `json:"nextTick,omitempty"`
	// ActiveRun holds the one-run claim; a scheduled run whose ScheduledAt is after LastTick is still being created.
	ActiveRun *CronRunRef `json:"activeRun,omitempty"`
	// StartedManualRuns are the ManualRuns ids already turned into Jobs.
	// +listType=set
	StartedManualRuns []string `json:"startedManualRuns,omitempty"`
	// Missed holds the missed ticks the control plane has not acknowledged, oldest first.
	// +kubebuilder:validation:MaxItems=288
	Missed []CronMissedTick `json:"missed,omitempty"`
}
