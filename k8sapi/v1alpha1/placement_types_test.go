package v1alpha1

import (
	jsonv2 "encoding/json/v2"
	"strings"
	"testing"
)

func TestContainerReadsTheTypedSpec(t *testing.T) {
	service := &ServiceDeploymentSpec{Image: "app:v1"}
	spec := PlacementSpec{Type: ResourceTypeService, ServiceSpec: &ServiceSpec{Deployment: service}}
	if got := spec.Container(); got != &service.ContainerSpec {
		t.Fatalf("Container() = %p, want the service container %p", got, &service.ContainerSpec)
	}
	missing := map[string]PlacementSpec{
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
	job := &JobSpec{Container: ContainerSpec{Image: "job:v1"}}
	stray := &ServiceSpec{Deployment: &ServiceDeploymentSpec{Image: "app:v1"}}
	spec := PlacementSpec{Type: ResourceTypeJob, JobSpec: job, ServiceSpec: stray}
	if got := spec.Container(); got != &job.Container {
		t.Fatalf("Container() = %+v, want the job container", got)
	}
	if got := (&PlacementSpec{Type: ResourceTypeJob}).Container(); got != nil {
		t.Errorf("Container() without a job spec = %+v, want nil", got)
	}
	if got := (&PlacementSpec{Type: "BATCH", JobSpec: job}).Container(); got != nil {
		t.Errorf("Container() of an unknown type = %+v, want nil", got)
	}
}

func TestEnvSecretRefFollowsType(t *testing.T) {
	ref := &EnvSecretRef{Name: "env-placement", Revision: 2}
	specs := map[string]PlacementSpec{
		"service": {Type: ResourceTypeService, ServiceSpec: &ServiceSpec{Deployment: &ServiceDeploymentSpec{}}},
		"job":     {Type: ResourceTypeJob, JobSpec: &JobSpec{}},
		"bucket":  {Type: ResourceTypeBucket, BucketSpec: &BucketSpec{}, JobSpec: &JobSpec{}},
	}
	for name, spec := range specs {
		if !spec.SetEnvSecretRef(ref) {
			t.Fatalf("%s: SetEnvSecretRef reported a missing spec", name)
		}
		if got := spec.EnvSecretRef(); got != ref {
			t.Errorf("%s: EnvSecretRef() = %+v, want %+v", name, got, ref)
		}
	}
	if got := specs["bucket"].JobSpec.Container.EnvSecretRef; got != nil {
		t.Errorf("a bucket's reference reached its stray job spec: %+v", got)
	}
	missing := PlacementSpec{Type: ResourceTypeBucket}
	if missing.SetEnvSecretRef(ref) || missing.EnvSecretRef() != nil {
		t.Error("a bucket without a bucket spec took a reference")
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
	values := []any{spec, PlacementStatus{}}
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
