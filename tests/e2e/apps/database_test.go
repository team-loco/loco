package apps

import (
	"context"
	"fmt"
	"strings"
	"testing"

	databasev1 "github.com/team-loco/loco/gen/go/loco/database/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// TestDatabasesKeepWhatAnotherServiceWrites creates each database in one call, and writes to it from a second
// service that only has the reference to its connection string. The databases run one after the other, so one
// node has room for each.
func TestDatabasesKeepWhatAnotherServiceWrites(t *testing.T) {
	t.Parallel()
	const database = "orders-db"
	w := p.NewTenant(t)
	for _, test := range []struct {
		engine   databasev1.DatabaseEngine
		variable string
		// write, read and the command with a wrong password run in the second service, with the connection
		// string in $URL. read prints kept.
		write, read string
		// refused is what the read prints with a wrong password.
		refused string
	}{
		{
			engine: databasev1.DatabaseEngine_DATABASE_ENGINE_POSTGRESQL, variable: "DATABASE_URL",
			write:   `psql "$URL" -c "CREATE TABLE files (name text)" -c "INSERT INTO files VALUES ('kept')"`,
			read:    `psql "$URL" -Atc "SELECT name FROM files"`,
			refused: "password authentication failed",
		},
		{
			engine: databasev1.DatabaseEngine_DATABASE_ENGINE_REDIS, variable: "REDIS_URL",
			write:   `redis-cli --no-auth-warning -u "$URL" SET file kept`,
			read:    `redis-cli --no-auth-warning -u "$URL" GET file`,
			refused: "WRONGPASS",
		},
		{
			engine: databasev1.DatabaseEngine_DATABASE_ENGINE_MONGODB, variable: "MONGO_URL",
			write:   `mongosh "$URL" --quiet --eval 'db.files.insertOne({ name: "kept" })'`,
			read:    `mongosh "$URL" --quiet --eval 'print(db.files.findOne()?.name)'`,
			refused: "Authentication failed",
		},
	} {
		t.Run(strings.TrimPrefix(test.engine.String(), "DATABASE_ENGINE_"), func(t *testing.T) {
			created, err := p.User.Database.CreateDatabase(t.Context(), &databasev1.CreateDatabaseRequest{
				EnvironmentId: w.EnvironmentID, Name: database, Engine: test.engine, Region: p.Region, DiskGib: 1,
			})
			if err != nil {
				t.Fatalf("create the database: %v", err)
			}
			server := &volumeApp{w: w, serviceID: created.GetServiceId(), volumeID: created.GetVolumeId()}
			client := &volumeApp{w: w}
			client.serviceID = client.create(t, "client", resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
				&resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
					Regions: map[string]*resourcev1.RegionTarget{p.Region: {
						Enabled: true, Cpu: "50m", Memory: "256Mi", MinReplicas: 1, MaxReplicas: 1,
					}},
				}}},
			)
			if _, err = p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
				ResourceId: client.serviceID, EnvironmentId: w.EnvironmentID,
				Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{
					Service: &deploymentv1.ServiceDeploymentSpec{
						Build: &deploymentv1.BuildSource{
							Type: imageBuild,
							Image: environmentConfiguration(
								t,
								server.serviceID,
								w.EnvironmentID,
							).GetRun().
								GetBuild().
								GetImage(),
						},
						Command: []string{"sleep", "infinity"},
						Env:     map[string]string{"URL": "${{ " + database + "." + test.variable + " }}"},
					},
				}},
			}); err != nil {
				t.Fatalf("deploy the second service: %v", err)
			}
			client.waitOutput(t, test.write, "")
			client.waitOutput(t, test.read, "kept")

			p.MustKubectl(t, "-n", w.Namespace, "delete", "pod", server.exec(t, "hostname"))
			client.waitOutput(t, test.read, "kept")

			wrong := `URL=$(echo "$URL" | sed 's/:[^:@/]*@/:wrong@/'); ` + test.read + " 2>&1 || true"
			if out := client.exec(t, "sh", "-c", wrong); !strings.Contains(out, test.refused) ||
				strings.Contains(out, "kept") {
				t.Errorf("read with a wrong password = %q, want %q", out, test.refused)
			}
			if routes := p.MustKubectl(
				t, "-n", w.Namespace, "get", "httproute", "-o", "name",
			); strings.Contains(routes, server.serviceID) {
				t.Errorf("routes = %s, want none for the database", routes)
			}

			for _, id := range []string{client.serviceID, server.serviceID} {
				if _, err = p.User.Resource.DeleteResource(
					t.Context(), &resourcev1.DeleteResourceRequest{ResourceId: id},
				); err != nil {
					t.Fatalf("delete a service: %v", err)
				}
			}
			w.DeleteVolume(t, server.volumeID, database+"-data")
			w.MustLoco(t, t.TempDir(), "secret", "unset", "ORDERS_DB_PASSWORD")
		})
	}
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
