package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// deploymentIntent says who chose what a deployment runs. A requested deployment, which a deploy,
// redeploy, rollback, push or apply asks for, stores what it runs as the resource's run settings
// in the environment. A system deployment, which a region rollout, a scale or a cancel makes,
// leaves them as they are.
type deploymentIntent int

const (
	systemDeployment deploymentIntent = iota
	requestedDeployment
)

// recordRunSettings stores run as what the resource runs in the environment. Run settings equal to
// the stored ones write nothing. A change moves run_revision, never the revision the region and job
// settings forms check.
func recordRunSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
	run *resourcev1.RunSettings,
) error {
	data, err := protojson.Marshal(run)
	if err != nil {
		return fmt.Errorf("marshal run settings: %w", err)
	}
	if _, err = qtx.SetResourceEnvironmentRun(ctx, genDb.SetResourceEnvironmentRunParams{
		Run: data, ResourceID: resourceID, EnvironmentID: environmentID,
	}); err != nil {
		return fmt.Errorf("save run settings: %w", err)
	}
	return nil
}

// storedRun is the run settings stored for the resource in the environment.
func storedRun(
	ctx context.Context,
	q genDb.Querier,
	resourceID, environmentID uuid.UUID,
) (*resourcev1.RunSettings, error) {
	config, err := resourceEnvironment(ctx, q, resourceID, environmentID)
	if err != nil {
		return nil, err
	}
	return decodeRun(config.Run)
}

// decodeRun decodes the run column of a resource's settings in one environment.
func decodeRun(data []byte) (*resourcev1.RunSettings, error) {
	run := &resourcev1.RunSettings{}
	if err := protojson.Unmarshal(data, run); err != nil {
		return nil, fmt.Errorf("decode run settings: %w", err)
	}
	return run, nil
}

// snapshotRun is the run settings a service or job deployment snapshot carries: each RunSettings
// field copied from the snapshot field of the same name, and the image without the entrypoint and
// cmd its pin read from the image config, which the next pin reads again.
func snapshotRun(snapshot proto.Message) *resourcev1.RunSettings {
	run := &resourcev1.RunSettings{}
	source, target := snapshot.ProtoReflect(), run.ProtoReflect()
	fields := target.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if from := source.Descriptor().Fields().ByName(field.Name()); from != nil && source.Has(from) {
			target.Set(field, source.Get(from))
		}
	}
	run = proto.CloneOf(run)
	if run.GetBuild() != nil {
		run.Build.Entrypoint, run.Build.Cmd = nil, nil
	}
	return run
}

// stateRun is the run settings loco.yaml declares for a service or job: its image, which the plan
// pinned by digest, or for a service built from source the stored build of it, if any.
func stateRun(state configplan.State, stored *deploymentv1.BuildSource) *resourcev1.RunSettings {
	run := &resourcev1.RunSettings{Env: state.Env, Command: state.Command, Args: state.Args}
	switch {
	case state.Image != "":
		run.Build = &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: state.Image}
	case stored.GetType() == buildSourceTypeDockerfile:
		run.Build = stored
	}
	return run
}
