package v1alpha1

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	testPlatform = "linux/amd64"
	testDisk     = "128Mi"
)

func validJob() *JobSpec {
	return &JobSpec{
		Container:      ContainerSpec{Platform: testPlatform, Image: "ghcr.io/team-loco/job:v1"},
		Resources:      ContainerResources{CPU: strconv.Itoa(MinCPUMillis) + "m", Memory: "64Mi"},
		Schedule:       "0 3 * * *",
		TimeZone:       "Europe/Berlin",
		TimeoutSeconds: 3600,
	}
}

func TestJobApplicationValidate(t *testing.T) {
	spec := PlacementSpec{
		ResourceID: "job-resource", WorkspaceID: "job-workspace", EnvironmentID: "env",
		Type: ResourceTypeJob, Disk: testDisk, JobSpec: validJob(),
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("valid job rejected: %v", err)
	}
	invalid := map[string]func(*PlacementSpec){
		"no job spec":      func(s *PlacementSpec) { s.JobSpec = nil },
		"service spec too": func(s *PlacementSpec) { s.ServiceSpec = &ServiceSpec{} },
		"job spec on service": func(s *PlacementSpec) {
			s.Type = ResourceTypeService
			s.ServiceSpec = &ServiceSpec{}
		},
		"no image":              func(s *PlacementSpec) { s.JobSpec.Container.Image = "" },
		"no cpu":                func(s *PlacementSpec) { s.JobSpec.Resources.CPU = "" },
		"memory over limit":     func(s *PlacementSpec) { s.JobSpec.Resources.Memory = "64Gi" },
		"bad schedule":          func(s *PlacementSpec) { s.JobSpec.Schedule = "every night" },
		"bad time zone":         func(s *PlacementSpec) { s.JobSpec.TimeZone = "Berlin" },
		"manual bad time zone":  func(s *PlacementSpec) { s.JobSpec.Schedule = ""; s.JobSpec.TimeZone = "Berlin" },
		"zero timeout":          func(s *PlacementSpec) { s.JobSpec.TimeoutSeconds = 0 },
		"timeout over a day":    func(s *PlacementSpec) { s.JobSpec.TimeoutSeconds = MaxJobTimeoutSeconds + 1 },
		"negative retries":      func(s *PlacementSpec) { s.JobSpec.Retries = -1 },
		"too many retries":      func(s *PlacementSpec) { s.JobSpec.Retries = MaxJobRetries + 1 },
		"empty manual run":      func(s *PlacementSpec) { s.JobSpec.ManualRuns = []string{""} },
		"too many manual runs":  func(s *PlacementSpec) { s.JobSpec.ManualRuns = make([]string, MaxJobManualRuns+1) },
		"run id not a label":    func(s *PlacementSpec) { s.JobSpec.ManualRuns = []string{"run/1"} },
		"cancel id not a label": func(s *PlacementSpec) { s.JobSpec.CancelRunIDs = []string{"run/1"} },
		"too many run cancels": func(s *PlacementSpec) {
			s.JobSpec.CancelRunIDs = make([]string, MaxJobManualRuns+1)
		},
		"empty cancel":     func(s *PlacementSpec) { s.JobSpec.CancelJobUIDs = []string{""} },
		"too many cancels": func(s *PlacementSpec) { s.JobSpec.CancelJobUIDs = make([]string, MaxJobCancelJobs+1) },
	}
	for name, change := range invalid {
		t.Run(name, func(t *testing.T) {
			candidate := spec
			candidate.JobSpec = validJob()
			change(&candidate)
			if err := candidate.Validate(); err == nil {
				t.Errorf("%s accepted", name)
			}
		})
	}
}

func validBucket() *BucketSpec {
	return &BucketSpec{
		BucketName: "uploads",
		QuotaBytes: 10 << 30,
		ExpiryRules: []BucketExpiryRule{
			{Prefix: "", Days: 365},
			{Prefix: "tmp/", Days: 7},
			{Prefix: "exports/2026/", Days: 30},
		},
	}
}

func TestBucketPlacementValidate(t *testing.T) {
	spec := PlacementSpec{
		ResourceID: "bucket-resource", WorkspaceID: "bucket-workspace", EnvironmentID: "environment",
		Type: ResourceTypeBucket, BucketSpec: validBucket(),
	}
	valid := map[string]func(*PlacementSpec){
		"as given":           func(*PlacementSpec) {},
		"shortest name":      func(s *PlacementSpec) { s.BucketSpec.BucketName = "a1b" },
		"longest name":       func(s *PlacementSpec) { s.BucketSpec.BucketName = strings.Repeat("a", 63) },
		"hyphen inside name": func(s *PlacementSpec) { s.BucketSpec.BucketName = "my-uploads-2" },
		"one byte quota":     func(s *PlacementSpec) { s.BucketSpec.QuotaBytes = 1 },
		"longest multibyte prefix": func(s *PlacementSpec) {
			s.BucketSpec.ExpiryRules[1].Prefix = strings.Repeat("桶", 1023) + "/"
		},
	}
	for name, change := range valid {
		t.Run(name, func(t *testing.T) {
			candidate := spec
			candidate.BucketSpec = validBucket()
			change(&candidate)
			if err := candidate.Validate(); err != nil {
				t.Errorf("%s rejected: %v", name, err)
			}
		})
	}
	invalid := map[string]func(*PlacementSpec){
		"no bucket spec":          func(s *PlacementSpec) { s.BucketSpec = nil },
		"job spec too":            func(s *PlacementSpec) { s.JobSpec = validJob() },
		"bucket spec on job":      func(s *PlacementSpec) { s.Type = ResourceTypeJob; s.JobSpec = validJob() },
		"short name":              func(s *PlacementSpec) { s.BucketSpec.BucketName = "db" },
		"long name":               func(s *PlacementSpec) { s.BucketSpec.BucketName = strings.Repeat("a", 64) },
		"uppercase name":          func(s *PlacementSpec) { s.BucketSpec.BucketName = "Uploads" },
		"name ends with hyphen":   func(s *PlacementSpec) { s.BucketSpec.BucketName = "uploads-" },
		"dotted name":             func(s *PlacementSpec) { s.BucketSpec.BucketName = "my.uploads" },
		"name starts with hyphen": func(s *PlacementSpec) { s.BucketSpec.BucketName = "-uploads" },
		"underscore in name":      func(s *PlacementSpec) { s.BucketSpec.BucketName = "my_uploads" },
		"no quota":                func(s *PlacementSpec) { s.BucketSpec.QuotaBytes = 0 },
		"negative quota":          func(s *PlacementSpec) { s.BucketSpec.QuotaBytes = -1 },
		"prefix too long": func(s *PlacementSpec) {
			s.BucketSpec.ExpiryRules[1].Prefix = strings.Repeat("桶", 1024) + "/"
		},
		"zero days":              func(s *PlacementSpec) { s.BucketSpec.ExpiryRules[1].Days = 0 },
		"too many days":          func(s *PlacementSpec) { s.BucketSpec.ExpiryRules[1].Days = 10000 },
		"prefix without slash":   func(s *PlacementSpec) { s.BucketSpec.ExpiryRules[1].Prefix = "tmp" },
		"prefix leading slash":   func(s *PlacementSpec) { s.BucketSpec.ExpiryRules[1].Prefix = "/tmp/" },
		"prefix empty segment":   func(s *PlacementSpec) { s.BucketSpec.ExpiryRules[1].Prefix = "tmp//" },
		"duplicate prefix":       func(s *PlacementSpec) { s.BucketSpec.ExpiryRules[2].Prefix = "tmp/" },
		"duplicate every object": func(s *PlacementSpec) { s.BucketSpec.ExpiryRules[1].Prefix = "" },
	}
	for name, change := range invalid {
		t.Run(name, func(t *testing.T) {
			candidate := spec
			candidate.BucketSpec = validBucket()
			change(&candidate)
			if err := candidate.Validate(); err == nil {
				t.Errorf("%s accepted", name)
			}
		})
	}
}

func TestPlacementValidatesEnvSecretRef(t *testing.T) {
	ids := PlacementSpec{
		ResourceID: "secret-resource", WorkspaceID: "secret-workspace", EnvironmentID: "secret-environment",
	}
	service, job, bucket := ids, ids, ids
	service.Type, service.Disk, service.ServiceSpec = ResourceTypeService, testDisk, portlessService()
	job.Type, job.Disk, job.JobSpec = ResourceTypeJob, testDisk, validJob()
	bucket.Type, bucket.BucketSpec = ResourceTypeBucket, validBucket()
	invalid := map[string]EnvSecretRef{
		"empty name":    {Revision: 3},
		"zero revision": {Name: "env-p1"},
	}
	for kind, spec := range map[string]PlacementSpec{"service": service, "job": job, "bucket": bucket} {
		t.Run(kind, func(t *testing.T) {
			if !spec.SetEnvSecretRef(&EnvSecretRef{Name: "env-p1", Revision: 3}) {
				t.Fatal("no spec holds the reference")
			}
			if err := spec.Validate(); err != nil {
				t.Fatalf("valid envSecretRef rejected: %v", err)
			}
			for name, ref := range invalid {
				spec.SetEnvSecretRef(&ref)
				if err := spec.Validate(); err == nil {
					t.Errorf("%s accepted", name)
				}
			}
		})
	}
}

func TestResourcesSpecValidate(t *testing.T) {
	at := func(cpuMillis int64, memory int64, maxReplicas int32) ResourcesSpec {
		return ResourcesSpec{
			CPU:      resource.NewMilliQuantity(cpuMillis, resource.DecimalSI).String(),
			Memory:   resource.NewQuantity(memory, resource.BinarySI).String(),
			Replicas: ReplicasSpec{Min: MinReplicas, Max: maxReplicas},
		}
	}
	for name, resources := range map[string]ResourcesSpec{
		"minimums": at(MinCPUMillis, MinMemoryBytes, 1),
		"maximums": at(MaxCPUMillis, MaxMemoryBytes, MaxReplicas),
	} {
		if err := resources.Validate(); err != nil {
			t.Fatalf("%s rejected: %v", name, err)
		}
	}
	cpuMin, cpuMax := strconv.Itoa(MinCPUMillis)+"m", strconv.Itoa(MaxCPUMillis)+"m"
	memMin := resource.NewQuantity(MinMemoryBytes, resource.BinarySI).String()
	memMax := resource.NewQuantity(MaxMemoryBytes, resource.BinarySI).String()
	invalid := map[string]struct {
		resources ResourcesSpec
		limit     string
	}{
		"cpu below minimum":    {at(MinCPUMillis-1, MinMemoryBytes, 1), cpuMin},
		"cpu above maximum":    {at(MaxCPUMillis+1, MinMemoryBytes, 1), cpuMax},
		"memory below minimum": {at(MinCPUMillis, MinMemoryBytes-1, 1), memMin},
		"memory above maximum": {at(MinCPUMillis, MaxMemoryBytes+1, 1), memMax},
		"max above maximum":    {at(MinCPUMillis, MinMemoryBytes, MaxReplicas+1), strconv.Itoa(MaxReplicas)},
	}
	for name, tc := range invalid {
		t.Run(name, func(t *testing.T) {
			err := tc.resources.Validate()
			if err == nil {
				t.Fatalf("%+v accepted", tc.resources)
			}
			if !strings.Contains(err.Error(), tc.limit) {
				t.Errorf("error %q does not name the limit %s", err, tc.limit)
			}
		})
	}
	valid := at(MinCPUMillis, MinMemoryBytes, MaxReplicas)
	for name, change := range map[string]func(*ResourcesSpec){
		"zero min replicas": func(r *ResourcesSpec) { r.Replicas.Min = 0 },
		"max below min":     func(r *ResourcesSpec) { r.Replicas = ReplicasSpec{Min: 3, Max: 2} },
		"unparsable cpu":    func(r *ResourcesSpec) { r.CPU = "lots" },
		"unparsable memory": func(r *ResourcesSpec) { r.Memory = "lots" },
	} {
		t.Run(name, func(t *testing.T) {
			resources := valid
			change(&resources)
			if err := resources.Validate(); err == nil {
				t.Errorf("%+v accepted", resources)
			}
		})
	}
}

func portlessService() *ServiceSpec {
	return &ServiceSpec{
		Deployment:           &ServiceDeploymentSpec{Platform: testPlatform, Image: "ghcr.io/team-loco/worker:v1"},
		Resources:            &ResourcesSpec{CPU: "100m", Memory: "64Mi", Replicas: ReplicasSpec{Min: 1, Max: 1}},
		RestartPolicy:        RestartPolicySpec{Mode: RestartOnFailure, MaxRestarts: 5},
		DeployTimeoutSeconds: 600,
	}
}

func TestPortlessServiceTakesNoTrafficOrHealthCheck(t *testing.T) {
	health := &HealthCheckSpec{Path: "/healthz", Interval: 5, Timeout: 1, FailThreshold: 1}
	worker := portlessService
	if err := validateServiceSpec(worker()); err != nil {
		t.Fatalf("portless service rejected: %v", err)
	}
	routed := worker()
	routed.Routing = &RoutingSpec{HostName: "worker.example.com", PathPrefix: "/", IdleTimeout: 60}
	if err := validateServiceSpec(routed); !errors.Is(err, errRoutingWithoutPort) {
		t.Errorf("routed portless service error = %v, want %v", err, errRoutingWithoutPort)
	}
	checked := worker()
	checked.Deployment.HealthCheck = health
	if err := validateServiceSpec(checked); !errors.Is(err, errHealthWithoutPort) {
		t.Errorf("health-checked portless service error = %v, want %v", err, errHealthWithoutPort)
	}
}

func TestRestartPolicyBounds(t *testing.T) {
	for _, policy := range []RestartPolicySpec{
		{Mode: RestartOnFailure, MaxRestarts: MinRestarts},
		{Mode: RestartOnFailure, MaxRestarts: MaxRestarts},
		{Mode: RestartAlways},
		{Mode: RestartNever},
	} {
		if err := policy.Validate(); err != nil {
			t.Errorf("%+v rejected: %v", policy, err)
		}
	}
	for _, policy := range []RestartPolicySpec{
		{Mode: RestartOnFailure, MaxRestarts: MinRestarts - 1},
		{Mode: RestartOnFailure, MaxRestarts: 6},
		{Mode: RestartAlways, MaxRestarts: 5},
		{Mode: RestartNever, MaxRestarts: 1},
		{MaxRestarts: 5},
	} {
		if err := policy.Validate(); err == nil {
			t.Errorf("%+v accepted", policy)
		}
	}
}

func TestDeployTimeoutBounds(t *testing.T) {
	for seconds, ok := range map[int32]bool{
		MinDeployTimeoutSeconds - 1: false, MinDeployTimeoutSeconds: true,
		MaxDeployTimeoutSeconds: true, MaxDeployTimeoutSeconds + 1: false,
	} {
		if err := ValidateDeployTimeout(seconds); (err == nil) != ok {
			t.Errorf("deploy timeout %d: error %v, want accepted %t", seconds, err, ok)
		}
	}
}

func TestDockerImagePattern(t *testing.T) {
	digest := "@sha256:7781a08afca1adb11b6294ca81ee6e04f9fc677f4f04c9d9daf2b0e068f5e89a"
	valid := []string{
		"nginx:1.31",
		"ghcr.io/team-loco/app:v1",
		"registry.loco.dev/ws-1/app" + digest,
		"loco-e2e-registry:5000/ws-1/app" + digest,
		"localhost:5001/app:latest",
		"nginxinc/nginx-unprivileged:1.31.6-alpine" + digest,
		"localhost:5001/app:v1" + digest,
	}
	for _, image := range valid {
		if !dockerImagePattern.MatchString(image) {
			t.Errorf("%q rejected", image)
		}
	}
	invalid := []string{
		"Registry/App:v1",
		"registry:port/app:v1",
		"app@sha256:short",
		"app:v1 ",
		"app:v1@sha256:short",
		"app" + digest + ":v1",
		"app:v1:v2",
		"app:v1" + digest + digest,
	}
	for _, image := range invalid {
		if dockerImagePattern.MatchString(image) {
			t.Errorf("%q accepted", image)
		}
	}
}

func TestAutoscalingValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		min, max, cpu  int32
		enabled, valid bool
	}{
		"cpu":           {1, 3, 70, true, true},
		"no target":     {1, 3, 0, true, false},
		"negative":      {1, 3, -1, true, false},
		"above 100":     {1, 3, 101, true, false},
		"zero min":      {0, 3, 70, true, false},
		"max below min": {3, 2, 70, true, false},
		"disabled":      {1, 3, 0, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			resources := ResourcesSpec{
				CPU:      "250m",
				Memory:   "128Mi",
				Replicas: ReplicasSpec{Min: tc.min, Max: tc.max},
				Scalers:  ScalersSpec{Enabled: tc.enabled, CPUTarget: tc.cpu},
			}
			err := resources.Validate()
			if (err == nil) != tc.valid {
				t.Fatalf("validation = %v, want valid %v", err, tc.valid)
			}
		})
	}
}

func TestApplicationRequiresPositiveDisk(t *testing.T) {
	for _, disk := range []string{"", "0", "-1Mi", "plenty"} {
		spec := PlacementSpec{
			ResourceID: "job-resource", WorkspaceID: "job-workspace", EnvironmentID: "env",
			Type: ResourceTypeJob, Disk: disk, JobSpec: validJob(),
		}
		if err := spec.Validate(); !errors.Is(err, errDiskNotPositive) {
			t.Errorf("disk %q: error = %v, want %v", disk, err, errDiskNotPositive)
		}
	}
}

func TestApplicationRequiresEnvironmentIdentity(t *testing.T) {
	spec := PlacementSpec{ResourceID: "resource", WorkspaceID: "workspace", Type: "SERVICE"}
	if err := spec.Validate(); !errors.Is(err, errEnvironmentIDMissing) {
		t.Fatalf("missing environment: %v", err)
	}
}

func TestApplicationAcceptsOnlyTheServiceType(t *testing.T) {
	for _, kind := range []string{"DATABASE", "CACHE", "QUEUE"} {
		spec := PlacementSpec{
			ResourceID: "resource", WorkspaceID: "workspace", EnvironmentID: "environment", Type: kind,
			Disk: testDisk,
		}
		if err := spec.Validate(); err == nil || !strings.Contains(err.Error(), "unknown resource type") {
			t.Errorf("%s: error = %v, want an unknown resource type", kind, err)
		}
	}
}

func TestValidatePortRange(t *testing.T) {
	cases := map[int32]bool{0: false, 1: true, 80: true, 1023: true, 8080: true, 65535: true, 65536: false}
	for port, valid := range cases {
		if err := ValidatePort(port); (err == nil) != valid {
			t.Errorf("ValidatePort(%d) = %v, want valid %v", port, err, valid)
		}
	}
}

func TestServiceDeploymentSpecValidatesCommand(t *testing.T) {
	tooMany := make([]string, maxCommandItems+1)
	for i := range tooMany {
		tooMany[i] = "-v"
	}
	cases := map[string]struct {
		command, args []string
		valid         bool
	}{
		"image defaults":        {valid: true},
		"args only":             {args: []string{"-text=hello", ""}, valid: true},
		"command and args":      {command: []string{"/http-echo"}, args: []string{"-listen=:8080"}, valid: true},
		"empty command entry":   {command: []string{"/bin/sh", ""}},
		"too many command":      {command: tooMany},
		"too many args":         {args: tooMany},
		"most entries accepted": {command: tooMany[1:], args: tooMany[1:], valid: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := ServiceDeploymentSpec{
				Platform: testPlatform,
				Image:    "hashicorp/http-echo:1.0",
				Command:  tc.command,
				Args:     tc.args,
			}
			if err := validateServiceDeploymentSpec(&spec); (err == nil) != tc.valid {
				t.Errorf("validate = %v, want valid %v", err, tc.valid)
			}
		})
	}
}

func TestValidateEnvAcceptsEmptyValue(t *testing.T) {
	if err := ValidateEnv(map[string]string{"FEATURE_FLAGS": ""}); err != nil {
		t.Fatalf("empty value rejected: %v", err)
	}
	if err := ValidateEnv(map[string]string{"1BAD": ""}); err == nil {
		t.Fatal("invalid name accepted")
	}
}

func TestHealthCheckTimeoutStaysBelowTheInterval(t *testing.T) {
	cases := map[string]struct {
		interval, timeout int32
		wantErr           bool
	}{
		"timeout below interval":  {interval: 10, timeout: 9},
		"timeout equals interval": {interval: 10, timeout: 10, wantErr: true},
		"timeout above interval":  {interval: 10, timeout: 30, wantErr: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			health := &HealthCheckSpec{Path: "/ready", Interval: c.interval, Timeout: c.timeout, FailThreshold: 3}
			err := health.Validate()
			if (err != nil) != c.wantErr {
				t.Fatalf("Validate() = %v, want error %t", err, c.wantErr)
			}
			want := "healthCheck.timeout must be less than healthCheck.interval"
			if err != nil && !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not name the timeout and the interval", err)
			}
		})
	}
}

func TestManualJobValidate(t *testing.T) {
	spec := validJob()
	spec.Schedule = ""
	if err := spec.Validate(); err != nil {
		t.Fatalf("manual job rejected: %v", err)
	}
}
