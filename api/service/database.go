package service

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/database"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	databasev1 "github.com/team-loco/loco/gen/go/loco/database/v1"
	"github.com/team-loco/loco/gen/go/loco/database/v1/databasev1connect"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	databaseVolumeSuffix = "-data"
	databaseSecretSuffix = "_PASSWORD"
)

var (
	errDatabaseName = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a database's slug must be at most 58 characters, which leaves room for its volume's",
	)
	errDatabaseBucketName = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a database's slug cannot start with loco-bucket-, because its secret would have a name kept for buckets",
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
	if d.service, err = s.resources.checkNewResource(d.serviceRequest(req)); err != nil {
		return nil, err
	}
	slug := d.service.slug + databaseVolumeSuffix
	if !validResourceSlug(slug) {
		return nil, errDatabaseName
	}
	if d.volume, err = s.resources.checkNewResource(databaseVolumeRequest(req, slug)); err != nil {
		return nil, err
	}
	d.secret = strings.ToUpper(strings.ReplaceAll(d.service.slug, "-", "_")) + databaseSecretSuffix
	if strings.HasPrefix(d.secret, bucketSecretPrefix) {
		return nil, errDatabaseBucketName
	}
	d.image, err = pinBuildSource(
		ctx,
		s.deployments.queries,
		s.deployments.resolver,
		s.deployments.registryHost,
		uuid.Nil,
		&deploymentv1.BuildSource{
			Type:  buildSourceTypeImage,
			Image: d.engine.Image,
		},
		s.deployments.defaults.TargetPlatform,
	)
	if err != nil {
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
