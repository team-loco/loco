package resource

import (
	"bytes"
	"strings"
	"testing"
	"time"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	statusTestRegion    = "us-ca-1"
	failingReplicaState = "Failing"
)

func TestStatusViewShowsEachEnvironmentAndRegion(t *testing.T) {
	restarts := []*timestamppb.Timestamp{timestamppb.Now()}
	crash := "A replica keeps restarting. Check its logs."
	pull := `Back-off pulling image "registry.test/web:v2": ImagePullBackOff`
	resource := &resourcev1.Resource{
		Slug: "web",
		Domains: []*domainv1.ResourceDomain{
			{EnvironmentId: "stage", Domain: "staging.example.test"},
			{EnvironmentId: "prod", Domain: "app.example.test"},
		},
		EnvironmentStatuses: []*resourcev1.EnvironmentStatus{
			{
				EnvironmentId:   "prod",
				EnvironmentSlug: "production",
				Status:          resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED,
				Regions: []*resourcev1.RegionStatus{
					{
						Region:          "us-va-1",
						Status:          resourcev1.ResourceStatus_RESOURCE_STATUS_UNAVAILABLE,
						ReadyReplicas:   0,
						DesiredReplicas: 2,
						PlacementStatus: deploymentv1.PlacementStatus_PLACEMENT_STATUS_FAILED,
						Message:         &crash,
						Replicas: []*deploymentv1.Replica{
							{
								Name:       "web-prod-1",
								State:      failingReplicaState,
								RestartsAt: restarts,
								FailurePolicy: &deploymentv1.FailurePolicy{
									RestartPolicy: deploymentv1.RestartPolicy_RESTART_POLICY_ON_FAILURE,
									MaxRestarts:   3,
								},
							},
						},
					},
					{
						Region:          statusTestRegion,
						Status:          resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY,
						ReadyReplicas:   2,
						DesiredReplicas: 2,
						PlacementStatus: deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING,
					},
				},
			},
			{
				EnvironmentId:   "stage",
				EnvironmentSlug: "staging",
				Status:          resourcev1.ResourceStatus_RESOURCE_STATUS_UNKNOWN,
				Regions: []*resourcev1.RegionStatus{
					{
						Region:          statusTestRegion,
						Status:          resourcev1.ResourceStatus_RESOURCE_STATUS_UNKNOWN,
						ReadyReplicas:   1,
						DesiredReplicas: 1,
						PlacementStatus: deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING,
						Message:         &pull,
						Replicas: []*deploymentv1.Replica{
							{
								Name:       "web-stage-1",
								State:      failingReplicaState,
								RestartsAt: restarts,
								FailurePolicy: &deploymentv1.FailurePolicy{
									RestartPolicy: deploymentv1.RestartPolicy_RESTART_POLICY_ON_FAILURE,
									MaxRestarts:   7,
								},
							},
						},
					},
				},
			},
			{
				EnvironmentId:   "private",
				EnvironmentSlug: "private",
				Status:          resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY,
			},
		},
	}

	var out bytes.Buffer
	if err := renderStatusView(&out, "web", resource); err != nil {
		t.Fatalf("renderStatusView: %v", err)
	}
	view := out.String()
	for _, want := range []string{
		"production", "Degraded", "us-va-1", "Unavailable", "0/2", "failed", crash,
		statusTestRegion, "Healthy", "2/2", "running",
		"staging", "Unknown", "1/1", pull,
	} {
		if !strings.Contains(view, want) {
			t.Errorf("view is missing %q:\n%s", want, view)
		}
	}
	production, staging, found := strings.Cut(view, "staging  ")
	if !found {
		t.Fatalf("view has no staging section:\n%s", view)
	}
	staging, private, found := strings.Cut(staging, "private  ")
	if !found {
		t.Fatalf("view has no private section:\n%s", view)
	}
	for _, section := range []struct {
		view string
		url  string
	}{
		{production, "https://app.example.test"},
		{staging, "https://staging.example.test"},
		{private, "none"},
	} {
		if !strings.Contains(section.view, "URL: "+section.url+"\n") {
			t.Errorf("section is missing URL %q:\n%s", section.url, section.view)
		}
	}
	if !strings.Contains(production, "Restarting (1/3)") {
		t.Errorf("production does not show its restart budget:\n%s", production)
	}
	if !strings.Contains(staging, "Restarting (1/7)") {
		t.Errorf("staging does not show its restart budget:\n%s", staging)
	}
	if strings.Index(view, "production  ") > strings.Index(view, "staging  ") {
		t.Errorf("environments are out of order:\n%s", view)
	}
}

func TestStatusViewSaysWhenNothingIsDeployed(t *testing.T) {
	resource := &resourcev1.Resource{Slug: "web"}
	var out bytes.Buffer
	if err := renderStatusView(&out, "web", resource); err != nil {
		t.Fatalf("renderStatusView: %v", err)
	}
	if !strings.Contains(out.String(), notDeployedMessage) {
		t.Errorf("view does not say the service is not deployed:\n%s", out.String())
	}
}

func TestReplicaStateLabelCountsRestartsAgainstTheOnFailureBudget(t *testing.T) {
	restarting := &deploymentv1.Replica{
		State:      failingReplicaState,
		RestartsAt: []*timestamppb.Timestamp{timestamppb.Now()},
	}
	for _, tt := range []struct {
		policy *deploymentv1.FailurePolicy
		want   string
	}{
		{&deploymentv1.FailurePolicy{
			RestartPolicy: deploymentv1.RestartPolicy_RESTART_POLICY_ON_FAILURE, MaxRestarts: 3,
		}, "Restarting (1/3)"},
		{&deploymentv1.FailurePolicy{RestartPolicy: deploymentv1.RestartPolicy_RESTART_POLICY_ALWAYS}, "Restarting (1)"},
		{nil, "Restarting (1)"},
	} {
		restarting.FailurePolicy = tt.policy
		if got := replicaStateLabel(restarting); got != tt.want {
			t.Errorf("%s label = %q, want %q", tt.policy.GetRestartPolicy(), got, tt.want)
		}
	}
}

func TestStatusShowsTheCauseAndNumbersOfAProblem(t *testing.T) {
	message := "A replica keeps restarting. Check its logs."
	for want, region := range map[string]*resourcev1.RegionStatus{
		"logs. the disk is full": {Detail: "the disk is full"},
		"logs. (exit code 137, 4 restarts)": {
			Facts: &deploymentv1.ProblemFacts{ExitCode: new(int32(137)), Restarts: new(int32(4))},
		},
	} {
		region.Region, region.Message = statusTestRegion, &message
		regions := []*resourcev1.RegionStatus{region}
		resource := &resourcev1.Resource{EnvironmentStatuses: []*resourcev1.EnvironmentStatus{{Regions: regions}}}
		var service, bucket bytes.Buffer
		if err := renderStatusView(&service, "web", resource); err != nil {
			t.Fatal(err)
		}
		if err := renderBucketStatus(&bucket, "web", resource); err != nil {
			t.Fatal(err)
		}
		job := jobRegionRows(regions, time.Now())[0]
		for kind, view := range map[string]string{
			"service": service.String(), "bucket": bucket.String(), "job": job[len(job)-1],
		} {
			if !strings.Contains(view, want) {
				t.Errorf("the %s's status does not say %q:\n%s", kind, want, view)
			}
		}
	}
}
