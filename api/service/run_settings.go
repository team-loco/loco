package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// recordRunSettings stores what a deployment runs as the run settings of its resource in the
// environment, so they match the last deployment requested there. The stored row is read again
// because the deploy may have changed other settings in it since the caller loaded it.
func recordRunSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	run *resourcev1.RunSettings,
) error {
	config, err := resourceEnvironment(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return err
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return fmt.Errorf("decode resource environment spec: %w", err)
	}
	if proto.Equal(storedRun(spec), run) {
		return nil
	}
	var settings proto.Message
	if job := spec.GetJob(); job != nil {
		job.Run, settings = run, job
	} else {
		spec.GetService().Run, settings = run, spec.GetService()
	}
	data, err := protojson.Marshal(settings)
	if err != nil {
		return fmt.Errorf("marshal resource spec: %w", err)
	}
	if _, err = qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
		ResourceID: res.ID, EnvironmentID: environmentID, Spec: data, PausedByAuditID: config.JobPausedAuditID,
	}); err != nil {
		return fmt.Errorf("save run settings: %w", err)
	}
	return nil
}

// storedRun is the run settings of a service or job in one environment's configuration.
func storedRun(spec *resourcev1.ResourceSpec) *resourcev1.RunSettings {
	if job := spec.GetJob(); job != nil {
		return job.GetRun()
	}
	return spec.GetService().GetRun()
}

// serviceRun is the run settings a service deployment snapshot carries.
func serviceRun(service *deploymentv1.ServiceDeploymentSpec) *resourcev1.RunSettings {
	return &resourcev1.RunSettings{Build: runBuild(service.GetBuild()), Env: service.GetEnv(),
		Command: service.GetCommand(), Args: service.GetArgs()}
}

// jobRun is the run settings a job deployment snapshot carries.
func jobRun(job *deploymentv1.JobDeploymentSpec) *resourcev1.RunSettings {
	return &resourcev1.RunSettings{Build: runBuild(job.GetBuild()), Env: job.GetEnv(),
		Command: job.GetCommand(), Args: job.GetArgs()}
}

// runBuild is the image a deployment ran, without the entrypoint and cmd its pin read from the
// image config, which the next pin reads again.
func runBuild(build *deploymentv1.BuildSource) *deploymentv1.BuildSource {
	if build == nil {
		return nil
	}
	return &deploymentv1.BuildSource{Type: build.GetType(), Image: build.GetImage(), BuildId: build.BuildId}
}

// stateRun is the run settings loco.yaml declares for a service or job: its image, or for one
// built from source the build kept from the stored settings.
func stateRun(state configplan.State, kept *deploymentv1.BuildSource) *resourcev1.RunSettings {
	build := kept
	if state.Image != "" {
		build = &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: state.Image}
	}
	return &resourcev1.RunSettings{Build: build, Env: state.Env, Command: state.Command, Args: state.Args}
}
