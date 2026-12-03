package locofile

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testJobProduction = "production"
	testJobStaging    = "staging"
	testCPU           = "100m"
	testMemory        = "256Mi"
)

const jobFile = `version: 1
partial: api
jobs:
  nightly-backup:
    image: ghcr.io/acme/backup:1
    command: ["/app/backup", "--all"]
    schedule: "0 3 * * *"
    timezone: America/New_York
    timeout: 3600
    retries: 1
    env: { BUCKET: backups }
    regions:
      us-ca-1: { cpu: 100m, memory: 256Mi }
    environments:
      staging:
        schedule: "0 */6 * * *"
        paused: true
        regions:
          us-ca-1: { memory: 512Mi }
      dev:
        enabled: false
`

func TestParseJobs(t *testing.T) {
	file, err := Parse([]byte(jobFile))
	require.NoError(t, err)
	assert.Empty(t, file.Services)

	production, err := ResolveJobs(file, testJobProduction)
	require.NoError(t, err)
	backup := production["nightly-backup"]
	assert.Equal(t, "0 3 * * *", backup.Schedule)
	assert.Equal(t, "America/New_York", backup.Timezone)
	assert.Equal(t, int32(3600), *backup.Timeout)
	assert.Equal(t, int32(1), *backup.Retries)
	assert.False(t, backup.Paused)
	assert.Equal(t, []string{"/app/backup", "--all"}, backup.Command)
	assert.Equal(t, JobRegion{CPU: testCPU, Memory: testMemory}, backup.Regions[testRegion])

	staging, err := ResolveJobs(file, testJobStaging)
	require.NoError(t, err)
	assert.Equal(t, "0 */6 * * *", staging["nightly-backup"].Schedule)
	assert.True(t, staging["nightly-backup"].Paused)
	assert.Equal(t, JobRegion{CPU: testCPU, Memory: "512Mi"}, staging["nightly-backup"].Regions[testRegion])

	dev, err := ResolveJobs(file, "dev")
	require.NoError(t, err)
	assert.Empty(t, dev)
	assert.Equal(t, []string{"nightly-backup"}, Disabled(file, "dev"))

	services, err := Resolve(file, "production")
	require.NoError(t, err)
	assert.Empty(t, services)
}

func TestParseRejectsJobs(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		err  error
		path string
	}{
		{
			name: "replicas on a region",
			yaml: strings.Replace(jobFile, "{ cpu: 100m, memory: 256Mi }",
				"{ cpu: 100m, memory: 256Mi, replicas: { min: 1, max: 1 } }", 1),
			err: errUnknownKey,
		},
		{
			name: "a port",
			yaml: strings.Replace(jobFile, "    regions:", "    port: 8080\n    regions:", 1),
			err:  errUnknownKey,
		},
		{
			name: "region without memory",
			yaml: strings.Replace(jobFile, "{ cpu: 100m, memory: 256Mi }", "{ cpu: 100m }", 1),
			err:  ErrJobRegionIncomplete,
			path: "jobs.nightly-backup.regions.us-ca-1",
		},
		{
			name: "no regions",
			yaml: "version: 1\npartial: api\njobs:\n  job:\n    image: x\n    schedule: '@daily'\n",
			err:  ErrNoRegions,
			path: "jobs.job.regions",
		},
		{
			name: "too many retries",
			yaml: strings.Replace(jobFile, "retries: 1", "retries: 6", 1),
			err:  ErrJobRetries,
			path: "jobs.nightly-backup.retries",
		},
		{
			name: "timeout over a day",
			yaml: strings.Replace(jobFile, "timeout: 3600", "timeout: 86401", 1),
			err:  ErrJobTimeout,
			path: "jobs.nightly-backup.timeout",
		},
		{
			name: "image and dockerfile",
			yaml: strings.Replace(jobFile, "    image:", "    dockerfile: Dockerfile\n    image:", 1),
			err:  ErrImageWithBuild,
			path: "jobs.nightly-backup",
		},
		{
			name: "name a service uses",
			yaml: minimalFile + "jobs:\n  api:\n    image: x\n    schedule: '@daily'\n" +
				"    regions: { us-ca-1: { cpu: 100m, memory: 256Mi } }\n",
			err:  ErrNameTaken,
			path: "jobs.api",
		},
		{
			name: "name is not a DNS label",
			yaml: strings.Replace(jobFile, "  nightly-backup:", "  Nightly:", 1),
			err:  ErrInvalidName,
			path: "jobs.Nightly",
		},
		{
			name: "environments inside an override",
			yaml: jobFile + "      qa:\n        environments: {}\n",
			err:  ErrEnvironmentsInOverride,
			path: "jobs.nightly-backup.environments.qa.environments",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml))
			require.Error(t, err)
			require.ErrorIs(t, err, tt.err)
			if tt.path == "" {
				return
			}
			fieldErr, ok := errors.AsType[*FieldError](err)
			require.True(t, ok, "expected a FieldError, got %T: %v", err, err)
			assert.Equal(t, tt.path, fieldErr.Path)
		})
	}
}

func TestOverrideImageOfAJob(t *testing.T) {
	file, err := Parse([]byte(minimalFile + strings.TrimPrefix(jobFile, "version: 1\npartial: api\n")))
	require.NoError(t, err)

	data, err := OverrideImage(file, "nightly-backup", "production", "ghcr.io/acme/backup:2")
	require.NoError(t, err)
	overridden, err := Parse(data)
	require.NoError(t, err)

	jobs, err := ResolveJobs(overridden, "production")
	require.NoError(t, err)
	assert.Equal(t, "ghcr.io/acme/backup:2", jobs["nightly-backup"].Image)
	services, err := Resolve(overridden, "production")
	require.NoError(t, err)
	assert.Equal(t, "ghcr.io/acme/api:1", services["api"].Image)
}

func TestManualJob(t *testing.T) {
	for _, file := range []string{
		strings.Replace(jobFile, "    schedule: \"0 3 * * *\"\n", "", 1),
		strings.Replace(jobFile, "schedule: \"0 */6 * * *\"", "schedule: null", 1),
	} {
		parsed, err := Parse([]byte(file))
		require.NoError(t, err)
		require.NoError(t, validateAgainstSchema(t, compileSchema(t), file))
		env := testJobProduction
		if strings.Contains(file, "schedule: null") {
			env = testJobStaging
		}
		jobs, err := ResolveJobs(parsed, env)
		require.NoError(t, err)
		assert.Empty(t, jobs["nightly-backup"].Schedule)
	}
}
