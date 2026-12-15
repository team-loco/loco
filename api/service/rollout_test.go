package service

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/events"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const activityReplicaUID = "activity-replica"
const testServingMessage = "Serving traffic"
const testOOMKilled = "OOMKilled"
const testRestarted = "Restarted"
const testStopped = "Stopped"

func TestDiffRollout(t *testing.T) {
	for _, tt := range []struct {
		name          string
		before, after loco.ReplicaState
		messages      []string
	}{
		{"first observation", "", loco.ReplicaServing, []string{testServingMessage}},
		{"skipped", loco.ReplicaScheduling, loco.ReplicaServing, []string{testServingMessage}},
		{"replay", loco.ReplicaServing, loco.ReplicaServing, nil},
		{"missing", loco.ReplicaServing, "", []string{testStopped}},
		{"terminal missing", loco.ReplicaKilled, "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			previous := rolloutSnapshot{}
			report := &agentv1.PlacementStatus{}
			if tt.before != "" {
				previous.Replicas = []*deploymentv1.Replica{{Uid: activityReplicaUID, State: string(tt.before)}}
			}
			if tt.after != "" {
				report.Replicas = []*deploymentv1.Replica{{Uid: activityReplicaUID, State: string(tt.after)}}
			}
			assertActivityMessages(t, diffRollout(previous, report), tt.messages)
		})
	}
}

func assertActivityMessages(t *testing.T, got []activityEntry, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("entries=%+v want %v", got, want)
	}
	for i, message := range want {
		if got[i].Message != message {
			t.Errorf("message=%q want %q", got[i].Message, message)
		}
	}
}

func TestDiffRolloutProblemAndScale(t *testing.T) {
	problem := &agentv1.ProblemReport{Reason: string(loco.ProblemRestarting)}
	message, _ := loco.ProblemMessage(loco.ProblemRestarting)
	for _, tt := range []struct {
		name     string
		previous rolloutSnapshot
		report   *agentv1.PlacementStatus
		want     []string
	}{
		{"scale", rolloutSnapshot{}, &agentv1.PlacementStatus{DesiredReplicas: 3}, []string{"Scaled to 3 replicas"}},
		{"problem", rolloutSnapshot{}, &agentv1.PlacementStatus{Problem: problem}, []string{message}},
		{"clear", rolloutSnapshot{Problem: problem}, &agentv1.PlacementStatus{}, []string{"Problem cleared"}},
		{
			"hit limit", rolloutSnapshot{Count: 499}, &agentv1.PlacementStatus{DesiredReplicas: 3},
			[]string{"Scaled to 3 replicas", activityLimitMessage},
		},
		{
			"nothing beyond limit", rolloutSnapshot{Count: 501},
			&agentv1.PlacementStatus{DesiredReplicas: 3, Problem: problem}, nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) { assertActivityMessages(t, diffRollout(tt.previous, tt.report), tt.want) })
	}
}

func TestDiffRolloutLogsAWarningProblemAsAWarning(t *testing.T) {
	for reason, want := range map[loco.ProblemReason]string{
		loco.ProblemBucketFull: activityWarn,
		loco.ProblemRestarting: activityError,
	} {
		report := &agentv1.PlacementStatus{Problem: &agentv1.ProblemReport{Reason: string(reason)}}
		entries := diffRollout(rolloutSnapshot{}, report)
		if len(entries) != 1 || entries[0].Severity != want {
			t.Errorf("%s problem entries = %+v, want one %s entry", reason, entries, want)
		}
	}
}

func TestRolloutSnapshotStoresWhetherItsProblemIsAWarning(t *testing.T) {
	for reason, want := range map[loco.ProblemReason]bool{
		loco.ProblemBucketFull: true,
		loco.ProblemRestarting: false,
		"no_such_reason":       false,
	} {
		data, err := json.Marshal(rolloutSnapshot{Problem: &agentv1.ProblemReport{Reason: string(reason), Detail: "d"}})
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		var stored struct {
			Problem struct {
				Reason  string `json:"reason"`
				Detail  string `json:"detail"`
				Warning bool   `json:"warning"`
			} `json:"problem"`
		}
		if err := json.Unmarshal(data, &stored); err != nil {
			t.Fatalf("decode %s: %v", data, err)
		}
		if stored.Problem.Reason != string(reason) || stored.Problem.Detail != "d" || stored.Problem.Warning != want {
			t.Errorf("stored %s problem = %s, want warning %t", reason, data, want)
		}
	}
	data, err := json.Marshal(rolloutSnapshot{DesiredReplicas: 2})
	if err != nil || string(data) != `{"desiredReplicas":2}` {
		t.Errorf("snapshot without a problem = %s, %v", data, err)
	}
}

func TestDiffRolloutPreviousGone(t *testing.T) {
	previous := rolloutSnapshot{
		Replicas: []*deploymentv1.Replica{
			{Uid: activityReplicaUID, State: string(loco.ReplicaStopping), PlacementRevision: 1},
		},
	}
	for _, replicas := range [][]*deploymentv1.Replica{
		nil,
		{{Uid: activityReplicaUID, State: string(loco.ReplicaStopped), PlacementRevision: 1}},
	} {
		entries := diffRollout(previous, &agentv1.PlacementStatus{ObservedRevision: 2, Replicas: replicas})
		if len(entries) != 2 || entries[1].Message != "Previous version gone" {
			t.Fatalf("entries=%+v", entries)
		}
	}
}

func TestDiffRolloutStartsEachReplicaOncePerRestart(t *testing.T) {
	previous := rolloutSnapshot{}
	var got []string
	for _, step := range []struct {
		state    loco.ReplicaState
		restarts int32
	}{
		{loco.ReplicaStarting, 0},
		{loco.ReplicaPulling, 0},
		{loco.ReplicaStarting, 0},
		{loco.ReplicaFailing, 1},
		{loco.ReplicaStarting, 1},
	} {
		report := &agentv1.PlacementStatus{Replicas: []*deploymentv1.Replica{
			{Uid: activityReplicaUID, State: string(step.state), Restarts: step.restarts},
		}}
		for _, entry := range diffRollout(previous, report) {
			got = append(got, entry.Message)
		}
		previous.Replicas = report.GetReplicas()
		previous.Started = startedReplicas(previous.Started, report)
	}
	starting := string(loco.ReplicaStarting)
	want := []string{starting, "Pulling image", "Failing", starting}
	if !slices.Equal(got, want) {
		t.Fatalf("messages=%q want %q", got, want)
	}
}

func TestDiffRolloutRepeatedRestarts(t *testing.T) {
	previous := rolloutSnapshot{}
	rows, markers := 0, 0
	for i := range rolloutActivityLimit + 10 {
		state := loco.ReplicaFailing
		if i%2 == 1 {
			state = loco.ReplicaStarting
		}
		report := &agentv1.PlacementStatus{
			Replicas: []*deploymentv1.Replica{{Uid: activityReplicaUID, State: string(state), Restarts: int32(i + 1)}},
		}
		entries := diffRollout(previous, report)
		if i < rolloutActivityLimit {
			if len(entries) == 0 || entries[0].ReplicaUID != activityReplicaUID {
				t.Fatalf("transition %d not appended: %+v", i, entries)
			}
			rows++
		} else if len(entries) != 0 {
			t.Fatalf("transition escaped cap: %+v", entries)
		}
		for _, entry := range entries {
			if entry.Message == activityLimitMessage {
				markers++
			}
		}
		previous.Count += int32(len(entries))
		previous.Replicas = report.GetReplicas()
	}
	if rows != rolloutActivityLimit || markers != 1 {
		t.Fatalf("restart rows=%d markers=%d", rows, markers)
	}
}

func TestReplicaActivityMessages(t *testing.T) {
	for _, tt := range []struct {
		state             loco.ReplicaState
		message, severity string
	}{
		{loco.ReplicaScheduling, "Waiting for a node", activityInfo},
		{loco.ReplicaPulling, "Pulling image", activityInfo},
		{loco.ReplicaStarting, "Starting", activityInfo},
		{loco.ReplicaServing, "Serving traffic", activityOK},
		{loco.ReplicaFailing, "Failing", activityError},
		{loco.ReplicaStopping, "Stopping", activityInfo},
		{loco.ReplicaStopped, testStopped, activityOK},
		{loco.ReplicaKilled, "Killed", activityWarn},
		{loco.ReplicaUnknown, "Replica state unknown", activityWarn},
	} {
		t.Run(string(tt.state), func(t *testing.T) {
			entry := replicaActivity(&deploymentv1.Replica{State: string(tt.state)})
			if entry.Message != tt.message || entry.Severity != tt.severity {
				t.Fatalf("message=%q severity=%q", entry.Message, entry.Severity)
			}
		})
	}
}

func TestStoppedReplicaWarnsOnlyForAnUncleanExit(t *testing.T) {
	for _, tt := range []struct {
		exit     int32
		severity string
	}{
		{0, activityOK},
		{exitSIGTERM, activityOK},
		{1, activityWarn},
		{2, activityWarn},
	} {
		replica := &deploymentv1.Replica{
			State:    string(loco.ReplicaStopped),
			LastExit: &deploymentv1.ReplicaExit{ExitCode: tt.exit},
		}
		if entry := replicaActivity(replica); entry.Severity != tt.severity {
			t.Errorf("exit %d severity = %q, want %q", tt.exit, entry.Severity, tt.severity)
		}
	}
}

func TestDiffRolloutRecordsEachNewRestart(t *testing.T) {
	first := timestamppb.New(time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC))
	second := timestamppb.New(first.AsTime().Add(20 * time.Second))
	onFailure := &deploymentv1.FailurePolicy{
		RestartPolicy: deploymentv1.RestartPolicy_RESTART_POLICY_ON_FAILURE, MaxRestarts: 5,
	}

	replica := func(cause string, restarts ...*timestamppb.Timestamp) *deploymentv1.Replica {
		return &deploymentv1.Replica{
			Uid: activityReplicaUID, State: string(loco.ReplicaServing), RestartsAt: restarts,
			LastRestart:   &deploymentv1.ReplicaRestart{At: restarts[len(restarts)-1], Cause: cause, ExitCode: 1},
			FailurePolicy: onFailure,
		}
	}
	report := func(replica *deploymentv1.Replica) *agentv1.PlacementStatus {
		return &agentv1.PlacementStatus{Replicas: []*deploymentv1.Replica{replica}}
	}
	entries := diffRollout(rolloutSnapshot{}, report(replica(string(loco.RestartExit), first)))
	assertActivityMessages(t, entries, []string{testRestarted, testServingMessage})
	if !entries[0].At.Equal(first.AsTime()) || entries[0].Severity != activityWarn {
		t.Fatalf("restart entry = %+v", entries[0])
	}
	previous := rolloutSnapshot{Replicas: []*deploymentv1.Replica{replica(string(loco.RestartExit), first)}}
	assertActivityMessages(t,
		diffRollout(previous, report(replica(string(loco.RestartHealthCheck), first, second))),
		[]string{"Restarted after failing its health check"},
	)
	assertActivityMessages(t, diffRollout(previous, report(replica(string(loco.RestartExit), first))), nil)
	for _, tt := range []struct {
		policy *deploymentv1.FailurePolicy
		want   string
	}{
		{&deploymentv1.FailurePolicy{
			RestartPolicy: deploymentv1.RestartPolicy_RESTART_POLICY_ON_FAILURE, MaxRestarts: 7,
		}, testRestarted},
		{&deploymentv1.FailurePolicy{
			RestartPolicy: deploymentv1.RestartPolicy_RESTART_POLICY_ALWAYS,
		}, testRestarted},
		{nil, testRestarted},
	} {
		current := replica(string(loco.RestartExit), first, second)
		current.FailurePolicy = tt.policy
		assertActivityMessages(t, diffRollout(previous, report(current)), []string{tt.want})
	}
}

func TestProblemSentenceNamesTheFailure(t *testing.T) {
	for _, tc := range []struct{ reason, message string }{
		{"apply_failed", "Loco could not apply the deployment to the cluster."},
		{"reconcile_failed", "The controller could not reconcile the deployment resources."},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			got := problemSentence(&agentv1.ProblemReport{Reason: tc.reason, Detail: "permission denied"})
			if got != tc.message {
				t.Fatalf("message = %q, want %q", got, tc.message)
			}
		})
	}
}

func TestProblemDataCarriesTheCauseAndFacts(t *testing.T) {
	problem := &agentv1.ProblemReport{
		Reason: string(loco.ProblemRestartsExhausted),
		Detail: testOOMKilled,
		Facts: &deploymentv1.ProblemFacts{
			ExitCode: proto.Int32(137), Restarts: proto.Int32(0), MaxRestarts: proto.Int32(2),
		},
	}
	want := map[string]any{
		events.FieldDetail: testOOMKilled, events.FieldExitCode: int32(137),
		events.FieldRestarts: int32(0), events.FieldMaxRestarts: int32(2),
	}
	if got := problemData(problem); !maps.Equal(got, want) {
		t.Fatalf("data = %v, want %v", got, want)
	}
	if got := problemData(&agentv1.ProblemReport{}); len(got) != 0 {
		t.Fatalf("data of a bare problem = %v", got)
	}
}

func TestRestartActivityCarriesTheRestartCountAndExit(t *testing.T) {
	first := timestamppb.New(time.Now().Add(-time.Minute))
	replica := &deploymentv1.Replica{
		Uid:           activityReplicaUID,
		RestartsAt:    []*timestamppb.Timestamp{first},
		LastRestart:   &deploymentv1.ReplicaRestart{Cause: string(loco.RestartExit), ExitCode: 2},
		FailurePolicy: &deploymentv1.FailurePolicy{MaxRestarts: 5},
	}
	entries := restartActivity(nil, replica)
	if len(entries) != 1 || entries[0].Message != testRestarted {
		t.Fatalf("entries = %+v", entries)
	}
	facts := entries[0].Facts
	if facts.GetExitCode() != 2 || facts.GetRestarts() != 1 || facts.GetMaxRestarts() != 5 {
		t.Fatalf("facts = %v, want exit 2, restart 1 of 5", facts)
	}
}
