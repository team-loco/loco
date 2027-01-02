package locofile

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const volumeFile = `version: 1
partial: api
volumes:
  pgdata:
    region: us-ca-1
    size: 10Gi
    environments:
      staging: { size: 1Gi }
services:
  postgres:
    image: postgres:18
    port: 5432
    volume: { name: pgdata, path: /var/lib/postgresql, user: 999 }
    regions:
      us-ca-1: { cpu: 500m, memory: 1Gi, replicas: { min: 1, max: 1 } }
    environments:
      staging:
        volume: { user: 1000 }
      qa:
        volume: null
        regions:
          us-ca-1: { replicas: { max: 3 } }
`

func TestParseVolumes(t *testing.T) {
	file, err := Parse([]byte(volumeFile))
	require.NoError(t, err)
	mount := func(user int64) *VolumeMount {
		return &VolumeMount{Name: "pgdata", Path: "/var/lib/postgresql", User: &user}
	}
	for env, want := range map[string]struct {
		size  int32
		mount *VolumeMount
	}{
		testJobProduction: {10, mount(999)},
		testJobStaging:    {1, mount(1000)},
		"qa":              {10, nil},
	} {
		volumes, resolveErr := ResolveVolumes(file, env)
		require.NoError(t, resolveErr)
		assert.Equal(t, want.size, volumes["pgdata"].SizeGiB(), env)
		services, resolveErr := Resolve(file, env)
		require.NoError(t, resolveErr)
		assert.Equal(t, want.mount, services["postgres"].Volume, env)
	}
}

func TestParseRejectsVolumes(t *testing.T) {
	const backup = `jobs:
  backup:
    image: postgres:18
    volume: { name: pgdata, path: /data }
    regions: { us-ca-1: { cpu: 100m, memory: 128Mi } }
`
	const size, sizePath, regions = "size: 10Gi", "volumes.pgdata.size", "services.postgres.regions"
	for name, test := range map[string]struct {
		from, to string
		path     string
		want     error
	}{
		"a size with a fraction":  {size, "size: 1.5Gi", sizePath, ErrVolumeSize},
		"a size of zero":          {size, "size: 0Gi", sizePath, ErrVolumeSize},
		"a size in another unit":  {size, "size: 10G", sizePath, ErrVolumeSize},
		"no region":               {"    region: us-ca-1\n", "", "volumes.pgdata.region", ErrVolumeRegion},
		"no folder":               {"path: /var/lib/postgresql, ", "", "services.postgres.volume", ErrVolumeMount},
		"an undeclared volume":    {"name: pgdata", "name: other", postgresVolumeName, ErrVolumeUnknown},
		"a volume with two users": {"services:\n", backup + "services:\n", "jobs.backup.volume.name", ErrVolumeShared},
		"another region":          {"region: us-ca-1", "region: us-va-1", regions, ErrVolumeRegions},
		"two replicas":            {"max: 1 }", "max: 2 }", regions, ErrVolumeReplicas},
		"no replica":              {"min: 1", "min: 0", regions, ErrVolumeReplicas},
		"automatic scaling": {"max: 1 } }", "max: 1 }, autoscaling: { cpuTarget: 80 } }", regions,
			ErrVolumeReplicas},
		"two replicas in one environment": {"volume: { user: 1000 }",
			"regions: { us-ca-1: { replicas: { max: 2 } } }",
			"services.postgres.regions (environment staging)", ErrVolumeReplicas},
		"a name a service has": {"  pgdata:\n    region", "  postgres:\n    region", "volumes.postgres", ErrNameTaken},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, 1, strings.Count(volumeFile, test.from))
			_, err := Parse([]byte(strings.Replace(volumeFile, test.from, test.to, 1)))
			require.ErrorIs(t, err, test.want)
			assert.ErrorContains(t, err, test.path+": ")
		})
	}
}

func TestDisabledVolumeFollowsTheOverride(t *testing.T) {
	const off = "{ enabled: false }"
	mount := &VolumeMount{Name: "pgdata", Path: "/var/lib/postgresql", User: new(int64(999))}
	for name, test := range map[string]struct {
		override string
		want     *VolumeMount
	}{
		"the volume of the service": {off, mount},
		"no volume":                 {"{ enabled: false, volume: null }", nil},
	} {
		t.Run(name, func(t *testing.T) {
			file, err := Parse(
				[]byte(strings.Replace(volumeFile, "\n        volume: { user: 1000 }", " "+test.override, 1)),
			)
			require.NoError(t, err)
			require.Equal(t, []string{"postgres"}, Disabled(file, testJobStaging))
			got, err := DisabledVolume(file, "postgres", testJobStaging)
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

const definedVolumeFile = `version: 1
partial: api
services:
  postgres:
    image: postgres:18
    port: 5432
    volume: { size: 10Gi, path: /var/lib/postgresql, user: 999 }
    regions:
      us-ca-1: { cpu: 500m, memory: 1Gi, replicas: { min: 1, max: 1 } }
    environments:
      staging:
        volume: { size: 1Gi }
        regions:
          us-ca-1: null
          us-va-1: { cpu: 500m, memory: 1Gi, replicas: { min: 1, max: 1 } }
      qa: { volume: null }
      preview: { enabled: false }
jobs:
  report:
    image: busybox:1
    volume: { name: reports, size: 2Gi, path: /data }
    regions: { us-ca-1: { cpu: 100m, memory: 128Mi } }
`

const (
	defaultVolume      = "postgres-volume"
	jobVolume          = "reports"
	postgresVolumeName = "services.postgres.volume.name"
	reportVolumeName   = "jobs.report.volume.name"
)

func TestAServiceOrJobDefinesItsVolume(t *testing.T) {
	file, err := Parse([]byte(definedVolumeFile))
	require.NoError(t, err)
	reports := Volume{Region: testRegion, Size: "2Gi"}
	for env, want := range map[string]map[string]Volume{
		testJobProduction: {defaultVolume: {Region: testRegion, Size: "10Gi"}, jobVolume: reports},
		testJobStaging:    {defaultVolume: {Region: "us-va-1", Size: "1Gi"}, jobVolume: reports},
		"qa":              {jobVolume: reports},
		// A service that is off keeps its volume.
		"preview": {defaultVolume: {Region: testRegion, Size: "10Gi"}, jobVolume: reports},
	} {
		volumes, resolveErr := ResolveVolumes(file, env)
		require.NoError(t, resolveErr)
		assert.Equal(t, want, volumes, env)
	}
	services, err := Resolve(file, testJobProduction)
	require.NoError(t, err)
	assert.Equal(t, defaultVolume, services["postgres"].Volume.Name)
	off, err := DisabledVolume(file, "postgres", "preview")
	require.NoError(t, err)
	assert.Equal(t, defaultVolume, off.Name)
}

func TestParseRejectsVolumesAServiceDefines(t *testing.T) {
	const (
		size, sized = "size: 10Gi", ", size: 10Gi"
		regions     = "      us-ca-1: { cpu: 500m, memory: 1Gi, replicas: { min: 1, max: 1 } }\n    environments"
	)
	for name, test := range map[string]struct {
		from, to string
		path     string
		want     error
	}{
		"a size in another unit": {size, "size: 10G", "services.postgres.volume.size", ErrVolumeSize},
		"a size in another unit where the service is off": {
			"enabled: false", "enabled: false, volume: { size: 1G }",
			"services.postgres.volume.size (environment preview)", ErrVolumeSize,
		},
		"neither a name nor a size": {"size: 10Gi, ", "", "services.postgres.volume", ErrVolumeMount},
		"the volume of a service that is off": {
			"jobs:\n", "  other:\n    image: busybox:1\n    regions:\n" + strings.TrimSuffix(regions, "    environments") +
				"    environments: { preview: { volume: { name: postgres-volume, path: /data } } }\njobs:\n",
			"services.other.volume.name (environment preview)", ErrVolumeUnknown,
		},
		"two regions": {
			regions, "      us-va-1: { cpu: 500m, memory: 1Gi, replicas: { min: 1, max: 1 } }\n" + regions,
			"services.postgres.regions", ErrVolumeOneRegion,
		},
		"a name a job has":         {size, "name: report" + sized, postgresVolumeName, ErrNameTaken},
		"a name of another volume": {size, "name: reports" + sized, reportVolumeName, ErrNameTaken},
		"the volume of a service": {
			"name: reports, size: 2Gi", "name: postgres-volume", reportVolumeName, ErrVolumeUnknown,
		},
		"a name that is not a label": {size, "name: Data" + sized, postgresVolumeName, ErrInvalidName},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, 1, strings.Count(definedVolumeFile, test.from))
			_, err := Parse([]byte(strings.Replace(definedVolumeFile, test.from, test.to, 1)))
			require.ErrorIs(t, err, test.want)
			assert.ErrorContains(t, err, test.path+": ")
		})
	}
}
