package appwatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/team-loco/loco/agent/pkg/applier"
	"github.com/team-loco/loco/agent/pkg/kube"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testAgentNamespace = "loco-system"
	testNamespace      = "loco-ws-env-test"
	testPlacementID    = "p1"
	testResourceID     = "abc"
	testPort           = 8080
)

var errAgentCrashed = errors.New("agent stopped between the Placement and the Secret write")

func app(name, placementID, revision string) *locoControllerV1.Placement {
	annotations := map[string]string{}
	if placementID != "" {
		annotations[locoControllerV1.KeyPlacementID] = placementID
		annotations[locoControllerV1.KeyPlacementRevision] = revision
	}
	observed, err := strconv.ParseInt(revision, 10, 64)
	if err != nil {
		observed = 0
	}
	return &locoControllerV1.Placement{
		Name: name, Namespace: testNamespace, Annotations: annotations,
		Spec:   locoControllerV1.PlacementSpec{PlacementID: placementID},
		Status: locoControllerV1.PlacementStatus{ObservedPlacementRevision: observed},
	}
}

func TestStatusReportsTheRevisionTheControllerObserved(t *testing.T) {
	const observedID = "observed-a"
	w := newWatcher(nil, testAgentNamespace)
	lagging := app("resource-a", "p1", "5")
	lagging.Spec.DeploymentID = "desired-b"
	lagging.Spec.ServiceSpec = &locoControllerV1.ServiceSpec{
		RestartPolicy: locoControllerV1.RestartPolicySpec{Mode: locoControllerV1.RestartOnFailure, MaxRestarts: 7},
	}
	lagging.Status.ObservedPlacementRevision = 4
	lagging.Status.ObservedDeploymentID = observedID
	lagging.Status.Rollout = &locoControllerV1.RolloutStatus{
		Replicas: []locoControllerV1.ReplicaStatus{{
			UID: "replica-a", DeploymentID: observedID, PlacementRevision: 4,
			RestartPolicy: &locoControllerV1.RestartPolicySpec{Mode: locoControllerV1.RestartOnFailure, MaxRestarts: 3},
		}},
	}

	var got []*agentv1.PlacementStatus
	w.feed.Attach(func(s *agentv1.PlacementStatus) { got = append(got, s) })
	w.observe(lagging)
	if len(got) != 1 || got[0].GetObservedRevision() != 4 {
		t.Fatalf("statuses = %v, want observed revision 4", got)
	}
	if got[0].GetDeploymentId() != observedID || got[0].GetReplicas()[0].GetFailurePolicy().GetMaxRestarts() != 3 {
		t.Fatalf("desired deployment policy replaced the observed context: %v", got[0])
	}
}

func TestStatusReportsAVolumesBackups(t *testing.T) {
	w := newWatcher(nil, testAgentNamespace)
	at := metav1.NewTime(time.Date(2027, time.January, 4, 3, 30, 0, 0, time.UTC))
	volume := app("resource-v", "p1", "1")
	volume.Spec.Type = locoControllerV1.ResourceTypeVolume
	volume.Status.Backups = &locoControllerV1.VolumeBackupStatus{
		Copies: []locoControllerV1.VolumeCopy{
			{ID: "older", Time: at, SizeBytes: 1},
			{ID: "newer", Time: at, SizeBytes: 2, Manual: true},
		},
		Failure: &locoControllerV1.VolumeBackupFailure{Time: at, Reason: "full"},
		Running: &locoControllerV1.RunningVolumeCopy{
			Phase: locoControllerV1.VolumeCopyUpload, StartedAt: at, RequestedAt: &metav1.MicroTime{Time: at.Time},
		},
	}
	var got []*agentv1.PlacementStatus
	w.feed.Attach(func(status *agentv1.PlacementStatus) { got = append(got, status) })
	w.observe(volume)
	when := timestamppb.New(at.Time)
	want := &deploymentv1.VolumeBackups{
		Backups: []*deploymentv1.VolumeBackup{
			{Id: "older", CreatedAt: when, SizeBytes: 1}, {Id: "newer", CreatedAt: when, SizeBytes: 2, Manual: true},
		},
		Failure:      &deploymentv1.VolumeBackupFailure{FailedAt: when, Reason: "full"},
		RunningSince: when, RunningManual: true,
	}
	if len(got) != 1 || !proto.Equal(got[0].GetVolumeBackups(), want) {
		t.Fatalf("statuses = %v, want the backups %v", got, want)
	}
	if answered := got[0].GetVolumeBackupAnsweredAt(); answered != nil {
		t.Fatalf("answered = %v while the backup is being made", answered)
	}
	answeredAt := metav1.NewMicroTime(at.Add(time.Microsecond))
	volume.Status.Backups.AnsweredAt = &answeredAt
	volume.Status.Backups.Running.Phase = locoControllerV1.VolumeCopyPrune
	w.observe(volume)
	if len(got) != 2 || !got[1].GetVolumeBackupAnsweredAt().AsTime().Equal(answeredAt.Time) {
		t.Fatalf("statuses = %v, want the answered request %s", got, answeredAt)
	}
	if got[1].GetVolumeBackups().GetRunningSince() != nil {
		t.Fatalf("statuses = %v, want no running copy once it is in the list", got)
	}
}

func TestAVolumeWithoutCopiesReportsWhatIsKnown(t *testing.T) {
	restore := &locoControllerV1.VolumeSpec{RestoreFrom: &locoControllerV1.VolumeRestoreSource{}}
	for name, test := range map[string]struct {
		backups bool
		spec    *locoControllerV1.VolumeSpec
		status  *locoControllerV1.VolumeBackupStatus
		want    *deploymentv1.VolumeBackups
	}{
		"a region without backups": {false, &locoControllerV1.VolumeSpec{}, nil, nil},
		"a new volume":             {true, &locoControllerV1.VolumeSpec{}, nil, &deploymentv1.VolumeBackups{}},
		"a running restore":        {true, restore, &locoControllerV1.VolumeBackupStatus{}, nil},
		"a finished restore": {
			true, restore, &locoControllerV1.VolumeBackupStatus{Restored: true}, &deploymentv1.VolumeBackups{},
		},
	} {
		w := newWatcher(nil, testAgentNamespace)
		w.backups = test.backups
		volume := app("resource-v", "p1", "1")
		volume.Spec.Type, volume.Spec.VolumeSpec = locoControllerV1.ResourceTypeVolume, test.spec
		volume.Status.Backups = test.status
		if got := w.volumeBackups(volume); (got == nil) != (test.want == nil) || !proto.Equal(got, test.want) {
			t.Errorf("%s reports %v, want %v", name, got, test.want)
		}
	}
}

func TestStatusForwardsReadyReplicaChanges(t *testing.T) {
	w := newWatcher(nil, testAgentNamespace)
	application := app("resource-a", "p1", "5")
	application.Status.ReadyReplicas = 1
	var got []*agentv1.PlacementStatus
	w.feed.Attach(func(status *agentv1.PlacementStatus) { got = append(got, status) })
	w.observe(application)
	application.Status.ReadyReplicas = 2
	w.observe(application)
	w.observe(application)
	application.Status.ReadyReplicas = 0
	w.observe(application)
	if len(got) != 3 {
		t.Fatalf("statuses = %v, want three replica changes", got)
	}
	for index, count := range []int32{1, 2, 0} {
		if got[index].GetReadyReplicas() != count {
			t.Errorf("status = %v, want %d ready replicas", got[index], count)
		}
	}
}

func TestInventorySkipsPlacementsWithoutPlacement(t *testing.T) {
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(
			app("resource-a", "p1", "4"),
			app("resource-b", "", ""),
		).
		Build()

	inventory, err := newWatcher(c, testAgentNamespace).inventory(context.Background())
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	entries := inventory.GetEntries()
	if len(entries) != 1 || entries[0].GetPlacementId() != "p1" || entries[0].GetRevision() != 4 {
		t.Fatalf("entries = %v, want p1 at revision 4", entries)
	}
}

func TestStatusIsForwardedOnlyWhenItChanges(t *testing.T) {
	w := newWatcher(nil, testAgentNamespace)
	w.observe(app("resource-a", "p1", "2"))

	var got []*agentv1.PlacementStatus
	detach := w.feed.Attach(func(s *agentv1.PlacementStatus) { got = append(got, s) })
	if len(got) != 1 || got[0].GetAvailable() || got[0].GetObservedRevision() != 2 {
		t.Fatalf("attach replay = %v", got)
	}

	w.observe(app("resource-a", "p1", "2"))
	available := app("resource-a", "p1", "2")
	available.Status.Rollout = &locoControllerV1.RolloutStatus{Available: true}
	w.observe(available)
	if len(got) != 2 || !got[1].GetAvailable() {
		t.Fatalf("statuses = %v, want one more, ready", got)
	}

	detach()
	w.observe(app("resource-a", "p1", "3"))
	if len(got) != 2 {
		t.Fatal("status forwarded after detach")
	}

	deleted := app("resource-a", "p1", "3")
	w.forget(deleted)
	var replay []*agentv1.PlacementStatus
	w.feed.Attach(func(s *agentv1.PlacementStatus) { replay = append(replay, s) })
	if len(replay) != 0 {
		t.Fatalf("deleted Placement still replayed: %v", replay)
	}
}

// Every restart of the agent reads the same Placement again, and the API must not take its status for a new one.
func TestAStatusKeepsItsFingerprintAcrossAgents(t *testing.T) {
	serving := func(ready bool) *locoControllerV1.Placement {
		placement := app("resource-a", "p1", "2")
		placement.Status.Rollout = &locoControllerV1.RolloutStatus{
			Available: ready, DesiredReplicas: 2,
			Replicas: []locoControllerV1.ReplicaStatus{
				{UID: "a", Name: "web-a", Ready: true, StartedAt: new(metav1.Unix(1000, 0))},
				{UID: "b", Name: "web-b", Ready: ready, StartedAt: new(metav1.Unix(2000, 0))},
			},
		}
		return placement
	}
	fingerprint := func(placement *locoControllerV1.Placement) []byte {
		w := newWatcher(nil, testAgentNamespace)
		w.observe(placement)
		return w.feed.Latest("p1").GetFingerprint()
	}
	first := fingerprint(serving(true))
	if len(first) != fingerprintBytes || !bytes.Equal(first, fingerprint(serving(true))) {
		t.Errorf("fingerprint %x differs between two agents that read the same Placement", first)
	}
	if bytes.Equal(first, fingerprint(serving(false))) {
		t.Errorf("fingerprint %x is the same after a replica stopped being ready", first)
	}
}

func envSecretPlacement(t *testing.T, revision int64) applier.Placement {
	t.Helper()
	spec := &locoControllerV1.PlacementSpec{
		Type:          "SERVICE",
		ResourceID:    testResourceID,
		EnvironmentID: "env-test",
		ServiceSpec: &locoControllerV1.ServiceSpec{
			Deployment: &locoControllerV1.ServiceDeploymentSpec{
				Platform: "linux/amd64",
				Image:    "ghcr.io/team-loco/app:v1",
				Port:     new(int32(testPort)),
			},
		},
	}
	payload, err := json.Marshal(locoControllerV1.PlacementPayload{AppSpec: spec})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return applier.Placement{
		ID:          testPlacementID,
		Revision:    revision,
		ResourceID:  testResourceID,
		Application: payload,
		EnvSecret: &applier.EnvSecret{
			Revision: revision,
			Data:     map[string][]byte{"DATABASE_URL": []byte("postgres://db")},
		},
	}
}

type crashBeforeSecretWrite struct {
	crashed bool
}

func (c *crashBeforeSecretWrite) funcs() interceptor.Funcs {
	return interceptor.Funcs{
		Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, isSecret := obj.(*corev1.Secret); isSecret && !c.crashed {
				c.crashed = true
				return errAgentCrashed
			}
			return cl.Create(ctx, obj, opts...)
		},
	}
}

func newCrashingCluster(t *testing.T) (*applier.Applier, *Watcher) {
	t.Helper()
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	crash := &crashBeforeSecretWrite{}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithInterceptorFuncs(crash.funcs()).
		Build()
	return applier.NewWithClient(c, "loco-system", testNamespace, nil), newWatcher(c, testAgentNamespace)
}

func singleEntry(t *testing.T, watcher *Watcher) *agentv1.InventoryEntry {
	t.Helper()
	inventory, err := watcher.inventory(context.Background())
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	entries := inventory.GetEntries()
	if len(entries) != 1 || entries[0].GetPlacementId() != testPlacementID {
		t.Fatalf("entries = %v, want one for %s", entries, testPlacementID)
	}
	return entries[0]
}

func TestInventoryMarksAPlacementPendingUntilItsEnvSecretIsWritten(t *testing.T) {
	ctx := context.Background()
	applied, watcher := newCrashingCluster(t)

	err := applied.ApplyPlacement(ctx, envSecretPlacement(t, 1))
	if !errors.Is(err, errAgentCrashed) {
		t.Fatalf("apply = %v, want the crash between the Placement and the Secret write", err)
	}
	if entry := singleEntry(t, watcher); entry.GetRevision() != 1 || !entry.GetEnvSecretPending() {
		t.Fatalf("entry = %v, want revision 1 with the env Secret pending", entry)
	}

	if applyErr := applied.ApplyPlacement(ctx, envSecretPlacement(t, 1)); applyErr != nil {
		t.Fatalf("resent apply: %v", applyErr)
	}
	if entry := singleEntry(t, watcher); entry.GetRevision() != 1 || entry.GetEnvSecretPending() {
		t.Fatalf("entry = %v, want revision 1 complete", entry)
	}
}

func TestAPendingPlacementAheadOfARestoredDatabaseConverges(t *testing.T) {
	ctx := context.Background()
	applied, watcher := newCrashingCluster(t)

	err := applied.ApplyPlacement(ctx, envSecretPlacement(t, 5))
	if !errors.Is(err, errAgentCrashed) {
		t.Fatalf("apply = %v, want the crash between the Placement and the Secret write", err)
	}
	entry := singleEntry(t, watcher)
	if entry.GetRevision() != 5 || !entry.GetEnvSecretPending() {
		t.Fatalf("entry = %v, want revision 5 with the env Secret pending, so the API can advance past it", entry)
	}

	restored := applied.ApplyPlacement(ctx, envSecretPlacement(t, 1))
	if !errors.Is(restored, applier.ErrStaleRevision) {
		t.Fatalf("apply at the restored revision = %v, want ErrStaleRevision", restored)
	}

	advanced := entry.GetRevision() + 1
	if applyErr := applied.ApplyPlacement(ctx, envSecretPlacement(t, advanced)); applyErr != nil {
		t.Fatalf("apply past the cluster revision: %v", applyErr)
	}
	if entry = singleEntry(t, watcher); entry.GetRevision() != advanced || entry.GetEnvSecretPending() {
		t.Fatalf("entry = %v, want revision %d complete", entry, advanced)
	}
}

func TestInventoryMarksAPlacementPendingWhileItsEnvSecretHasAnotherRevision(t *testing.T) {
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	referencing := app("resource-a", testPlacementID, "3")
	referencing.Spec.ResourceID = "a"
	ref := &locoControllerV1.EnvSecretRef{
		Name:     locoControllerV1.StagedEnvSecretName(testPlacementID),
		Revision: 3,
	}
	deployment := &locoControllerV1.ServiceDeploymentSpec{Platform: "linux/amd64", EnvSecretRef: ref}
	referencing.Spec.Type = locoControllerV1.ResourceTypeService
	referencing.Spec.ServiceSpec = &locoControllerV1.ServiceSpec{Deployment: deployment}
	staged := &corev1.Secret{
		Name:      locoControllerV1.StagedEnvSecretName(testPlacementID),
		Namespace: testAgentNamespace,
		Labels: map[string]string{
			locoControllerV1.KeyPlacementID:       testPlacementID,
			locoControllerV1.KeyPlacementRevision: "4",
		},
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(referencing, staged).
		Build()

	entry := singleEntry(t, newWatcher(c, testAgentNamespace))
	if entry.GetRevision() != 3 || !entry.GetEnvSecretPending() {
		t.Fatalf("entry = %v, want revision 3 with the env Secret pending", entry)
	}
}

func TestRolloutForwarding(t *testing.T) {
	const currentReplicaName = "new"
	const observedDeploymentID = "deployment-new"
	w := newWatcher(nil, testAgentNamespace)
	application := app("rollout", testPlacementID, "5")
	application.Spec.DeploymentID = "deployment-later"
	application.Spec.ServiceSpec = &locoControllerV1.ServiceSpec{
		RestartPolicy: locoControllerV1.RestartPolicySpec{
			Mode:        locoControllerV1.RestartOnFailure,
			MaxRestarts: 7,
		},
		DeployTimeoutSeconds: 120,
	}
	application.Status.ObservedDeploymentID = observedDeploymentID
	at := metav1.NewTime(time.Date(2026, 11, 16, 12, 0, 0, 123, time.UTC))
	restart := locoControllerV1.ReplicaRestart{At: at, Cause: locoControllerV1.RestartHealthCheck, ExitCode: 137}
	wantRestart := &deploymentv1.ReplicaRestart{At: timestamppb.New(at.Time), Cause: "health_check", ExitCode: 137}
	wantPolicy := &deploymentv1.FailurePolicy{
		RestartPolicy: deploymentv1.RestartPolicy_RESTART_POLICY_ON_FAILURE, MaxRestarts: 3,
	}
	application.Status.Rollout = &locoControllerV1.RolloutStatus{
		DesiredReplicas:  2,
		Available:        true,
		Healthy:          true,
		HealthyAt:        &at,
		DeployedRevision: 5,
		Stopped: &locoControllerV1.StoppedRevision{
			PlacementRevision: 5,
			Reason:            locoControllerV1.ProblemRestartsExhausted,
			Replica:           currentReplicaName,
			Restarts:          3,
			LastRestart:       &restart,
			Detail:            "failing its health check",
			At:                at,
			Rollout:           true,
		},
		Replicas: []locoControllerV1.ReplicaStatus{
			{
				UID:               "current",
				Name:              currentReplicaName,
				Node:              "node-a",
				PlacementRevision: 5,
				DeploymentID:      observedDeploymentID,
				RestartPolicy: &locoControllerV1.RestartPolicySpec{
					Mode: locoControllerV1.RestartOnFailure, MaxRestarts: 3,
				},
				Ready:       true,
				State:       locoControllerV1.ReplicaServing,
				StateSince:  &at,
				Restarts:    2,
				StartedAt:   &at,
				LastExit:    &locoControllerV1.ReplicaExit{Reason: "OOMKilled", ExitCode: 137, FinishedAt: at},
				RestartsAt:  []metav1.Time{at, at},
				LastRestart: &restart,
				Detail:      "ready",
			},
			{
				UID:               "previous",
				Name:              "old",
				PlacementRevision: 4,
				DeploymentID:      "deployment-old",
				State:             locoControllerV1.ReplicaStopping,
				StateDeadline:     &at,
			},
		},
		Problem: &locoControllerV1.Problem{
			Reason:  locoControllerV1.ProblemRestarting,
			Replica: currentReplicaName,
			Detail:  "exit 1",
			Since:   &at,
		},
	}
	var got []*agentv1.PlacementStatus
	w.feed.Attach(func(status *agentv1.PlacementStatus) { got = append(got, status) })
	w.observe(application)
	want := &agentv1.PlacementStatus{
		PlacementId:      testPlacementID,
		DeploymentId:     observedDeploymentID,
		ObservedRevision: 5,
		DesiredReplicas:  2,
		Available:        true,
		Healthy:          true,
		HealthyAt:        timestamppb.New(at.Time),
		Deployed:         true,
		Stopped: &agentv1.StoppedRevision{
			PlacementRevision: 5,
			Reason:            agentv1.StopReason_STOP_REASON_RESTARTS_EXHAUSTED,
			ReplicaName:       currentReplicaName,
			Restarts:          3,
			LastRestart:       wantRestart,
			At:                timestamppb.New(at.Time),
			Rollout:           true,
		},
		Replicas: []*deploymentv1.Replica{
			{
				Uid:               "current",
				Name:              currentReplicaName,
				Node:              "node-a",
				PlacementRevision: 5,
				DeploymentId:      observedDeploymentID,
				FailurePolicy:     wantPolicy,
				Ready:             true,
				State:             "Serving",
				StateSince:        timestamppb.New(at.Time),
				Restarts:          2,
				StartedAt:         timestamppb.New(at.Time),
				LastExit: &deploymentv1.ReplicaExit{
					Reason: "OOMKilled", ExitCode: 137, FinishedAt: timestamppb.New(at.Time),
				},
				RestartsAt:  []*timestamppb.Timestamp{timestamppb.New(at.Time), timestamppb.New(at.Time)},
				LastRestart: wantRestart,
				Detail:      "ready",
			},
			{
				Uid:               "previous",
				Name:              "old",
				PlacementRevision: 4,
				DeploymentId:      "deployment-old",
				State:             "Stopping",
				StateDeadline:     timestamppb.New(at.Time),
			},
		},
		Problem: &agentv1.ProblemReport{
			Reason:      "restarting",
			ReplicaName: currentReplicaName,
			Detail:      "exit 1",
			Since:       timestamppb.New(at.Time),
		},
	}
	want.Fingerprint = fingerprint(want)
	if len(got) != 1 || !proto.Equal(got[0], want) {
		t.Fatalf("reports=%v want %v", got, want)
	}
	w.observe(application)
	application.Status.Rollout.Replicas[0].State = locoControllerV1.ReplicaFailing
	w.observe(application)
	if len(got) != 2 || got[1].GetReplicas()[0].GetState() != "Failing" {
		t.Fatalf("replica state update=%v", got)
	}
	application.Status.Rollout = nil
	w.observe(application)
	want = &agentv1.PlacementStatus{
		PlacementId:      testPlacementID,
		DeploymentId:     observedDeploymentID,
		ObservedRevision: 5,
	}
	want.Fingerprint = fingerprint(want)
	if len(got) != 3 || !proto.Equal(got[2], want) {
		t.Fatalf("nil rollout=%v", got)
	}
}

func TestAVolumesSizeIsReportedInWholeGibibytes(t *testing.T) {
	for size, want := range map[string]*int32{
		"": nil, "0": new(int32(0)), "10Gi": new(int32(10)), "10241Mi": new(int32(11)),
	} {
		w := newWatcher(nil, testAgentNamespace)
		var got *agentv1.PlacementStatus
		w.feed.Attach(func(status *agentv1.PlacementStatus) { got = status })
		volume := app("volume", testPlacementID, "1")
		volume.Status.VolumeSize = size
		w.observe(volume)
		if !reflect.DeepEqual(got.VolumeSizeGib, want) {
			t.Errorf("size %q is reported as %d GiB, set %t", size, got.GetVolumeSizeGib(), got.VolumeSizeGib != nil)
		}
	}
}

func TestStartupFailureIsReportedAsStopped(t *testing.T) {
	reason := locoControllerV1.ProblemImagePullFailed
	w := newWatcher(nil, testAgentNamespace)
	application := app("startup", testPlacementID, "5")
	application.Status.Rollout = &locoControllerV1.RolloutStatus{
		Stopped: &locoControllerV1.StoppedRevision{PlacementRevision: 5, Reason: reason},
		Problem: &locoControllerV1.Problem{Reason: reason, Detail: "invalid startup configuration"},
	}
	var got *agentv1.PlacementStatus
	w.feed.Attach(func(status *agentv1.PlacementStatus) { got = status })
	w.observe(application)
	if got == nil || got.GetStopped().GetReason() != agentv1.StopReason_STOP_REASON_STARTUP_FAILED {
		t.Fatalf("report = %v", got)
	}
	if got.GetProblem().GetReason() != string(reason) ||
		got.GetProblem().GetDetail() != "invalid startup configuration" {
		t.Fatalf("problem = %v", got.GetProblem())
	}
}

func TestInventoryReplaysAnInterruptedStagingUpdate(t *testing.T) {
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	interrupted := false
	c := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if _, secret := obj.(*corev1.Secret); secret && !interrupted {
				interrupted = true
				return errAgentCrashed
			}
			return c.Update(ctx, obj, opts...)
		},
	}).Build()
	writer := applier.NewWithClient(c, testAgentNamespace, testNamespace, nil)
	watcher := newWatcher(c, testAgentNamespace)
	if err := writer.ApplyPlacement(t.Context(), envSecretPlacement(t, 1)); err != nil {
		t.Fatal(err)
	}
	if err := writer.ApplyPlacement(t.Context(), envSecretPlacement(t, 2)); !errors.Is(err, errAgentCrashed) {
		t.Fatalf("interrupted update = %v", err)
	}
	if entry := singleEntry(t, watcher); entry.GetRevision() != 2 || !entry.GetEnvSecretPending() {
		t.Fatalf("interrupted inventory = %+v", entry)
	}
	if err := writer.ApplyPlacement(t.Context(), envSecretPlacement(t, 2)); err != nil {
		t.Fatal(err)
	}
	if entry := singleEntry(t, watcher); entry.GetRevision() != 2 || entry.GetEnvSecretPending() {
		t.Fatalf("replayed inventory = %+v", entry)
	}
}
