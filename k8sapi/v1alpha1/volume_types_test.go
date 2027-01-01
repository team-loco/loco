package v1alpha1

import (
	"errors"
	"testing"
)

const (
	testVolumeID   = "0199b2f0-volume"
	testVolumePath = "/var/lib/postgresql"
	relativePath   = "data"
)

func TestVolumePlacementValidate(t *testing.T) {
	spec := PlacementSpec{
		ResourceID: testVolumeID, WorkspaceID: "volume-workspace", EnvironmentID: "volume-environment",
		Type: ResourceTypeVolume, VolumeSpec: &VolumeSpec{Size: "10Gi"},
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("valid volume rejected: %v", err)
	}
	for _, size := range []string{"", "0", "-1Gi", "ten"} {
		spec.VolumeSpec.Size = size
		if err := spec.Validate(); !errors.Is(err, errVolumeSize) {
			t.Errorf("size %q: error %v, want %v", size, err, errVolumeSize)
		}
	}
	spec.VolumeSpec = nil
	if err := spec.Validate(); !errors.Is(err, errTypeSpec) {
		t.Errorf("no volume spec: error %v, want %v", err, errTypeSpec)
	}
}

func TestVolumeMountValidate(t *testing.T) {
	for _, path := range []string{testVolumePath, "/srv/..data"} {
		mount := VolumeMount{VolumeID: testVolumeID, Path: path}
		if err := mount.Validate(); err != nil {
			t.Errorf("path %q rejected: %v", path, err)
		}
	}
	for _, path := range []string{"", "/", relativePath, "/data/", "/data/../etc", "//data", "/data:ro"} {
		mount := VolumeMount{VolumeID: testVolumeID, Path: path}
		if err := mount.Validate(); !errors.Is(err, errVolumePath) {
			t.Errorf("path %q: error %v, want %v", path, err, errVolumePath)
		}
	}
	for user, accepted := range map[int64]bool{-1: false, 0: false, 1: true, 999: true, 65535: true, 65536: false} {
		mount := VolumeMount{VolumeID: testVolumeID, Path: testVolumePath, User: new(user)}
		if err := mount.Validate(); (err == nil) != accepted {
			t.Errorf("user %d: error %v, want accepted %t", user, err, accepted)
		}
	}
	if err := (&VolumeMount{Path: testVolumePath}).Validate(); !errors.Is(err, errVolumeIDMissing) {
		t.Errorf("no volume id: error %v, want %v", err, errVolumeIDMissing)
	}
}

func TestVolumeMounterValidate(t *testing.T) {
	service := func(change func(*ServiceSpec)) error {
		spec := ServiceSpec{
			Deployment: &ServiceDeploymentSpec{Platform: testPlatform, Image: validJob().Container.Image},
			Resources: &ResourcesSpec{
				ContainerResources: validJob().Resources, Replicas: ReplicasSpec{Min: 1, Max: 1},
			},
			Volume:               &VolumeMount{VolumeID: testVolumeID, Path: testVolumePath},
			RestartPolicy:        RestartPolicySpec{Mode: RestartAlways},
			DeployTimeoutSeconds: MinDeployTimeoutSeconds,
		}
		change(&spec)
		return validateServiceSpec(&spec)
	}
	if err := service(func(*ServiceSpec) {}); err != nil {
		t.Errorf("one replica with a volume rejected: %v", err)
	}
	refused := map[string]func(*ServiceSpec){
		"two replicas":  func(s *ServiceSpec) { s.Resources.Replicas = ReplicasSpec{Min: 2, Max: 2} },
		"replica range": func(s *ServiceSpec) { s.Resources.Replicas.Max = 2 },
		"autoscaling":   func(s *ServiceSpec) { s.Resources.Scalers = ScalersSpec{Enabled: true, CPUTarget: 50} },
	}
	for name, change := range refused {
		if err := service(change); !errors.Is(err, errVolumeReplicas) {
			t.Errorf("%s: error %v, want %v", name, err, errVolumeReplicas)
		}
	}
	if err := service(func(s *ServiceSpec) { s.Volume.Path = relativePath }); !errors.Is(err, errVolumePath) {
		t.Errorf("service with a relative path: error %v, want %v", err, errVolumePath)
	}
	job := validJob()
	job.Volume = &VolumeMount{VolumeID: testVolumeID, Path: relativePath}
	if err := job.Validate(); !errors.Is(err, errVolumePath) {
		t.Errorf("job with a relative path: error %v, want %v", err, errVolumePath)
	}
}
