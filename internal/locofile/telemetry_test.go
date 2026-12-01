package locofile

import (
	"errors"
	"testing"
)

func TestInjectionEnvironmentOverride(t *testing.T) {
	file, err := Parse([]byte(`version: 1
partial: apps
services:
  checkout:
    image: example.com/checkout:v1
    observability:
      injectOtel: true
    regions:
      us-ca-1: {cpu: 100m, memory: 64Mi, replicas: {min: 1, max: 1}}
    environments:
      overrides:
        observability:
          injectOtel: false
`))
	if err != nil {
		t.Fatal(err)
	}
	services, err := Resolve(file, "overrides")
	if err != nil {
		t.Fatal(err)
	}
	settings := services["checkout"].Observability
	if settings.InjectOtel == nil || *settings.InjectOtel {
		t.Fatalf("observability=%+v", settings)
	}
}

func TestTraceSamplingEnvironmentOverride(t *testing.T) {
	file, err := Parse([]byte(`version: 1
partial: apps
services:
  checkout:
    image: example.com/checkout:v1
    observability:
      traceSampling: 100
    regions:
      us-ca-1: {cpu: 100m, memory: 64Mi, replicas: {min: 1, max: 1}}
    environments:
      production:
        observability:
          traceSampling: 5
`))
	if err != nil {
		t.Fatal(err)
	}
	services, err := Resolve(file, "production")
	if err != nil {
		t.Fatal(err)
	}
	settings := services["checkout"].Observability
	if settings.TraceSampling == nil || *settings.TraceSampling != 5 || settings.InjectOtel != nil {
		t.Fatalf("observability=%+v", settings)
	}
}

func TestTraceSamplingOutsideAPercentIsRejected(t *testing.T) {
	for name, file := range map[string]string{
		"service": `version: 1
partial: apps
services:
  checkout:
    image: example.com/checkout:v1
    observability: {traceSampling: 101}
    regions:
      us-ca-1: {cpu: 100m, memory: 64Mi, replicas: {min: 1, max: 1}}
`,
		"override": `version: 1
partial: apps
services:
  checkout:
    image: example.com/checkout:v1
    regions:
      us-ca-1: {cpu: 100m, memory: 64Mi, replicas: {min: 1, max: 1}}
    environments:
      production:
        observability: {traceSampling: -1}
`,
		"cron": `version: 1
partial: apps
crons:
  backup:
    image: example.com/backup:v1
    schedule: "@daily"
    observability: {traceSampling: 101}
    regions:
      us-ca-1: {cpu: 100m, memory: 64Mi}
`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(file)); !errors.Is(err, ErrTraceSampling) {
				t.Fatalf("Parse() error = %v, want %v", err, ErrTraceSampling)
			}
		})
	}
}
