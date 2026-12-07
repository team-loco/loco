package service

import (
	"testing"

	"buf.build/go/protovalidate"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
)

func TestCreateBuildPaths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		dockerfile *string
		context    string
		valid      bool
	}{
		{name: "default context", dockerfile: new(testDockerfile), valid: true},
		{name: "root context", dockerfile: new(testDockerfile), context: ".", valid: true},
		{name: "nested", dockerfile: new("deploy/Dockerfile"), context: "services/api", valid: true},
		{name: "spaces", dockerfile: new("deploy files/Dockerfile"), context: "service source", valid: true},
		{name: "railpack", context: ".", valid: true},
		{name: "empty dockerfile", dockerfile: new(""), context: "."},
		{name: "absolute dockerfile", dockerfile: new("/Dockerfile"), context: "."},
		{name: "parent dockerfile", dockerfile: new("../Dockerfile"), context: "."},
		{name: "nested parent dockerfile", dockerfile: new("deploy/../Dockerfile"), context: "."},
		{name: "dot dockerfile", dockerfile: new("."), context: "."},
		{name: "dot segment dockerfile", dockerfile: new("./Dockerfile"), context: "."},
		{name: "empty segment dockerfile", dockerfile: new("deploy//Dockerfile"), context: "."},
		{name: "trailing slash dockerfile", dockerfile: new("deploy/"), context: "."},
		{name: "absolute context", dockerfile: new(testDockerfile), context: "/services"},
		{name: "parent context", dockerfile: new(testDockerfile), context: "../services"},
		{name: "nested parent context", dockerfile: new(testDockerfile), context: "services/../api"},
		{name: "dot segment context", dockerfile: new(testDockerfile), context: "./services"},
		{name: "empty segment context", dockerfile: new(testDockerfile), context: "services//api"},
		{name: "trailing slash context", dockerfile: new(testDockerfile), context: "services/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := &buildv1.CreateBuildRequest{
				ResourceId:     "00000000-0000-7000-8000-000000000001",
				DockerfilePath: tc.dockerfile,
				Context:        tc.context,
				SourceSize:     1,
			}
			err := protovalidate.Validate(request)
			if (err == nil) != tc.valid {
				t.Fatalf(
					"dockerfile=%q context=%q valid=%t: %v",
					request.GetDockerfilePath(),
					tc.context,
					tc.valid,
					err,
				)
			}
		})
	}
}

func TestCreateBuildGitCommit(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		commit string
		valid  bool
	}{
		"sha-1":       {commit: "0123456789abcdef0123456789abcdef01234567", valid: true},
		"sha-256":     {commit: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", valid: true},
		"short":       {commit: "0123456"},
		"uppercase":   {commit: "0123456789ABCDEF0123456789ABCDEF01234567"},
		"branch name": {commit: "main"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			request := &buildv1.CreateBuildRequest{
				ResourceId:     "00000000-0000-7000-8000-000000000001",
				DockerfilePath: new(testDockerfile),
				SourceSize:     1,
				GitCommit:      &tc.commit,
			}
			err := protovalidate.Validate(request)
			if (err == nil) != tc.valid {
				t.Fatalf("commit=%q valid=%t: %v", tc.commit, tc.valid, err)
			}
		})
	}
}
