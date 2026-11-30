package v1alpha1

import (
	jsonv2 "encoding/json/v2"
	"strings"
	"testing"
)

func TestContainerReadsTheTypedSpec(t *testing.T) {
	service := &ServiceDeploymentSpec{Image: "app:v1"}
	spec := ApplicationSpec{Type: ResourceTypeService, ServiceSpec: &ServiceSpec{Deployment: service}}
	if got := spec.Container(); got != &service.ContainerSpec {
		t.Fatalf("Container() = %p, want the service container %p", got, &service.ContainerSpec)
	}
	missing := map[string]ApplicationSpec{
		"no service spec": {Type: ResourceTypeService},
		"no deployment":   {Type: ResourceTypeService, ServiceSpec: &ServiceSpec{}},
	}
	for name, spec := range missing {
		if got := spec.Container(); got != nil {
			t.Errorf("%s: Container() = %+v, want nil", name, got)
		}
	}
}

func TestContainerFollowsType(t *testing.T) {
	cron := &CronSpec{Container: ContainerSpec{Image: "job:v1"}}
	stray := &ServiceSpec{Deployment: &ServiceDeploymentSpec{Image: "app:v1"}}
	spec := ApplicationSpec{Type: ResourceTypeCron, CronSpec: cron, ServiceSpec: stray}
	if got := spec.Container(); got != &cron.Container {
		t.Fatalf("Container() = %+v, want the cron container", got)
	}
	if got := (&ApplicationSpec{Type: ResourceTypeCron}).Container(); got != nil {
		t.Errorf("Container() without a cron spec = %+v, want nil", got)
	}
	if got := (&ApplicationSpec{Type: "BATCH", CronSpec: cron}).Container(); got != nil {
		t.Errorf("Container() of an unknown type = %+v, want nil", got)
	}
}

func TestZeroScalarFieldsAreOmittedUnderJSONV2(t *testing.T) {
	spec := ServiceSpec{
		Deployment: &ServiceDeploymentSpec{
			Platform:    testPlatform,
			Image:       "app:latest",
			Port:        new(int32(8080)),
			HealthCheck: &HealthCheckSpec{Path: "/healthz", Interval: 1, Timeout: 1, FailThreshold: 1},
		},
		Resources: &ResourcesSpec{
			CPU:      "100m",
			Memory:   "32Mi",
			Replicas: ReplicasSpec{Min: 1, Max: 1},
			Scalers:  ScalersSpec{CPUTarget: 50},
		},
	}
	values := []any{spec, ApplicationStatus{}}
	absent := []string{
		`"enabled"`, `"startupGracePeriod"`,
		`"readyReplicas"`, `"observedPlacementRevision"`,
	}
	for _, value := range values {
		encoded, err := jsonv2.Marshal(value)
		if err != nil {
			t.Fatalf("marshal %T: %v", value, err)
		}
		for _, member := range absent {
			if strings.Contains(string(encoded), member) {
				t.Errorf("%T encodes zero member %s: %s", value, member, encoded)
			}
		}
	}
}
