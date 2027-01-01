package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/database"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	databasev1 "github.com/team-loco/loco/gen/go/loco/database/v1"
	"github.com/team-loco/loco/gen/go/loco/database/v1/databasev1connect"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	databaseVolumeSuffix = "-data"
	databaseSecretSuffix = "_PASSWORD"
)

// publicDatabaseImage is the answer when an engine's image cannot be read.
const publicDatabaseImage = "could not read the database's image from its registry; try again in a few minutes"

var (
	errDatabaseName = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a database's name must start with a letter from a to z and have at most 58 characters, "+
			"because other services connect to it by that name",
	)
	errDatabaseNameReserved = rpcerr.NewCoded(
		connect.CodeInvalidArgument, "Loco keeps this name for itself; choose another name for the database",
	)
	errDatabaseNameTaken = rpcerr.NewCoded(
		connect.CodeAlreadyExists,
		"the workspace already has a resource with this name, and its environments share their names; "+
			"choose another name for the database, or add the existing one to this environment",
	)
	errDatabaseSecret = rpcerr.NewCoded(
		connect.CodeAlreadyExists,
		"the environment already has the secret that would hold the password; delete it or choose another name",
	)
)

// DatabaseServer implements the DatabaseService.
type DatabaseServer struct {
	databasev1connect.UnimplementedDatabaseServiceHandler
	db          *pgxpool.Pool
	resources   *ResourceServer
	deployments *DeploymentServer
	secrets     *SecretServer
	// images holds each engine's image as a deployment stores it. A digest names one content, so it stays valid.
	images sync.Map
}

// NewDatabaseServer creates a DatabaseServer that stores a database through the other servers.
func NewDatabaseServer(
	db *pgxpool.Pool, resources *ResourceServer, deployments *DeploymentServer, secrets *SecretServer,
) *DatabaseServer {
	return &DatabaseServer{db: db, resources: resources, deployments: deployments, secrets: secrets}
}

// newDatabase is a checked request for a database.
type newDatabase struct {
	engine    database.Engine
	target    secretTarget
	createdBy uuid.UUID
	volume    newResource
	service   newResource
	secret    string
	// image is the engine's image as a deployment stores it.
	image *deploymentv1.BuildSource
}

// CreateDatabase creates a volume, a service and a secret and deploys the service.
func (s *DatabaseServer) CreateDatabase(
	ctx context.Context, req *databasev1.CreateDatabaseRequest,
) (*databasev1.CreateDatabaseResponse, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	// Creating resources takes the same access as setting secrets.
	target, err := s.secrets.authorizeTarget(ctx, req.GetEnvironmentId(), actions.SetSecrets)
	if err != nil {
		return nil, err
	}
	d := newDatabase{target: target, createdBy: p.ActorID}
	index := slices.IndexFunc(database.Engines, func(e database.Engine) bool { return e.Engine == req.GetEngine() })
	if index < 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidRequest)
	}
	d.engine = database.Engines[index]
	if d.secret, err = s.checkName(ctx, target.env.WorkspaceID, req.GetName()); err != nil {
		return nil, err
	}
	if d.service, err = s.resources.checkNewResource(d.serviceRequest(req)); err != nil {
		return nil, err
	}
	volume := databaseVolumeRequest(req, d.service.slug+databaseVolumeSuffix)
	if d.volume, err = s.resources.checkNewResource(volume); err != nil {
		return nil, err
	}
	if d.image, err = s.image(ctx, d.engine); err != nil {
		return nil, err
	}
	var created *databasev1.CreateDatabaseResponse
	err = retryKeyChange(func() error {
		var createErr error
		created, createErr = s.create(ctx, d)
		return createErr
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// checkName refuses a name the workspace cannot give a database, and returns the name of its secret.
func (s *DatabaseServer) checkName(ctx context.Context, workspaceID uuid.UUID, name string) (string, error) {
	slug := locofile.Slug(name)
	if slug == "" || slug[0] < 'a' || len(slug+databaseVolumeSuffix) > locofile.MaxServiceNameLength {
		return "", errDatabaseName
	}
	secret := strings.ToUpper(strings.ReplaceAll(slug, "-", "_")) + databaseSecretSuffix
	if !validResourceSlug(slug) || strings.HasPrefix(secret, bucketSecretPrefix) {
		return "", errDatabaseNameReserved.Detail("%s", slug)
	}
	taken, err := s.resources.queries.GetResourceBySlugAndWorkspace(ctx, genDb.GetResourceBySlugAndWorkspaceParams{
		WorkspaceID: workspaceID, Slug: slug,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return secret, nil
	}
	if err != nil {
		return "", fmt.Errorf("get resource by slug: %w", err)
	}
	return "", errDatabaseNameTaken.Detail("%s is a %s", slug, taken.Type)
}

// image reads the engine's image from its registry the first time the process needs it.
func (s *DatabaseServer) image(ctx context.Context, engine database.Engine) (*deploymentv1.BuildSource, error) {
	stored, _ := s.images.Load(engine.Image)
	if known, found := stored.(*deploymentv1.BuildSource); found {
		return proto.CloneOf(known), nil
	}
	image, _, err := pinPublicImage(ctx, s.deployments.resolver, s.deployments.registryHost,
		&deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: engine.Image})
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, publicDatabaseImage).WithCause(err)
	}
	s.images.Store(engine.Image, proto.CloneOf(image))
	return image, nil
}

func (d newDatabase) serviceRequest(req *databasev1.CreateDatabaseRequest) *resourcev1.CreateResourceRequest {
	return &resourcev1.CreateResourceRequest{
		Name: req.GetName(), EnvironmentId: req.GetEnvironmentId(),
		Type: resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
			Routing: &resourcev1.RoutingConfig{Port: new(d.engine.Port)},
			Regions: map[string]*resourcev1.RegionTarget{req.GetRegion(): {
				Enabled: true, Cpu: d.engine.CPU, Memory: d.engine.Memory, MinReplicas: 1, MaxReplicas: 1,
			}},
		}}},
	}
}

func databaseVolumeRequest(
	req *databasev1.CreateDatabaseRequest, slug string,
) *resourcev1.CreateResourceRequest {
	return &resourcev1.CreateResourceRequest{
		Name: slug, EnvironmentId: req.GetEnvironmentId(),
		Type: resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{
			Volume: &deploymentv1.VolumeSpec{Region: req.GetRegion(), SizeGib: req.GetDiskGib()},
		}},
	}
}

// create stores the database in one transaction. It holds the locks of every write it makes, in their
// order, before the first one.
func (s *DatabaseServer) create(ctx context.Context, d newDatabase) (*databasev1.CreateDatabaseResponse, error) {
	env := d.target.env
	key, dek, err := environmentDEK(ctx, s.secrets.queries, s.secrets.provider, env.ID)
	if err != nil {
		return nil, err
	}
	defer secretkeys.Zero(dek)
	created := &databasev1.CreateDatabaseResponse{}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if lockErr := lockOrganization(ctx, qtx, env.WorkspaceID); lockErr != nil {
			return lockErr
		}
		if _, lockErr := qtx.LockWorkspaceForCreate(ctx, env.WorkspaceID); lockErr != nil {
			return fmt.Errorf("lock workspace: %w", lockErr)
		}
		if lockErr := lockWorkspaceEnvironments(ctx, qtx, env.WorkspaceID); lockErr != nil {
			return lockErr
		}
		if _, _, lockErr := s.secrets.lockTarget(ctx, qtx, d.target); lockErr != nil {
			return lockErr
		}
		serviceID, createErr := s.resources.createResource(ctx, qtx, env.WorkspaceID, d.createdBy, d.service)
		if createErr != nil {
			return createErr
		}
		volumeID, createErr := s.resources.createResource(ctx, qtx, env.WorkspaceID, d.createdBy, d.volume)
		if createErr != nil {
			return createErr
		}
		if createErr = s.storePassword(ctx, qtx, d, key, dek); createErr != nil {
			return createErr
		}
		created.ServiceId, created.VolumeId = serviceID.String(), volumeID.String()
		return s.deploy(ctx, qtx, d, serviceID, volumeID)
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (s *DatabaseServer) storePassword(
	ctx context.Context, qtx *genDb.Queries, d newDatabase, key genDb.EnvironmentKey, dek []byte,
) error {
	names := []string{d.secret}
	existing, err := qtx.ListSecretCiphertexts(ctx, genDb.ListSecretCiphertextsParams{
		EnvironmentID: d.target.env.ID, Names: names,
	})
	if err != nil {
		return fmt.Errorf("list secret ciphertexts: %w", err)
	}
	if len(existing) > 0 {
		return errDatabaseSecret.Detail("%s", d.secret)
	}
	_, err = s.secrets.storeSecrets(
		ctx, qtx, d.target, key, dek, names, map[string]string{d.secret: rand.Text()},
	)
	return err
}

func (s *DatabaseServer) deploy(
	ctx context.Context, qtx *genDb.Queries, d newDatabase, serviceID, volumeID uuid.UUID,
) error {
	service, err := qtx.GetResourceByID(ctx, serviceID)
	if err != nil {
		return fmt.Errorf("get service: %w", err)
	}
	spec := &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{
		Service: &deploymentv1.ServiceDeploymentSpec{
			Build: d.image, Port: new(d.engine.Port), Args: d.engine.Args, Env: d.engine.Env(d.service.slug, d.secret),
			Volume: &deploymentv1.VolumeMount{
				VolumeId: volumeID.String(), Path: d.engine.Folder, User: new(d.engine.User),
			},
		},
	}}
	_, err = s.deployments.deploy(ctx, qtx, deploymentRequest{
		req: &deploymentv1.CreateDeploymentRequest{
			ResourceId: serviceID.String(), EnvironmentId: d.target.env.ID.String(), Spec: spec,
		},
		resource: service, env: d.target.env, trigger: genDb.DeploymentTriggerDeploy,
		input: deploymentInput{spec: spec, platform: s.deployments.defaults.TargetPlatform},
	})
	return err
}

// databaseDefaults are the engines as GetConfig lists them.
func databaseDefaults() []*configv1.DatabaseConfig {
	configs := make([]*configv1.DatabaseConfig, 0, len(database.Engines))
	for _, engine := range database.Engines {
		configs = append(configs, &configv1.DatabaseConfig{
			Engine: engine.Engine, Version: engine.Version(),
			Cpu: engine.CPU, Memory: engine.Memory, DefaultDiskGib: engine.DiskGiB,
		})
	}
	return configs
}
