package resource

import (
	"testing"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
)

func TestBuildBuilder(t *testing.T) {
	repository := new("acme/web")
	for name, tc := range map[string]struct {
		build *buildv1.Build
		want  string
	}{
		"upload without a Dockerfile":          {&buildv1.Build{SourceSize: 10}, "Railpack"},
		"repository before its download":       {&buildv1.Build{GitRepository: repository}, ""},
		"downloaded repository, no Dockerfile": {&buildv1.Build{GitRepository: repository, SourceSize: 10}, "Railpack"},
		"repository with a set Dockerfile": {
			&buildv1.Build{GitRepository: repository, DockerfilePath: new("Dockerfile")}, "Dockerfile",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := buildBuilder(tc.build); got != tc.want {
				t.Errorf("buildBuilder = %q, want %q", got, tc.want)
			}
		})
	}
}
