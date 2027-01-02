package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	databasev1 "github.com/team-loco/loco/gen/go/loco/database/v1"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
)

const (
	databaseName   = "orders-db"
	databaseVolume = "orders-db-volume"
	databaseSecret = "ORDERS_DB_PASSWORD" //nolint:gosec // the name of a secret
)

type databaseFixture struct {
	*volumeFixture

	secrets  *SecretServer
	resolver *fakeResolver
	server   *DatabaseServer
}

func newDatabaseFixture(t *testing.T) *databaseFixture {
	t.Helper()
	f := &databaseFixture{volumeFixture: newVolumeApplyFixture(t), resolver: &fakeResolver{digest: testDigest}}
	f.secrets = NewSecretServer(f.pool, f.queries, f.provider, testSecretConfig(), limits.Defaults())
	f.server = NewDatabaseServer(f.pool, f.resources, NewDeploymentServer(
		f.pool, f.queries, f.resolver, testRegistryHost, testServiceDefaults(), testClusterSilentAfter,
		testMaxPlacementBytes, limits.Defaults(), nil,
	), f.secrets)
	return f
}

func databaseRequest(f *databaseFixture) *databasev1.CreateDatabaseRequest {
	return &databasev1.CreateDatabaseRequest{
		EnvironmentId: f.envID.String(), Name: databaseName, Region: testRegion, DiskGib: 10,
		Engine: databasev1.DatabaseEngine_DATABASE_ENGINE_POSTGRESQL,
	}
}

// stored counts what a database would add, with the environment's revision.
func (f *databaseFixture) stored(t *testing.T) [4]int64 {
	t.Helper()
	var counts [4]int64
	if err := f.pool.QueryRow(t.Context(), "SELECT (SELECT count(*) FROM resources), (SELECT count(*) FROM secrets), "+
		"(SELECT count(*) FROM deployment_requests), (SELECT revision FROM environments WHERE id = $1)", f.envID,
	).Scan(&counts[0], &counts[1], &counts[2], &counts[3]); err != nil {
		t.Fatal(err)
	}
	return counts
}

func TestCreateDatabaseDeploysEachEngineWithItsVolumeAndPassword(t *testing.T) {
	t.Parallel()
	//nolint:gosec // references, not a password
	const password, host = "${{ secrets.ORDERS_DB_PASSWORD }}", "${{ orders-db.PRIVATE_HOST }}:${{ orders-db.PORT }}"
	for name, test := range map[string]struct {
		engine       databasev1.DatabaseEngine
		port         int32
		mount, size  string
		args         []string
		env          map[string]string
		imageVolumes []string
	}{
		"PostgreSQL": {
			engine: databasev1.DatabaseEngine_DATABASE_ENGINE_POSTGRESQL, port: 5432, mount: "/var/lib/postgresql as 999",
			size: "1 x 500m and 1Gi",
			env: map[string]string{
				"POSTGRES_PASSWORD": password,
				databaseURLName:     "postgresql://postgres:" + password + "@" + host + "/postgres",
			},
			imageVolumes: []string{"/var/lib/postgresql"},
		},
		"Redis": {
			engine: databasev1.DatabaseEngine_DATABASE_ENGINE_REDIS, port: 6379, mount: "/data as 999",
			size: "1 x 100m and 256Mi",
			args: []string{
				"redis-server", "--appendonly", "yes", "--maxmemory", "192mb", "--requirepass", "$(REDIS_PASSWORD)",
			},
			env: map[string]string{
				"REDIS_PASSWORD": password, "REDIS_URL": "redis://default:" + password + "@" + host,
			},
		},
		"MongoDB": {
			engine: databasev1.DatabaseEngine_DATABASE_ENGINE_MONGODB, port: 27017, mount: "/data/db as 999",
			size: "1 x 500m and 1Gi",
			args: []string{"mongod", "--quiet"},
			env: map[string]string{
				"MONGO_INITDB_ROOT_USERNAME": "root", "MONGO_INITDB_ROOT_PASSWORD": password,
				"MONGO_URL": "mongodb://root:" + password + "@" + host + "/?authSource=admin",
			},
			imageVolumes: []string{"/data/configdb", "/data/db"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDatabaseFixture(t)
			f.resolver.volumes = test.imageVolumes
			req := databaseRequest(f)
			req.Engine = test.engine
			created, err := f.server.CreateDatabase(f.as(t, genDb.ScopeWrite), req)
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			f.useFileService(t, databaseName)
			volume, _ := f.resourceByName(t, databaseVolume)
			f.volumeID = volume.ID
			if created.GetServiceId() != f.resourceID.String() || created.GetVolumeId() != volume.ID.String() {
				t.Errorf("created = %v, want the service and its volume", created)
			}
			if user := f.attachedTo(t); user != databaseName {
				t.Errorf("the volume is attached to %q, want %s", user, databaseName)
			}

			deployment, err := f.queries.GetDeploymentByID(t.Context(), *f.placement(t, f.clusterID).DeploymentID)
			if err != nil {
				t.Fatal(err)
			}
			spec, err := converter.StoredDeploymentSpec(deployment, genDb.ResourceTypeService)
			if err != nil {
				t.Fatal(err)
			}
			service := spec.GetService()
			if service.GetPort() != test.port || !slices.Equal(service.GetArgs(), test.args) ||
				!maps.Equal(service.GetEnv(), test.env) {
				t.Errorf(
					"service = %v, want port %d, args %v and variables %v",
					service,
					test.port,
					test.args,
					test.env,
				)
			}
			mount := service.GetVolume()
			if got := fmt.Sprintf("%s as %d", mount.GetPath(), mount.GetUser()); got != test.mount {
				t.Errorf("mount = %s, want %s", got, test.mount)
			}
			region := service.GetRegions()[testRegion]
			size := fmt.Sprintf("%d x %s and %s", region.GetMaxReplicas(), region.GetCpu(), region.GetMemory())
			if size != test.size {
				t.Errorf("size = %s, want %s", size, test.size)
			}
			run := storedRunOf(t, f.deployFixture, f.resourceID, f.envID)
			if !maps.Equal(run.GetEnv(), test.env) || run.GetVolume().GetVolumeId() != volume.ID.String() {
				t.Errorf("settings = %v, want what the deployment runs", run)
			}
			if f.count(t, "SELECT count(*) FROM resource_domains WHERE resource_id = $1") != 0 {
				t.Error("the database has a public address")
			}
		})
	}
}

func TestEachDatabaseGetsItsOwnPassword(t *testing.T) {
	t.Parallel()
	f := newDatabaseFixture(t)
	for _, name := range []string{databaseName, "other-db"} {
		req := databaseRequest(f)
		req.Name = name
		if _, err := f.server.CreateDatabase(f.as(t, genDb.ScopeWrite), req); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	_, dek, err := environmentDEK(t.Context(), f.queries, f.provider, f.envID)
	if err != nil {
		t.Fatal(err)
	}
	env, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.queries.ListSecretCiphertexts(t.Context(), genDb.ListSecretCiphertextsParams{
		EnvironmentID: f.envID, Names: []string{databaseSecret, "OTHER_DB_PASSWORD"},
	})
	if err != nil || len(rows) != 2 {
		t.Fatalf("secrets = %d, %v, want one for each database", len(rows), err)
	}
	passwords := map[string]bool{}
	for _, row := range rows {
		password, openErr := openSecret(dek, secretTarget{env: env}, row)
		if openErr != nil || len(password) < 26 {
			t.Errorf("password of %s has %d characters, %v, want at least 26", row.Name, len(password), openErr)
		}
		passwords[string(password)] = true
	}
	if len(passwords) != 2 {
		t.Error("two databases have one password")
	}
}

func TestARefusedDatabaseLeavesNothing(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		prepare func(t *testing.T, f *databaseFixture)
		change  func(req *databasev1.CreateDatabaseRequest)
		caller  func(t *testing.T, f *databaseFixture) context.Context
		code    connect.Code
		detail  string
	}{
		"a service has the name": {
			change: func(req *databasev1.CreateDatabaseRequest) { req.Name = planSvc },
			code:   connect.CodeAlreadyExists, detail: planSvc + " is a service",
		},
		"a service has the name only in another environment": {
			prepare: func(t *testing.T, f *databaseFixture) {
				t.Helper()
				if _, err := f.server.CreateDatabase(f.as(t, genDb.ScopeWrite), databaseRequest(f)); err != nil {
					t.Fatal(err)
				}
				f.envID = f.addEnvironment(t, "staging")
			},
			code: connect.CodeAlreadyExists, detail: "its environments share their names",
		},
		"the volume's name is taken": {
			prepare: func(t *testing.T, f *databaseFixture) {
				t.Helper()
				if _, err := f.createVolume(t, databaseVolume, 1, f.envID); err != nil {
					t.Fatal(err)
				}
			},
			code: connect.CodeAlreadyExists, detail: databaseVolume,
		},
		"the secret exists": {
			prepare: func(t *testing.T, f *databaseFixture) {
				t.Helper()
				if _, err := f.secrets.SetSecrets(f.as(t, genDb.ScopeWrite), &secretv1.SetSecretsRequest{
					EnvironmentId: f.envID.String(), Values: map[string]string{databaseSecret: "chosen by hand"},
				}); err != nil {
					t.Fatal(err)
				}
			},
			code: connect.CodeAlreadyExists, detail: databaseSecret,
		},
		"the name is too long": {
			change: func(req *databasev1.CreateDatabaseRequest) { req.Name = strings.Repeat("d", 57) },
			code:   connect.CodeInvalidArgument, detail: "56 characters",
		},
		"the name has no Latin letter": {
			change: func(req *databasev1.CreateDatabaseRequest) { req.Name = "база" },
			code:   connect.CodeInvalidArgument, detail: "start with a letter from a to z",
		},
		"the name is a reserved one": {
			change: func(req *databasev1.CreateDatabaseRequest) { req.Name = "Secrets" },
			code:   connect.CodeInvalidArgument, detail: "choose another name",
		},
		"the name starts with a digit": {
			change: func(req *databasev1.CreateDatabaseRequest) { req.Name = "1db" },
			code:   connect.CodeInvalidArgument, detail: "start with a letter from a to z",
		},
		"the secret's name is kept for buckets": {
			change: func(req *databasev1.CreateDatabaseRequest) { req.Name = "loco-bucket-files" },
			code:   connect.CodeInvalidArgument, detail: "Loco keeps this name",
		},
		"no such region": {
			change: func(req *databasev1.CreateDatabaseRequest) { req.Region = "nowhere" },
			code:   connect.CodeFailedPrecondition, detail: "nowhere",
		},
		"the region has no storage": {
			prepare: func(t *testing.T, f *databaseFixture) {
				t.Helper()
				f.exec(t, "UPDATE clusters SET volumes = false")
			},
			code: connect.CodeFailedPrecondition, detail: "no storage for volumes",
		},
		"the organization's volume storage is used up": {
			prepare: func(t *testing.T, f *databaseFixture) {
				t.Helper()
				f.setLimit(t, limits.VolumeStorageGiB, 1)
			},
			change: func(req *databasev1.CreateDatabaseRequest) { req.DiskGib = 2 },
			code:   connect.CodeResourceExhausted, detail: "LOCO_LIMIT_VOLUME_STORAGE_GIB",
		},
		"the volume is larger than one may be": {
			change: func(req *databasev1.CreateDatabaseRequest) { req.DiskGib = 2000 },
			code:   connect.CodeResourceExhausted, detail: "LOCO_LIMIT_MAX_VOLUME_SIZE_GIB",
		},
		"no node has room for the service": {
			prepare: func(t *testing.T, f *databaseFixture) {
				t.Helper()
				f.reportRoom(t, 100)
			},
			code: connect.CodeFailedPrecondition, detail: "not enough free room",
		},
		"the registry does not answer": {
			prepare: func(t *testing.T, f *databaseFixture) { t.Helper(); f.resolver.err = errors.New("registry down") },
			code:    connect.CodeUnavailable, detail: "try again in a few minutes",
		},
		"the organization is suspended": {
			prepare: func(t *testing.T, f *databaseFixture) {
				t.Helper()
				f.exec(t, "UPDATE organizations SET suspended_at = now(), suspension_reason = 'unpaid'")
			},
			code: connect.CodeFailedPrecondition, detail: "unpaid",
		},
		"the workspace has room for the service and not for the volume": {
			prepare: func(t *testing.T, f *databaseFixture) {
				t.Helper()
				limits.ResourcesPerWorkspace.Set(f.resources.counts, int32(f.stored(t)[0])+1)
			},
			code: connect.CodeResourceExhausted, detail: "LOCO_LIMIT_RESOURCES_PER_WORKSPACE",
		},
		"the environment has no room for the secret": {
			prepare: func(t *testing.T, f *databaseFixture) {
				t.Helper()
				limits.SecretsPerEnvironment.Set(f.secrets.counts, 1)
				if _, err := f.secrets.SetSecrets(f.as(t, genDb.ScopeWrite), &secretv1.SetSecretsRequest{
					EnvironmentId: f.envID.String(), Values: map[string]string{"OTHER": "value"},
				}); err != nil {
					t.Fatal(err)
				}
			},
			code: connect.CodeResourceExhausted, detail: "LOCO_LIMIT_SECRETS_PER_ENVIRONMENT",
		},
		"the caller only reads": {
			caller: func(t *testing.T, f *databaseFixture) context.Context { t.Helper(); return f.as(t, genDb.ScopeRead) },
			code:   connect.CodePermissionDenied,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDatabaseFixture(t)
			if test.prepare != nil {
				test.prepare(t, f)
			}
			req := databaseRequest(f)
			if test.change != nil {
				test.change(req)
			}
			ctx := f.as(t, genDb.ScopeWrite)
			if test.caller != nil {
				ctx = test.caller(t, f)
			}
			before := f.stored(t)
			_, err := f.server.CreateDatabase(ctx, req)
			wantDetail(t, err, test.code, test.detail)
			if after := f.stored(t); after != before {
				t.Errorf("resources, secrets, deployments and revision = %v, want %v as before", after, before)
			}
		})
	}
}

func TestAnEnginesImageIsReadOncePerProcess(t *testing.T) {
	t.Parallel()
	f := newDatabaseFixture(t)
	create := func(name string) error {
		req := databaseRequest(f)
		req.Name = name
		_, err := f.server.CreateDatabase(f.as(t, genDb.ScopeWrite), req)
		return err
	}
	wantCode(t, create(planSvc), connect.CodeAlreadyExists)
	if len(f.resolver.calls) != 0 {
		t.Errorf("a taken name read %v from the registry", f.resolver.calls)
	}
	f.resolver.err = errors.New("registry down")
	wantCode(t, create(databaseName), connect.CodeUnavailable)
	f.resolver.err = nil
	for _, name := range []string{databaseName, "other-db", strings.Repeat("d", 56)} {
		if err := create(name); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	if len(f.resolver.calls) != 2 {
		t.Errorf("registry reads = %v, want the failed one and one more", f.resolver.calls)
	}
}

func TestAnotherServiceGetsTheDatabasesConnectionString(t *testing.T) {
	t.Parallel()
	f := newDatabaseFixture(t)
	created, err := f.server.CreateDatabase(f.as(t, genDb.ScopeWrite), databaseRequest(f))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.deployVariables(t, uuid.MustParse(created.GetServiceId()), map[string]string{
		"ORDERS": ref(databaseName, databaseURLName),
	}); err != nil {
		t.Fatal(err)
	}
	want := "postgresql://postgres:${{ secrets.ORDERS_DB_PASSWORD }}@orders-db:5432/postgres"
	if got := f.placement(t, f.clusterID).SecretEnv["ORDERS"]; got != want {
		t.Errorf("ORDERS = %s, want %s", got, want)
	}
}

func TestCreateDatabaseIsInTheAuditLog(t *testing.T) {
	t.Parallel()
	f := newDatabaseFixture(t)
	ctx := f.as(t, genDb.ScopeWrite)
	var before int64
	if err := f.pool.QueryRow(t.Context(), "SELECT max(seq) FROM audit_log").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := f.server.CreateDatabase(ctx, databaseRequest(f)); err != nil {
		t.Fatal(err)
	}
	rows, err := f.pool.Query(
		t.Context(),
		"SELECT action || ' ' || target_name FROM audit_log WHERE seq > $1 ORDER BY seq",
		before,
	)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		audit.ResourceCreated + " " + databaseName,
		audit.DeploymentRequested + " ", audit.ResourceCreated + " " + databaseVolume,
		audit.SecretSet + " prod", audit.DeploymentRequested + " ",
	}
	if !slices.Equal(got, want) {
		t.Errorf("audit log = %q, want %q", got, want)
	}
}

func TestGetConfigListsTheDatabases(t *testing.T) {
	t.Parallel()
	f := newDatabaseFixture(t)
	config, err := NewConfigServer(ConfigSettings{ServiceDefaults: testServiceDefaults()}, f.queries).
		GetConfig(t.Context(), &configv1.GetConfigRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(config.GetDatabases()))
	for _, d := range config.GetDatabases() {
		got = append(got, fmt.Sprintf(
			"%s %s %s %s %d", d.GetEngine(), d.GetVersion(), d.GetCpu(), d.GetMemory(), d.GetDefaultDiskGib(),
		))
	}
	want := []string{
		"DATABASE_ENGINE_POSTGRESQL 18 500m 1Gi 10", "DATABASE_ENGINE_REDIS 8 100m 256Mi 1",
		"DATABASE_ENGINE_MONGODB 8 500m 1Gi 10",
	}
	if !slices.Equal(got, want) {
		t.Errorf("databases = %q, want %q", got, want)
	}
}

func TestTwoCreatesOfOneDatabaseMakeOne(t *testing.T) {
	t.Parallel()
	f := newDatabaseFixture(t)
	ctx := f.as(t, genDb.ScopeWrite)
	results := make(chan error, 2)
	for range cap(results) {
		go func() {
			_, err := f.server.CreateDatabase(ctx, databaseRequest(f))
			results <- err
		}()
	}
	var refused int
	for range cap(results) {
		if err := <-results; err != nil {
			wantCode(t, err, connect.CodeAlreadyExists)
			refused++
		}
	}
	if refused != 1 {
		t.Errorf("%d creates were refused, want 1", refused)
	}
}

func TestOutputsSayWhichVariablesConnectToTheirOwnResource(t *testing.T) {
	t.Parallel()
	f := newDatabaseFixture(t)
	if _, err := f.server.CreateDatabase(f.as(t, genDb.ScopeWrite), databaseRequest(f)); err != nil {
		t.Fatal(err)
	}
	f.saveSettings(t, f.resourceID, map[string]string{
		"OWN_URL": "tcp://${{ svc.PRIVATE_HOST }}:${{ svc.PORT }}", "LOG_LEVEL": "quiet",
		databaseURLName: "postgresql://${{ orders-db.PRIVATE_HOST }}/postgres",
	})
	connections := map[string]string{}
	for _, resource := range f.listOutputs(t).GetResources() {
		for _, output := range resource.GetOutputs() {
			if output.GetConnection() {
				connections[resource.GetResourceSlug()+"."+output.GetKey()] = output.GetValue()
			}
		}
	}
	want := map[string]string{
		"orders-db.DATABASE_URL": "postgresql://postgres:${{ secrets.ORDERS_DB_PASSWORD }}@orders-db:5432/postgres",
		"svc.OWN_URL":            "tcp://svc:9090",
	}
	if !maps.Equal(connections, want) {
		t.Errorf("connections = %v, want %v", connections, want)
	}
}
