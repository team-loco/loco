package servicedefaults

import (
	"errors"
	"testing"

	"github.com/team-loco/loco/internal/locofile"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func validDefaults() Defaults {
	return Defaults{
		TargetPlatform:      "linux/amd64",
		CPU:                 "100m",
		CPUTarget:           65,
		Memory:              "256Mi",
		Disk:                "128Mi",
		MinReplicas:         1,
		MaxReplicas:         2,
		PathPrefix:          "/",
		IdleTimeout:         60,
		HealthPath:          "/health",
		HealthInterval:      30,
		HealthTimeout:       5,
		HealthFailThreshold: 3,
		MaxRestarts:         5,
		DeployTimeout:       600,
		JobTimeout:          3600,
		JobMinInterval:      60,
	}
}

func TestValidateAcceptsValidDefaults(t *testing.T) {
	if err := validDefaults().Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateRejectsInvalidDefaults(t *testing.T) {
	cases := map[string]struct {
		change func(*Defaults)
		want   error
	}{
		"zero CPU target":              {func(d *Defaults) { d.CPUTarget = 0 }, errInvalidResources},
		"high CPU target":              {func(d *Defaults) { d.CPUTarget = 101 }, errInvalidResources},
		"unparsable cpu":               {func(d *Defaults) { d.CPU = "lots" }, ErrInvalidCPU},
		"zero cpu":                     {func(d *Defaults) { d.CPU = "0" }, errInvalidResources},
		"cpu below the controller min": {func(d *Defaults) { d.CPU = "50m" }, errInvalidResources},
		"cpu above the controller max": {func(d *Defaults) { d.CPU = "4" }, errInvalidResources},
		"unparsable memory":            {func(d *Defaults) { d.Memory = "plenty" }, ErrInvalidMemory},
		"negative memory":              {func(d *Defaults) { d.Memory = "-1Mi" }, errInvalidResources},
		"memory above the controller":  {func(d *Defaults) { d.Memory = "8Gi" }, errInvalidResources},
		"zero min":                     {func(d *Defaults) { d.MinReplicas = 0 }, errInvalidResources},
		"max below min":                {func(d *Defaults) { d.MaxReplicas = 0 }, errInvalidResources},
		"max above the controller max": {func(d *Defaults) { d.MaxReplicas = 12 }, errInvalidResources},
		"relative prefix":              {func(d *Defaults) { d.PathPrefix = "app" }, errInvalidRoute},
		"zero idle timeout":            {func(d *Defaults) { d.IdleTimeout = 0 }, errInvalidRoute},
		"relative health path":         {func(d *Defaults) { d.HealthPath = "health" }, errInvalidHealth},
		"short health interval":        {func(d *Defaults) { d.HealthInterval = 1 }, errInvalidHealth},
		"long health timeout":          {func(d *Defaults) { d.HealthTimeout = 61 }, errInvalidHealth},
		"high fail threshold":          {func(d *Defaults) { d.HealthFailThreshold = 11 }, errInvalidHealth},
		"long grace period":            {func(d *Defaults) { d.HealthStartupGracePeriod = 181 }, errInvalidHealth},
		"negative grace period":        {func(d *Defaults) { d.HealthStartupGracePeriod = -1 }, errInvalidHealth},
		"zero restarts":                {func(d *Defaults) { d.MaxRestarts = 0 }, errInvalidRestarts},
		"6 restarts":                   {func(d *Defaults) { d.MaxRestarts = 6 }, errInvalidRestarts},
		"59 second deploy timeout":     {func(d *Defaults) { d.DeployTimeout = 59 }, errInvalidRestarts},
		"zero job timeout":             {func(d *Defaults) { d.JobTimeout = 0 }, errInvalidJob},
		"job timeout over a day":       {func(d *Defaults) { d.JobTimeout = 86401 }, errInvalidJob},
		"job interval under a minute":  {func(d *Defaults) { d.JobMinInterval = 59 }, errInvalidJob},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			defaults := validDefaults()
			tc.change(&defaults)
			if err := defaults.Validate(); !errors.Is(err, tc.want) {
				t.Errorf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func applicationFor(d Defaults) *locoControllerV1.PlacementSpec {
	health := d.Health()
	policy := d.FailurePolicy(nil, nil, nil)
	return &locoControllerV1.PlacementSpec{
		ResourceID:    "resource",
		EnvironmentID: "environment",
		WorkspaceID:   "workspace",
		Type:          "SERVICE",
		Disk:          d.Disk,
		ServiceSpec: &locoControllerV1.ServiceSpec{
			Deployment: &locoControllerV1.ServiceDeploymentSpec{
				Platform:    string(d.TargetPlatform),
				Image:       "nginx:1.27",
				Port:        new(int32(8080)),
				HealthCheck: &health,
			},
			Resources: &locoControllerV1.ResourcesSpec{
				CPU:      d.CPU,
				Memory:   d.Memory,
				Replicas: locoControllerV1.ReplicasSpec{Min: d.MinReplicas, Max: d.MaxReplicas},
			},
			Routing: &locoControllerV1.RoutingSpec{
				HostName:    "app.loco.test",
				PathPrefix:  d.PathPrefix,
				IdleTimeout: d.IdleTimeout,
			},
			RestartPolicy:        policy.Restart,
			DeployTimeoutSeconds: policy.DeployTimeoutSeconds,
		},
	}
}

func TestValidateAgreesWithTheApplicationValidator(t *testing.T) {
	boundaries := map[string]func(*Defaults){
		"interval 4":        func(d *Defaults) { d.HealthInterval = 4 },
		"interval 5":        func(d *Defaults) { d.HealthInterval = 5 },
		"timeout 0":         func(d *Defaults) { d.HealthTimeout = 0 },
		"timeout 60":        func(d *Defaults) { d.HealthTimeout = 60 },
		"timeout 61":        func(d *Defaults) { d.HealthTimeout = 61 },
		"fail threshold 10": func(d *Defaults) { d.HealthFailThreshold = 10 },
		"fail threshold 11": func(d *Defaults) { d.HealthFailThreshold = 11 },
		"grace 180":         func(d *Defaults) { d.HealthStartupGracePeriod = 180 },
		"grace 181":         func(d *Defaults) { d.HealthStartupGracePeriod = 181 },
		"grace -1":          func(d *Defaults) { d.HealthStartupGracePeriod = -1 },
		"replicas max 10":   func(d *Defaults) { d.MaxReplicas = 10 },
		"replicas max 11":   func(d *Defaults) { d.MaxReplicas = 11 },
		"idle timeout 0":    func(d *Defaults) { d.IdleTimeout = 0 },
		"restarts 5":        func(d *Defaults) { d.MaxRestarts = 5 },
		"restarts 6":        func(d *Defaults) { d.MaxRestarts = 6 },
		"deploy timeout 59": func(d *Defaults) { d.DeployTimeout = 59 },
		"disk 0":            func(d *Defaults) { d.Disk = "0" },
	}
	for name, change := range boundaries {
		t.Run(name, func(t *testing.T) {
			defaults := validDefaults()
			change(&defaults)
			defaultsErr := defaults.Validate()
			applicationErr := applicationFor(defaults).Validate()
			if (defaultsErr == nil) != (applicationErr == nil) {
				t.Errorf("defaults: %v, application: %v", defaultsErr, applicationErr)
			}
		})
	}
}

func TestFailurePolicyFillsWhatTheServiceLeavesOut(t *testing.T) {
	defaults := validDefaults()
	onFailure := func(restarts int32) locoControllerV1.RestartPolicySpec {
		return locoControllerV1.RestartPolicySpec{Mode: locoControllerV1.RestartOnFailure, MaxRestarts: restarts}
	}
	always := string(locoControllerV1.RestartAlways)
	for _, tt := range []struct {
		name     string
		mode     *string
		restarts *int32
		timeout  *int32
		want     FailurePolicy
	}{
		{"defaults", nil, nil, nil, FailurePolicy{onFailure(5), 600}},
		{"a budget", nil, new(int32(2)), nil, FailurePolicy{onFailure(2), 600}},
		{"a timeout", nil, nil, new(int32(120)), FailurePolicy{onFailure(5), 120}},
		{"always takes no budget", &always, new(int32(2)), nil,
			FailurePolicy{locoControllerV1.RestartPolicySpec{Mode: locoControllerV1.RestartAlways}, 600}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := defaults.FailurePolicy(tt.mode, tt.restarts, tt.timeout); got != tt.want {
				t.Errorf("policy = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLocofileJobBoundsMatchController(t *testing.T) {
	if locofile.MaxJobRetries != locoControllerV1.MaxJobRetries {
		t.Errorf("locofile.MaxJobRetries = %d, want %d", locofile.MaxJobRetries, locoControllerV1.MaxJobRetries)
	}
	if locofile.MaxJobTimeout != locoControllerV1.MaxJobTimeoutSeconds {
		t.Errorf("locofile.MaxJobTimeout = %d, want %d", locofile.MaxJobTimeout, locoControllerV1.MaxJobTimeoutSeconds)
	}
}
