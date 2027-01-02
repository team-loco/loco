package appwatch

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/agent/pkg/kube"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/contextcause"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

type Watcher struct {
	reader    client.Reader
	namespace string
	feed      *kube.Feed[*agentv1.PlacementStatus]
	missed    *kube.Feed[*agentv1.JobMissedReport]
	cache     *kube.Cache
	// backups is whether the cluster copies its volumes.
	backups bool
}

func Start(ctx context.Context, cfg *rest.Config, namespace string, backups bool) (*Watcher, error) {
	scheme, err := kube.NewScheme()
	if err != nil {
		return nil, err
	}
	reader, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("failed to create Kubernetes client: %w", err)
	}
	w := newWatcher(reader, namespace)
	w.backups = backups
	c, err := kube.StartCache(
		ctx,
		cfg,
		scheme,
		nil,
		&locoControllerV1.Placement{},
		w.observe,
		w.forget,
	)
	if err != nil {
		return nil, err
	}
	w.cache = c
	return w, nil
}

// Placements reads Placements from the watch's synced cache.
func (w *Watcher) Placements() client.Reader {
	return w.cache
}

// Wait blocks until ctx ends or the Placement watch stops for good, and returns why.
func (w *Watcher) Wait(ctx context.Context) error {
	return w.cache.Wait(ctx)
}

func newWatcher(reader client.Reader, namespace string) *Watcher {
	return &Watcher{
		reader:    reader,
		namespace: namespace,
		feed:      kube.NewFeed[*agentv1.PlacementStatus](),
		missed:    kube.NewFeed[*agentv1.JobMissedReport](),
	}
}

// WithInventory calls fn with the inventory while no status is forwarded, so the API never
// receives an inventory older than a status it already has.
func (w *Watcher) WithInventory(ctx context.Context, fn func(*agentv1.Inventory) error) error {
	return w.feed.Freeze(func() error {
		inventory, err := w.inventory(ctx)
		if err != nil {
			return err
		}
		return fn(inventory)
	})
}

// Forward sends later status changes to sink; Resend sends it the ones it lacks.
func (w *Watcher) Forward(sink func(*agentv1.PlacementStatus)) func() {
	return w.feed.Forward(sink)
}

// Resend forwards the newest status of each placement again.
func (w *Watcher) Resend(placementIDs []string) {
	for _, id := range placementIDs {
		w.feed.Resend(id)
	}
}

const inventoryPageSize = 500

// inventoryListTimeout bounds one inventory's paged Placement list and staging Secret list.
const inventoryListTimeout = 2 * time.Minute

type inventoryPlacement struct {
	id                string
	revision          int64
	envSecretName     string
	envSecretRevision int64
}

// inventory marks interrupted staging writes pending so the API retries the Apply.
func (w *Watcher) inventory(ctx context.Context) (*agentv1.Inventory, error) {
	ctx, cancel := contextcause.WithTimeout(ctx, inventoryListTimeout, "placement inventory listing")
	defer cancel()
	var placements []inventoryPlacement
	continuation := ""
	for {
		var apps locoControllerV1.PlacementList
		if err := w.reader.List(ctx, &apps,
			client.Limit(inventoryPageSize), client.Continue(continuation)); err != nil {
			return nil, fmt.Errorf("failed to list Placements: %w", err)
		}
		for i := range apps.Items {
			app := &apps.Items[i]
			placementID, revision, ok := app.Placement()
			if !ok {
				continue
			}
			placement := inventoryPlacement{id: placementID, revision: revision}
			if ref := app.Spec.EnvSecretRef(); ref != nil {
				placement.envSecretName = ref.Name
				placement.envSecretRevision = ref.Revision
			}
			placements = append(placements, placement)
		}
		continuation = apps.Continue
		if continuation == "" {
			break
		}
	}
	var secrets corev1.SecretList
	if err := w.reader.List(
		ctx,
		&secrets,
		client.InNamespace(w.namespace),
		client.HasLabels{locoControllerV1.KeyPlacementID},
	); err != nil {
		return nil, fmt.Errorf("list staged env Secrets: %w", err)
	}
	staged := make(map[string]int64, len(secrets.Items))
	for _, secret := range secrets.Items {
		if revision, ok := locoControllerV1.EnvSecretRevision(secret.Labels); ok {
			staged[secret.Name] = revision
		}
	}
	entries := make([]*agentv1.InventoryEntry, 0, len(placements))
	for _, placement := range placements {
		entries = append(entries, &agentv1.InventoryEntry{
			PlacementId: placement.id, Revision: placement.revision,
			EnvSecretPending:  !envSecretStaged(placement.envSecretName, placement.envSecretRevision, staged),
			StatusFingerprint: w.feed.Latest(placement.id).GetFingerprint(),
		})
	}
	return &agentv1.Inventory{Entries: entries}, nil
}

// volumeBackups is nil for a volume that a cluster without backups never copied, and for one whose files are still
// being restored: the first report tells the API that they are there.
func (w *Watcher) volumeBackups(app *locoControllerV1.Placement) *deploymentv1.VolumeBackups {
	if app.Spec.Type != locoControllerV1.ResourceTypeVolume || app.Restoring() {
		return nil
	}
	backups := app.Status.Backups
	if backups == nil {
		if !w.backups {
			return nil
		}
		backups = &locoControllerV1.VolumeBackupStatus{}
	}
	report := &deploymentv1.VolumeBackups{}
	for _, stored := range backups.Copies {
		report.Backups = append(report.Backups, &deploymentv1.VolumeBackup{
			Id: stored.ID, CreatedAt: timestamppb.New(stored.Time.Time), SizeBytes: stored.SizeBytes,
			Manual: stored.Manual,
		})
	}
	if failure := backups.Failure; failure != nil {
		report.Failure = &deploymentv1.VolumeBackupFailure{
			FailedAt: timestamppb.New(failure.Time.Time), Reason: failure.Reason,
		}
	}
	if running := backups.Running; running != nil && copying(running.Phase) {
		report.RunningSince = timestamppb.New(running.StartedAt.Time)
		report.RunningManual = running.RequestedAt != nil
	}
	return report
}

// copying is whether the running copy has yet to end up in the volume's list.
func copying(phase locoControllerV1.VolumeCopyPhase) bool {
	return phase == locoControllerV1.VolumeCopySnapshot || phase == locoControllerV1.VolumeCopyUpload
}

func envSecretStaged(name string, revision int64, staged map[string]int64) bool {
	if name == "" {
		return true
	}
	stagedRevision, ok := staged[name]
	return ok && stagedRevision == revision
}

// volumeSizeGiB is the size in whole gibibytes, rounded up, and nil without a size.
func volumeSizeGiB(size string) *int32 {
	quantity, err := resource.ParseQuantity(size)
	if err != nil {
		return nil
	}
	const bytesPerGiB = 1 << 30
	return new(int32((quantity.Value() + bytesPerGiB - 1) / bytesPerGiB))
}

func (w *Watcher) observe(app *locoControllerV1.Placement) {
	placementID, _, ok := app.Placement()
	if !ok {
		return
	}
	status := &agentv1.PlacementStatus{
		PlacementId:      placementID,
		DeploymentId:     app.Status.ObservedDeploymentID,
		ObservedRevision: app.Status.ObservedPlacementRevision,
		ReadyReplicas:    app.Status.ReadyReplicas,
	}
	if app.Spec.Type == locoControllerV1.ResourceTypeJob {
		status.Job = &agentv1.JobPlacementStatus{}
		if job := app.Status.Job; job != nil && job.NextTick != nil {
			status.Job.NextRunAt = timestamppb.New(job.NextTick.Time)
		}
		w.observeMissed(app)
	}
	status.VolumeBackups = w.volumeBackups(app)
	if backups := app.Status.Backups; backups != nil && backups.AnsweredAt != nil {
		status.VolumeBackupAnsweredAt = timestamppb.New(backups.AnsweredAt.Time)
	}
	status.VolumeSizeGib = volumeSizeGiB(app.Status.VolumeSize)
	if rollout := app.Status.Rollout; rollout != nil {
		status.DesiredReplicas = rollout.DesiredReplicas
		status.Available = rollout.Available
		status.Healthy = rollout.Healthy
		deployed := rollout.DeployedRevision
		status.Deployed = deployed != 0 && deployed == app.Status.ObservedPlacementRevision
		if rollout.HealthyAt != nil {
			status.HealthyAt = timestamppb.New(rollout.HealthyAt.Time)
		}
		if stopped := rollout.Stopped; stopped != nil {
			status.Stopped = &agentv1.StoppedRevision{
				PlacementRevision: stopped.PlacementRevision,
				Reason:            stopReason(stopped.Reason),
				ReplicaName:       stopped.Replica,
				Restarts:          stopped.Restarts,
				At:                timestamppb.New(stopped.At.Time),
				Rollout:           stopped.Rollout,
			}
			if stopped.LastRestart != nil {
				status.Stopped.LastRestart = replicaRestart(*stopped.LastRestart)
			}
		}
		for _, replica := range rollout.Replicas {
			report := &deploymentv1.Replica{
				Uid:               replica.UID,
				Name:              replica.Name,
				Node:              replica.Node,
				PlacementRevision: replica.PlacementRevision,
				DeploymentId:      replica.DeploymentID,
				Ready:             replica.Ready,
				State:             string(replica.State),
				Restarts:          replica.Restarts,
				Detail:            replica.Detail,
			}
			if policy := replica.RestartPolicy; policy != nil {
				report.FailurePolicy = &deploymentv1.FailurePolicy{
					RestartPolicy: restartPolicy(policy.Mode), MaxRestarts: policy.MaxRestarts,
				}
			}
			if replica.StartedAt != nil {
				report.StartedAt = timestamppb.New(replica.StartedAt.Time)
			}
			if exit := replica.LastExit; exit != nil {
				report.LastExit = &deploymentv1.ReplicaExit{Reason: exit.Reason, ExitCode: exit.ExitCode}
				if !exit.FinishedAt.IsZero() {
					report.LastExit.FinishedAt = timestamppb.New(exit.FinishedAt.Time)
				}
			}
			if replica.StateSince != nil {
				report.StateSince = timestamppb.New(replica.StateSince.Time)
			}
			if replica.StateDeadline != nil {
				report.StateDeadline = timestamppb.New(replica.StateDeadline.Time)
			}
			for _, at := range replica.RestartsAt {
				report.RestartsAt = append(report.RestartsAt, timestamppb.New(at.Time))
			}
			if replica.LastRestart != nil {
				report.LastRestart = replicaRestart(*replica.LastRestart)
			}
			status.Replicas = append(status.Replicas, report)
		}
		if problem := rollout.Problem; problem != nil {
			status.Problem = &agentv1.ProblemReport{
				Reason:      string(problem.Reason),
				ReplicaName: problem.Replica,
				Detail:      problem.Detail,
				Facts:       problemFacts(problem.Facts),
			}
			if problem.Since != nil {
				status.Problem.Since = timestamppb.New(problem.Since.Time)
			}
		}
	}
	status.Fingerprint = fingerprint(status)
	w.feed.Publish(placementID, status)
}

const fingerprintBytes = 8

// fingerprint is equal for equal statuses. Every field counts: each comes from the stored Placement, where the
// controller keeps the replicas in order, so a status read again after a restart has the same one.
func fingerprint(status *agentv1.PlacementStatus) []byte {
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(status)
	if err != nil {
		slog.Error("failed to fingerprint a placement status", "placement_id", status.GetPlacementId(), "error", err)
		return nil
	}
	sum := sha256.Sum256(encoded)
	return sum[:fingerprintBytes]
}

// problemFacts is a problem's numbers on the wire; nil when it has none.
func problemFacts(facts locoControllerV1.ProblemFacts) *deploymentv1.ProblemFacts {
	if facts == (locoControllerV1.ProblemFacts{}) {
		return nil
	}
	return &deploymentv1.ProblemFacts{
		ExitCode:    facts.ExitCode,
		Restarts:    facts.Restarts,
		MaxRestarts: facts.MaxRestarts,
	}
}

// stopReason maps the reason the controller stopped a revision to its proto value.
func stopReason(reason locoControllerV1.ProblemReason) agentv1.StopReason {
	switch reason {
	case locoControllerV1.ProblemRestartsExhausted:
		return agentv1.StopReason_STOP_REASON_RESTARTS_EXHAUSTED
	case locoControllerV1.ProblemImagePullFailed:
		return agentv1.StopReason_STOP_REASON_STARTUP_FAILED
	case locoControllerV1.ProblemDeployTimeout:
		return agentv1.StopReason_STOP_REASON_DEPLOY_TIMEOUT
	default:
		return agentv1.StopReason_STOP_REASON_UNSPECIFIED
	}
}

// restartPolicy maps a restart mode to its proto value, as api/pkg/servicedefaults does; update both together.
func restartPolicy(mode locoControllerV1.RestartMode) deploymentv1.RestartPolicy {
	switch mode {
	case locoControllerV1.RestartOnFailure:
		return deploymentv1.RestartPolicy_RESTART_POLICY_ON_FAILURE
	case locoControllerV1.RestartAlways:
		return deploymentv1.RestartPolicy_RESTART_POLICY_ALWAYS
	case locoControllerV1.RestartNever:
		return deploymentv1.RestartPolicy_RESTART_POLICY_NEVER
	default:
		return deploymentv1.RestartPolicy_RESTART_POLICY_UNSPECIFIED
	}
}

func replicaRestart(restart locoControllerV1.ReplicaRestart) *deploymentv1.ReplicaRestart {
	return &deploymentv1.ReplicaRestart{
		At:       timestamppb.New(restart.At.Time),
		Cause:    string(restart.Cause),
		ExitCode: restart.ExitCode,
	}
}

func (w *Watcher) forget(app *locoControllerV1.Placement) {
	placementID, _, ok := app.Placement()
	if !ok {
		return
	}
	w.feed.Forget(placementID)
	w.missed.Forget(placementID)
}
