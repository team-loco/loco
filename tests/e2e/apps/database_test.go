package apps

import (
	"context"
	"fmt"
	"strings"
	"testing"

	databasev1 "github.com/team-loco/loco/gen/go/loco/database/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const databaseName = "orders-db"

// databaseApp is a database and a second service of its environment, which has the connection string in $URL.
type databaseApp struct {
	databaseEngine

	server, client *volumeApp
	// image is the image the database runs; the second service takes its tools from it.
	image string
}

type databaseEngine struct {
	engine   databasev1.DatabaseEngine
	variable string
	folder   string
	// write and read run with the connection string in $URL. read prints kept.
	write, read string
	// noPassword and wrongPassword are in what read prints without a password and with a wrong one.
	noPassword, wrongPassword string
	// cleanStart is in the log of a start after a clean stop, and recovery in the log of any other start.
	cleanStart, recovery string
}

// TestDatabasesKeepWhatAnotherServiceWrites runs before the parallel tests of the suite: the databases reserve
// more than a quarter of the node.
func TestDatabasesKeepWhatAnotherServiceWrites(t *testing.T) {
	before := storedRoom(t)
	t.Run("engines", func(t *testing.T) {
		t.Run("PostgreSQL", testPostgreSQL)
		t.Run("Redis", testRedis)
		t.Run("MongoDB", testMongoDB)
	})
	// The next tests measure and use this room, so it returns before this test ends.
	for node, room := range before {
		waitRoom(t, node, room, "once the databases are deleted")
	}
}

func testPostgreSQL(t *testing.T) {
	t.Parallel()
	d := newDatabaseApp(t, databaseEngine{
		engine: databasev1.DatabaseEngine_DATABASE_ENGINE_POSTGRESQL, variable: "DATABASE_URL",
		folder:     "/var/lib/postgresql",
		write:      `psql -w "$URL" -c "CREATE TABLE files (name text)" -c "INSERT INTO files VALUES ('kept')"`,
		read:       `psql -w "$URL" -Atc "SELECT name FROM files"`,
		noPassword: "no password supplied", wrongPassword: "password authentication failed",
		cleanStart: "database system was shut down at", recovery: "automatic recovery in progress",
	})
	d.check(t)

	run := environmentConfiguration(t, d.server.serviceID, d.server.w.EnvironmentID).GetRun()
	d.deleteServices(t)
	replacement := *d.server
	replacement.serviceID = startService(t, d.server.w, databaseName, &deploymentv1.ServiceDeploymentSpec{
		Build: run.GetBuild(), Port: new(int32(5432)), Args: run.GetArgs(), Env: run.GetEnv(), Volume: run.GetVolume(),
	})
	replacement.waitOutput(t, `URL="$DATABASE_URL"; `+d.read, "kept")
	deleteService(t, replacement.serviceID)
	d.deleteVolume(t)
}

func testRedis(t *testing.T) {
	t.Parallel()
	d := newDatabaseApp(t, databaseEngine{
		engine: databasev1.DatabaseEngine_DATABASE_ENGINE_REDIS, variable: "REDIS_URL", folder: "/data",
		write:      `redis-cli --no-auth-warning -u "$URL" SET file kept`,
		read:       `redis-cli --no-auth-warning -u "$URL" GET file`,
		noPassword: "NOAUTH", wrongPassword: "WRONGPASS",
		cleanStart: "DB loaded from append only file", recovery: "AOF loaded anyway",
	})
	d.check(t)

	w := d.server.w
	created, err := p.User.Environment.CreateEnvironment(t.Context(), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: w.ID, Name: "other",
	})
	if err != nil {
		t.Fatal(err)
	}
	other := *w
	other.EnvironmentID = created.GetEnvironmentId()
	other.Namespace = p.EnvironmentNamespace(other.EnvironmentID)
	outsider := &volumeApp{w: &other, serviceID: startService(t, &other, "outsider", idle(d.image, nil))}
	ping := "timeout 10 redis-cli -h " + serviceIP(t, w.Namespace, databaseName) + " PING 2>&1 || true"
	d.client.waitOutput(t, ping, "NOAUTH Authentication required.")
	outsider.waitOutput(t, "echo started", "started")
	if out := outsider.exec(t, "sh", "-c", ping); strings.Contains(out, "NOAUTH") {
		t.Errorf("a service of another environment reached the database: %q", out)
	}

	if _, err = p.User.Environment.AddResource(t.Context(), &environmentv1.AddResourceRequest{
		EnvironmentId: other.EnvironmentID, ResourceId: d.server.serviceID, SourceEnvironmentId: w.EnvironmentID,
	}); err != nil {
		t.Fatalf("add the database to the other environment: %v", err)
	}
	added := &volumeApp{w: &other, serviceID: d.server.serviceID, volumeID: d.server.volumeID}
	added.deploy(t)
	added.waitOutput(t, `redis-cli --no-auth-warning -u "$REDIS_URL" DBSIZE`, "0")
	if mounts := added.exec(t, "grep", "-c", " "+d.folder+" ", "/proc/mounts"); mounts != "1" {
		t.Errorf("%s is mounted %s times in the other environment, want its volume there", d.folder, mounts)
	}
	d.client.waitOutput(t, d.read, "kept")
	d.deleteServices(t)
	d.deleteVolume(t)
	other.DeleteVolume(t, added.volumeID, databaseName+"-volume")
}

func testMongoDB(t *testing.T) {
	t.Parallel()
	d := newDatabaseApp(t, databaseEngine{
		engine: databasev1.DatabaseEngine_DATABASE_ENGINE_MONGODB, variable: "MONGO_URL", folder: "/data/db",
		write:      `mongosh "$URL" --quiet --eval 'db.files.insertOne({ name: "kept" })'`,
		read:       `mongosh "$URL" --quiet --eval 'print(db.files.findOne()?.name)'`,
		noPassword: "requires authentication", wrongPassword: "Authentication failed",
		cleanStart: `"Startup from clean shutdown?":true`, recovery: "Detected unclean shutdown",
	})
	d.check(t)
	// MongoDB sizes its cache by the limit it finds.
	d.client.waitOutput(t, `mongosh "$URL" --quiet --eval 'print(Number(db.hostInfo().system.memLimitMB))'`, "1024")
	d.deleteServices(t)
	d.deleteVolume(t)
}

func newDatabaseApp(t *testing.T, engine databaseEngine) *databaseApp {
	t.Helper()
	w := p.NewTenant(t)
	created, err := p.User.Database.CreateDatabase(t.Context(), &databasev1.CreateDatabaseRequest{
		EnvironmentId: w.EnvironmentID, Name: databaseName, Engine: engine.engine, Region: p.Region, DiskGib: 1,
	})
	if err != nil {
		t.Fatalf("create the database: %v", err)
	}
	d := &databaseApp{
		databaseEngine: engine,
		server:         &volumeApp{w: w, serviceID: created.GetServiceId(), volumeID: created.GetVolumeId()},
		image: environmentConfiguration(
			t,
			created.GetServiceId(),
			w.EnvironmentID,
		).GetRun().
			GetBuild().
			GetImage(),
	}
	d.client = &volumeApp{w: w, serviceID: startService(t, w, "client", idle(d.image, map[string]string{
		"URL": "${{ " + databaseName + "." + engine.variable + " }}",
		// mongosh prints a warning when it cannot write to its home folder.
		"HOME": "/tmp",
	}))}
	return d
}

// check writes from the second service and reads the data again after a redeploy and after the replica's
// deletion. Only the password opens the database, and its files are on the volume.
func (d *databaseApp) check(t *testing.T) {
	t.Helper()
	d.client.waitOutput(t, d.write, "")
	d.client.waitOutput(t, d.read, "kept")
	for refused, credentials := range map[string]string{d.noPassword: "", d.wrongPassword: `\1:wrong@`} {
		url := `URL=$(echo "$URL" | sed 's#//\([^:]*\):[^@]*@#//` + credentials + `#'); `
		if out := d.client.exec(t, "sh", "-c", url+d.read+" 2>&1 || true"); !strings.Contains(out, refused) {
			t.Errorf("read with the credentials %q = %q, want %q", credentials, out, refused)
		}
	}
	if mounts := d.server.exec(t, "grep", "-c", " "+d.folder+" ", "/proc/mounts"); mounts != "1" {
		t.Errorf("%s is mounted %s times, want the volume there", d.folder, mounts)
	}
	owners := d.server.exec(t, "sh", "-c", "find "+d.folder+" -mindepth 1 -printf '%U\\n' | sort -u")
	if owners != "999" {
		t.Errorf("owners of the files = %q, want 999", owners)
	}

	d.server.deploy(t)
	d.client.waitOutput(t, d.read, "kept")
	d.wantCleanStart(t)
	p.MustKubectl(t, "-n", d.server.w.Namespace, "delete", "pod", d.server.exec(t, "hostname"))
	d.client.waitOutput(t, d.read, "kept")
	d.wantCleanStart(t)

	routes := p.MustKubectl(t, "-n", d.server.w.Namespace, "get", "httproute", "-o", "name")
	if strings.Contains(routes, d.server.serviceID) {
		t.Errorf("routes = %s, want none for the database", routes)
	}
}

func (d *databaseApp) wantCleanStart(t *testing.T) {
	t.Helper()
	log := p.MustKubectl(t, "-n", d.server.w.Namespace, "logs", "deployment/"+loco.PlacementName(d.server.serviceID))
	if !strings.Contains(log, d.cleanStart) || strings.Contains(log, d.recovery) {
		t.Errorf("the log does not show a start after a clean stop:\n%s", log)
	}
}

// deleteServices deletes the second service before the database it refers to.
func (d *databaseApp) deleteServices(t *testing.T) {
	t.Helper()
	deleteService(t, d.client.serviceID)
	deleteService(t, d.server.serviceID)
}

func (d *databaseApp) deleteVolume(t *testing.T) {
	t.Helper()
	d.server.w.DeleteVolume(t, d.server.volumeID, databaseName+"-volume")
}

func deleteService(t *testing.T, id string) {
	t.Helper()
	if _, err := p.User.Resource.DeleteResource(
		t.Context(),
		&resourcev1.DeleteResourceRequest{ResourceId: id},
	); err != nil {
		t.Fatalf("delete a service: %v", err)
	}
}

// idle waits for a stop signal in the image, so a test can run its tools.
func idle(image string, env map[string]string) *deploymentv1.ServiceDeploymentSpec {
	return &deploymentv1.ServiceDeploymentSpec{
		Build:   &deploymentv1.BuildSource{Type: imageBuild, Image: image},
		Command: []string{"sh", "-c", `trap "exit 0" TERM; while :; do sleep 1; done`}, Env: env,
	}
}

// startService creates a service with one replica and deploys it.
func startService(
	t *testing.T, w *platform.Workspace, name string, run *deploymentv1.ServiceDeploymentSpec,
) string {
	t.Helper()
	spec := &resourcev1.ServiceSpec{Regions: map[string]*resourcev1.RegionTarget{p.Region: {
		Enabled: true, Memory: "512Mi", MinReplicas: 1, MaxReplicas: 1,
	}}}
	if run.Port != nil {
		spec.Routing = &resourcev1.RoutingConfig{Port: run.Port}
	}
	id := (&volumeApp{w: w}).create(t, name, resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
		&resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: spec}})
	if _, err := p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
		ResourceId: id, EnvironmentId: w.EnvironmentID,
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: run}},
	}); err != nil {
		t.Fatalf("deploy %s: %v", name, err)
	}
	return id
}

// waitOutput runs the command in the service until it succeeds and prints want, or anything when want is empty.
func (a *volumeApp) waitOutput(t *testing.T, command, want string) {
	t.Helper()
	platform.Eventually(t, volumeTimeout, command, func(ctx context.Context) error {
		out, err := p.Kubectl(ctx, a.execArgs("sh", "-c", command)...)
		if err != nil || want != "" && strings.TrimSpace(out) != want {
			return fmt.Errorf("output = %q, want %q: %w", out, want, err)
		}
		return nil
	})
}
