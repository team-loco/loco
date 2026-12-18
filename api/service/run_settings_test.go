package service

import (
	"testing"

	"github.com/team-loco/loco/api/pkg/configplan"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/proto"
)

func TestSnapshotRunCopiesEveryRunSettingsField(t *testing.T) {
	t.Parallel()
	build := &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage, Entrypoint: []string{"/e"},
		Cmd: []string{"c"}}
	env := map[string]string{buildModeKey: releaseMode}
	want := &resourcev1.RunSettings{
		Build:   &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Env:     env,
		Command: []string{"/bin/server"},
		Args:    []string{"--a"},
	}
	for _, snapshot := range []proto.Message{
		&deploymentv1.ServiceDeploymentSpec{Build: build, Env: env, Command: want.GetCommand(), Args: want.GetArgs()},
		&deploymentv1.JobDeploymentSpec{Build: build, Env: env, Command: want.GetCommand(), Args: want.GetArgs()},
	} {
		fields := (&resourcev1.RunSettings{}).ProtoReflect().Descriptor().Fields()
		for i := range fields.Len() {
			field := fields.Get(i)
			from := snapshot.ProtoReflect().Descriptor().Fields().ByName(field.Name())
			if from == nil || from.Kind() != field.Kind() || from.Cardinality() != field.Cardinality() ||
				from.IsMap() != field.IsMap() {
				t.Fatalf(
					"%s has no field %s of the type RunSettings stores",
					snapshot.ProtoReflect().Descriptor().Name(),
					field.Name(),
				)
			}
			if !snapshot.ProtoReflect().Has(from) {
				t.Fatalf("test %s leaves %s unset", snapshot.ProtoReflect().Descriptor().Name(), field.Name())
			}
		}
		if got := snapshotRun(snapshot); !proto.Equal(got, want) {
			t.Fatalf("snapshotRun(%T) = %v, want %v", snapshot, got, want)
		}
	}
	if len(build.GetEntrypoint()) != 1 {
		t.Fatal("snapshotRun changed the snapshot's build")
	}
}

func TestStateRunKeepsOnlyASourceBuild(t *testing.T) {
	t.Parallel()
	source := &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: new(testDigest)}
	image := &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: pinnedTestImage}
	for _, test := range []struct {
		name   string
		state  configplan.State
		stored *deploymentv1.BuildSource
		want   *deploymentv1.BuildSource
	}{
		{name: "source keeps its build", stored: source, want: source},
		{name: "image to source clears the image", stored: image, want: nil},
		{name: "source to image", state: configplan.State{Image: pinnedTestImage}, stored: source, want: image},
		{name: "same image", state: configplan.State{Image: pinnedTestImage}, stored: image, want: image},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := stateRun(test.state, test.stored).GetBuild(); !proto.Equal(got, test.want) {
				t.Fatalf("build = %v, want %v", got, test.want)
			}
		})
	}
}
