package service

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestRolloutActivityReports(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	id, deployErr := f.deploy(ctx, staticSpec)
	if deployErr != nil {
		t.Fatal(deployErr)
	}
	p := f.placement(t, f.clusterID)
	server := f.agentServer()
	at := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	report := &agentv1.PlacementStatus{
		PlacementId:      p.ID.String(),
		ObservedRevision: p.DesiredRevision,
		DesiredReplicas:  1,
		Replicas: []*deploymentv1.Replica{
			{
				Uid:               activityReplicaUID,
				Name:              "pod-a",
				PlacementRevision: p.DesiredRevision,
				State:             "Scheduling",
				StateSince:        timestamppb.New(at),
			},
		},
	}
	server.recordStatus(ctx, f.clusterID, 1, report)
	report.ObservedRevision--
	server.recordStatus(ctx, f.clusterID, 0, report)
	if count := activityRows(t, f, id); count != 0 {
		t.Fatalf("stale reports wrote %d rows", count)
	}
	report.ObservedRevision = p.DesiredRevision
	states := []loco.ReplicaState{
		loco.ReplicaScheduling, loco.ReplicaFailing, loco.ReplicaStarting, loco.ReplicaFailing,
		loco.ReplicaStarting, loco.ReplicaFailing, loco.ReplicaServing,
	}
	for _, state := range states {
		report.Replicas[0].State = string(state)
		if state == loco.ReplicaStarting {
			report.Replicas[0].Restarts++
		}
		server.recordStatus(ctx, f.clusterID, 0, report)
	}
	before := activityRows(t, f, id)
	server.recordStatus(ctx, f.clusterID, 0, report)
	if count := activityRows(t, f, id); count != before {
		t.Fatalf("replay added rows: %d -> %d", before, count)
	}
	for _, invalid := range []string{"state", "problem"} {
		report.Replicas[0].State = string(loco.ReplicaServing)
		report.Problem = nil
		if invalid == "state" {
			report.Replicas[0].State = "not-a-state"
		} else {
			report.Problem = &agentv1.ProblemReport{Reason: "not-a-reason"}
		}
		server.recordStatus(ctx, f.clusterID, 0, report)
		if count := activityRows(t, f, id); count != before {
			t.Fatalf("invalid report added rows: %d -> %d", before, count)
		}
	}
	replicaRows, readErr := f.pool.Query(ctx, `SELECT message,at FROM deployment_activity
 WHERE deployment_id=$1 AND replica_uid=$2 ORDER BY seq`, id, activityReplicaUID)
	if readErr != nil {
		t.Fatal(readErr)
	}
	defer replicaRows.Close()
	index := 0
	for replicaRows.Next() {
		var message string
		var timestamp time.Time
		if err := replicaRows.Scan(&message, &timestamp); err != nil {
			t.Fatal(err)
		}
		if index >= len(states) {
			t.Fatal("extra replica activity")
		}
		want, _ := replicaActivityMessage(&deploymentv1.Replica{State: string(states[index])})
		if message != want || !timestamp.Equal(at) {
			t.Fatalf("transition %d = %q at %v", index, message, timestamp)
		}
		index++
	}
	if err := replicaRows.Err(); err != nil {
		t.Fatal(err)
	}
	replicaRows.Close()
	if index != len(states) {
		t.Fatalf("replica transitions=%d want %d", index, len(states))
	}

	rows, err := f.pool.Query(ctx, `SELECT seq FROM deployment_activity WHERE deployment_id=$1 ORDER BY seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seq := int64(0)
	for rows.Next() {
		var got int64
		if err := rows.Scan(&got); err != nil {
			t.Fatal(err)
		}
		seq++
		if got != seq {
			t.Fatalf("seq=%d want %d", got, seq)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if _, err := f.pool.Exec(ctx, `DELETE FROM deployment_requests WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if activityRows(t, f, id) != 0 {
		t.Fatal("activity did not cascade")
	}
}

func activityRows(t *testing.T, f *deployFixture, id uuid.UUID) int {
	t.Helper()
	var count int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM deployment_activity WHERE deployment_id=$1`, id).
		Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestRolloutConcurrentSequences(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id, other, _ := f.twoRegionDeployment(t)
	worker, _ := f.resourceByName(t, applyWorker)
	placements := []genDb.Placement{f.placementOf(t, worker.ID, f.clusterID), f.placementOf(t, worker.ID, other)}
	var wg sync.WaitGroup
	for _, placement := range placements {
		wg.Go(func() {
			f.agentServer().recordStatus(t.Context(), placement.ClusterID, 0, &agentv1.PlacementStatus{
				PlacementId:      placement.ID.String(),
				DeploymentId:     id.String(),
				ObservedRevision: placement.DesiredRevision,
				Healthy:          true,
				Available:        true,
				Deployed:         true,
				ReadyReplicas:    1,
				DesiredReplicas:  1,
				Replicas: []*deploymentv1.Replica{
					{
						Uid:               uuid.NewString(),
						State:             string(loco.ReplicaServing),
						PlacementRevision: placement.DesiredRevision,
					},
				},
			})
		})
	}
	wg.Wait()
	var count, maxSeq, serving int64
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*),max(seq),count(*) FILTER (WHERE message='Serving traffic')
 FROM deployment_activity WHERE deployment_id=$1`, id).Scan(&count, &maxSeq, &serving); err != nil {
		t.Fatal(err)
	}
	if serving != 2 || count != maxSeq {
		t.Fatalf("serving=%d count=%d max=%d", serving, count, maxSeq)
	}
}

func TestRolloutActivityLimit(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	id, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	if _, err := f.pool.Exec(
		ctx,
		`INSERT INTO deployment_activity(deployment_id,seq,revision,at,severity,message)
 SELECT $1,n,$2,now(),'info','seed' FROM generate_series(1,499) n`,
		id,
		p.DesiredRevision,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE deployment_requests SET activity_seq=499 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(
		ctx,
		`UPDATE placements SET rollout='{"count":499}', reported_deployment_id=$1, observed_revision=$3
 WHERE deployment_id=$1 AND cluster_id=$2`,
		id,
		f.clusterID,
		p.DesiredRevision,
	); err != nil {
		t.Fatal(err)
	}
	report := &agentv1.PlacementStatus{
		PlacementId:      p.ID.String(),
		ObservedRevision: p.DesiredRevision,
		Replicas: []*deploymentv1.Replica{
			{Uid: "previous-replica", Name: "previous-pod", State: string(loco.ReplicaStopping)},
		},
	}
	server := f.agentServer()
	server.recordStatus(ctx, f.clusterID, 0, report)
	if got := activityRows(t, f, id); got != 501 {
		t.Fatalf("limit rows=%d want 501", got)
	}
	report.Replicas = nil
	server.recordStatus(ctx, f.clusterID, 0, report)
	if got := activityRows(t, f, id); got != 501 {
		t.Fatalf("replica entry escaped limit: %d", got)
	}
	report.Problem = &agentv1.ProblemReport{Reason: string(loco.ProblemOutOfMemory)}
	server.recordStatus(ctx, f.clusterID, 0, report)
	report.Problem = nil
	server.recordStatus(ctx, f.clusterID, 0, report)
	if got := activityRows(t, f, id); got != 501 {
		t.Fatalf("problem entry escaped limit: %d", got)
	}
}

func TestRolloutSnapshotNotifications(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	id, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	listener, err := f.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, `LISTEN deployment_activity`); err != nil {
		t.Fatal(err)
	}
	report := &agentv1.PlacementStatus{
		PlacementId:      p.ID.String(),
		ObservedRevision: p.DesiredRevision,
		Replicas: []*deploymentv1.Replica{
			{Uid: activityReplicaUID, State: string(loco.ReplicaServing), PlacementRevision: p.DesiredRevision},
		},
	}
	for _, detail := range []string{"initial detail", "changed detail"} {
		report.Replicas[0].Detail = detail
		f.agentServer().recordStatus(ctx, f.clusterID, 0, report)
		waitCtx, cancel := context.WithTimeout(ctx, time.Second)
		notification, waitErr := listener.Conn().WaitForNotification(waitCtx)
		cancel()
		if waitErr != nil {
			t.Fatal(waitErr)
		}
		if notification.Payload != id.String() {
			t.Fatalf("notification=%+v", notification)
		}
	}
	if got := activityRows(t, f, id); got != 1 {
		t.Fatalf("detail change wrote %d activity rows", got)
	}
	f.agentServer().recordStatus(ctx, f.clusterID, 0, report)
	if got := activityRows(t, f, id); got != 1 {
		t.Fatalf("equal report duplicated activity: %d", got)
	}
}

func TestRolloutRestartRecordsOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	id, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	first := f.placement(t, f.clusterID)
	server := f.agentServer()
	serving := &deploymentv1.Replica{
		Uid: "serving-replica", Name: "pod-a", PlacementRevision: first.DesiredRevision, DeploymentId: id.String(),
		State: string(loco.ReplicaServing), Ready: true,
	}
	stopped := &deploymentv1.Replica{
		Uid: "stopped-replica", Name: "pod-old", PlacementRevision: first.DesiredRevision - 1,
		State: string(loco.ReplicaStopped),
	}
	report := &agentv1.PlacementStatus{
		PlacementId:      first.ID.String(),
		ObservedRevision: first.DesiredRevision,
		DesiredReplicas:  1,
		Replicas:         []*deploymentv1.Replica{serving, stopped},
	}
	server.recordStatus(ctx, f.clusterID, 0, report)
	if restartErr := restartResource(t, f, f.envID, "", genDb.ScopeWrite); restartErr != nil {
		t.Fatal(restartErr)
	}
	restarted := f.placement(t, f.clusterID)
	replacement := func(state loco.ReplicaState) *deploymentv1.Replica {
		return &deploymentv1.Replica{
			Uid: "replacement-replica", Name: "pod-b", PlacementRevision: restarted.DesiredRevision,
			DeploymentId: id.String(), State: string(state), Ready: state == loco.ReplicaServing,
		}
	}
	report.ObservedRevision = restarted.DesiredRevision
	for _, replicas := range [][]*deploymentv1.Replica{
		{serving, stopped, replacement(loco.ReplicaStarting)},
		{serving, stopped, replacement(loco.ReplicaPulling)},
		{serving, stopped, replacement(loco.ReplicaStarting)},
		{stopped, replacement(loco.ReplicaServing)},
	} {
		report.Replicas = replicas
		server.recordStatus(ctx, f.clusterID, 0, report)
	}
	rows, err := f.pool.Query(ctx, `SELECT replica_name || ' ' || message FROM deployment_activity
 WHERE deployment_id=$1 AND revision=$2 ORDER BY seq`, id, restarted.DesiredRevision)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"pod-b " + string(loco.ReplicaStarting),
		"pod-b Pulling image",
		"pod-b " + testServingMessage,
		"pod-a Stopped · no exit code seen",
		" Previous version gone",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("restart activity=%q want %q", got, want)
	}
}

func TestEachRolloutRevisionRecordsItsOwnProblem(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure=%v", fails), func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			if _, err := f.deploy(t.Context(), staticSpec); err != nil {
				t.Fatal(err)
			}
			p := f.placement(t, f.clusterID)
			report := &agentv1.PlacementStatus{PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision,
				Problem: &agentv1.ProblemReport{Reason: string(loco.ProblemOutOfMemory)}}
			f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report)
			replacement, err := f.deploy(t.Context(), staticSpec)
			if err != nil {
				t.Fatal(err)
			}
			report.ObservedRevision = f.placement(t, f.clusterID).DesiredRevision
			if !fails {
				report.Problem = nil
			}
			f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report)
			rows, err := f.queries.ListDeploymentActivity(
				t.Context(),
				genDb.ListDeploymentActivityParams{DeploymentID: replacement, PageSize: 100},
			)
			if err != nil {
				t.Fatal(err)
			}
			var problems []string
			expected, _ := loco.ProblemMessage(loco.ProblemOutOfMemory)
			for _, row := range rows {
				if row.Message == "Problem cleared" || row.Message == expected {
					problems = append(problems, row.Message)
				}
			}
			if fails {
				if len(problems) != 1 || problems[0] != expected {
					t.Fatalf("new revision problem activity = %v", problems)
				}
			} else if len(problems) != 0 {
				t.Fatalf("new revision inherited problem activity = %v", problems)
			}
		})
	}
}
