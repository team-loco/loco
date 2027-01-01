package service

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect/v2"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var errRunRevisionMoved = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"the resource's run settings changed since they were loaded",
)

var errNothingToDeploy = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"no image is saved for this resource in the environment: deploy with a spec or save an image first",
)

var errBaseDeploymentMoved = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"the deployment this spec was edited from is not live in every requested region",
)

// portPath is the save_mask path of the port, which the environment's service settings store.
const portPath = "port"

// checkBaseDeployment refuses an edit of a deployment that is not live in every requested region.
// The caller holds the resource's lock.
func checkBaseDeployment(
	ctx context.Context,
	qtx *genDb.Queries,
	config genDb.ResourceEnvironment,
	req *deploymentv1.CreateDeploymentRequest,
) error {
	if req.GetBaseDeploymentId() == "" {
		return nil
	}
	base := uuid.MustParse(req.GetBaseDeploymentId())
	for _, region := range req.GetRegions() {
		live, err := qtx.GetLiveDeploymentForRegion(ctx, genDb.GetLiveDeploymentForRegionParams{
			ResourceID: config.ResourceID, EnvironmentID: config.EnvironmentID, Region: region,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errBaseDeploymentMoved
		}
		if err != nil {
			return fmt.Errorf("read the live deployment in %s: %w", region, err)
		}
		if live.Deployment.ID != base {
			return errBaseDeploymentMoved
		}
	}
	return nil
}

// requestedRun is the run settings a requested deployment stores: what it runs, or for an edit of a
// running deployment the stored ones with only the fields save_mask names taken from it.
func requestedRun(
	config genDb.ResourceEnvironment,
	req *deploymentv1.CreateDeploymentRequest,
	deployed proto.Message,
) (*resourcev1.RunSettings, error) {
	edited := snapshotRun(deployed)
	if req.GetBaseDeploymentId() == "" {
		return edited, nil
	}
	run, err := decodeRun(config.Run)
	if err != nil {
		return nil, err
	}
	target, source := run.ProtoReflect(), edited.ProtoReflect()
	for _, path := range req.GetSaveMask().GetPaths() {
		if path == portPath {
			continue
		}
		field := target.Descriptor().Fields().ByName(protoreflect.Name(path))
		target.Clear(field)
		if source.Has(field) {
			target.Set(field, source.Get(field))
		}
	}
	return run, nil
}

// storedDeploymentSpec is the request a deploy without a spec makes: the run settings stored for
// the resource in the environment, with everything else left to the stored configuration, and the
// run_revision it read them at.
func storedDeploymentSpec(
	ctx context.Context,
	q genDb.Querier,
	res genDb.Resource,
	environmentID uuid.UUID,
) (*deploymentv1.DeploymentSpec, int64, error) {
	config, err := resourceEnvironment(ctx, q, res.ID, environmentID)
	if err != nil {
		return nil, 0, err
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return nil, 0, fmt.Errorf("decode resource environment spec: %w", err)
	}
	run, err := decodeRun(config.Run)
	if err != nil {
		return nil, 0, err
	}
	if run.GetBuild() == nil {
		return nil, 0, errNothingToDeploy
	}
	if res.Type == genDb.ResourceTypeJob {
		job := &deploymentv1.JobDeploymentSpec{}
		copySameNamedFields(run, job)
		return &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{Job: job}}, config.RunRevision, nil
	}
	// A private service stores no routing, and a deploy of it carries no port.
	service := &deploymentv1.ServiceDeploymentSpec{}
	if routing := spec.GetService().GetRouting(); routing != nil {
		service.Port = routing.Port
	}
	copySameNamedFields(run, service)
	return &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
		config.RunRevision, nil
}

// checkRunRevision refuses a deploy of stored settings that a save replaced after the deploy read
// them, before the deploy stores its older copy over the save; loaded is 0 for a deploy with a spec.
func checkRunRevision(config genDb.ResourceEnvironment, loaded int64) error {
	if loaded != 0 && config.RunRevision != loaded {
		return errRunRevisionMoved
	}
	return nil
}

// recordRunSettings stores run as what the resource runs in the environment, and attaches its volume
// or detaches the one it leaves out. Run settings equal to the stored ones write nothing. A change
// moves run_revision, never the revision the region and job settings forms check.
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
	changed, err := qtx.SetResourceEnvironmentRun(ctx, genDb.SetResourceEnvironmentRunParams{
		Run: data, ResourceID: resourceID, EnvironmentID: environmentID,
	})
	if err != nil {
		return fmt.Errorf("save run settings: %w", err)
	}
	if changed == 0 {
		return nil
	}
	return syncVolumeMount(ctx, qtx, resourceID, environmentID, run.GetVolume())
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

// snapshotRun is the run settings a service or job deployment snapshot carries.
func snapshotRun(snapshot proto.Message) *resourcev1.RunSettings {
	run := &resourcev1.RunSettings{}
	copySameNamedFields(snapshot, run)
	run.Build = storedBuild(run.GetBuild())
	return run
}

// storedBuild is a pinned image as run settings store it, without the entrypoint and cmd its pin
// read from the image config, which the next pin reads again. It keeps the image's volumes, which the
// check of a mount needs where the stored image runs without another pin.
func storedBuild(pinned *deploymentv1.BuildSource) *deploymentv1.BuildSource {
	if pinned == nil {
		return nil
	}
	build := proto.CloneOf(pinned)
	build.Entrypoint, build.Cmd = nil, nil
	return build
}

// copySameNamedFields sets each field of to that from also has, by name, to a deep copy of from's
// value, and clears it where from leaves it unset. A run settings field and the deployment
// snapshot field of the same name hold the same type.
func copySameNamedFields(from, to proto.Message) {
	source, target := proto.CloneOf(from).ProtoReflect(), to.ProtoReflect()
	fields := target.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		sourceField := source.Descriptor().Fields().ByName(field.Name())
		switch {
		case sourceField == nil:
		case source.Has(sourceField):
			target.Set(field, source.Get(sourceField))
		default:
			target.Clear(field)
		}
	}
}

// specWithRun is a deployment snapshot that runs run with build, the pinned image, in the regions.
func specWithRun(
	snapshot *deploymentv1.DeploymentSpec,
	run *resourcev1.RunSettings,
	build *deploymentv1.BuildSource,
	regions []string,
) *deploymentv1.DeploymentSpec {
	spec := proto.CloneOf(snapshot)
	build = proto.CloneOf(build)
	if job := spec.GetJob(); job != nil {
		copySameNamedFields(run, job)
		job.Build, job.Regions = build, onlyRegions(job.GetRegions(), regions)
		return spec
	}
	service := spec.GetService()
	copySameNamedFields(run, service)
	service.Build, service.Regions = build, onlyRegions(service.GetRegions(), regions)
	return spec
}

// stateRun is the run settings loco.yaml declares for a service or job: its image, which the plan
// pinned by digest, or for a service built from source the stored build of it, if any, and mount.
func stateRun(
	state configplan.State, stored *resourcev1.RunSettings, mount *deploymentv1.VolumeMount,
) *resourcev1.RunSettings {
	run := &resourcev1.RunSettings{
		Env: state.Env, Command: state.Command, Args: state.Args, Volume: mount,
	}
	switch {
	case state.Image != "":
		run.Build = stateImage(state)
	case stored.GetBuild().GetType() == buildSourceTypeDockerfile:
		run.Build = stored.GetBuild()
	}
	return run
}

// stateImage is the image of a service or job of loco.yaml with the folders it declares with VOLUME.
func stateImage(state configplan.State) *deploymentv1.BuildSource {
	return &deploymentv1.BuildSource{
		Type: buildSourceTypeImage, Image: state.Image,
		Volumes: &deploymentv1.ImageVolumes{Paths: state.ImageVolumes},
	}
}
