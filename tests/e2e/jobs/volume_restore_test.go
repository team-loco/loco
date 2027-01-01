package jobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	// postgresUser is the user of the image's server.
	postgresUser = 70
	// balances is the same number four times in an intact pgbench database, whatever ran on it.
	balances = "SELECT (SELECT sum(abalance) FROM pgbench_accounts) || ' ' " +
		"|| (SELECT sum(bbalance) FROM pgbench_branches) || ' ' " +
		"|| (SELECT sum(tbalance) FROM pgbench_tellers) || ' ' " +
		"|| (SELECT sum(delta) FROM pgbench_history)"
)

var errNotYet = errors.New("not yet")

// TestALostDatabaseIsRestored copies the disk of a PostgreSQL server that transactions run on, loses the disk, and
// starts another server on a new volume with that copy. The controller is killed during the restore.
func TestALostDatabaseIsRestored(t *testing.T) {
	w := p.NewTenant(t)
	t.Cleanup(func() {
		if t.Failed() {
			p.LogKubectl(t, "get volumesnapshotcontents,volumesnapshots -A -o yaml",
				"-n e2e-volumes logs deployment/driver -c hostpath --tail=40",
				"-n "+copyNamespace+" get jobs,pods,pvc -o wide", "get pv -o wide",
				"-n "+p.Namespace+" logs deployment/loco-controller --tail=100",
				"-n "+w.Namespace+" get placements,pods,pvc -o wide")
		}
	})
	setBackupKeys(t, platform.BackupSecretKey)
	source := createDatabase(t, w, "source", "--region", p.Region, "--size", "1Gi")
	source.awaitServer(t)
	source.exec(t, "pgbench -i -s 5 -q")
	source.exec(t, "pgbench -n -c 2 -T 900 >/dev/null 2>&1 &")
	volume := &backedUpVolume{w: w, id: source.volumeID, phases: map[string]bool{}}
	volume.makeDue(t)
	backup := volume.awaitCopy(t)
	volume.awaitCleanup(t)
	before := source.transactions(t)
	source.awaitReported(t, backup.ID)
	chosen := "source-data/" + backup.ID[:12]
	listed := w.MustLoco(t, t.TempDir(), "volume", "backups", "source-data")
	if !strings.Contains(listed.Stdout, chosen) {
		t.Fatalf("loco volume backups does not list %s:\n%s", chosen, listed.Stdout)
	}

	source.deleteServer(t)
	p.MustKubectl(t, "-n", w.Namespace, "delete", "pvc", v1alpha1.VolumeClaimName(source.volumeID), "--timeout=3m")

	restored := createDatabase(t, w, "restored", "--from-backup", chosen)
	platform.Eventually(t, volumeCopyTimeout, "the restore to begin", func(ctx context.Context) error {
		placement, err := p.Placement(ctx, restored.volumeID, w.EnvironmentID)
		if err != nil {
			return err
		}
		if placement.Status.Backups == nil || placement.Status.Backups.Running == nil {
			return errNotYet
		}
		return nil
	})
	if !restored.volume(t).GetRestoring() {
		t.Error("the volume does not say that its files are being restored")
	}
	p.MustKubectl(t, "-n", p.Namespace, "delete", "pod", "-l", "app.kubernetes.io/name=loco-controller",
		"--grace-period=0", "--force")
	restored.awaitServer(t)
	platform.Eventually(
		t,
		volumeCopyTimeout,
		"the volume to say that its files are there",
		func(context.Context) error {
			if restored.volume(t).GetRestoring() {
				return errNotYet
			}
			return nil
		},
	)

	restored.exec(t, "pg_amcheck --install-missing --heapallindexed --parent-check")
	sums := strings.Fields(restored.query(t, balances))
	if len(sums) != 4 || len(slices.Compact(sums)) != 1 {
		t.Errorf("the restored database's balances are %q, want one number", sums)
	}
	if kept := restored.transactions(t); kept == 0 || kept >= before {
		t.Errorf("the restored database has %d transactions, want some of the %d made by the copy's end", kept, before)
	}

	restored.deleteServer(t)
	w.DeleteVolume(t, source.volumeID, "source-data")
	w.DeleteVolume(t, restored.volumeID, "restored-data")
	awaitNoVolumes(t, w)
	if left := volume.storedCopies(t); left != "" {
		t.Errorf("the store still holds the deleted volume's copies %q", left)
	}
}

// database is a PostgreSQL service with its volume.
type database struct {
	w         *platform.Workspace
	serviceID string
	volumeID  string
}

// createDatabase creates the volume with the CLI, empty or from a copy, and deploys the server on it at once.
func createDatabase(t *testing.T, w *platform.Workspace, name string, volumeFlags ...string) *database {
	t.Helper()
	d := &database{w: w}
	created := w.MustLoco(t, t.TempDir(),
		append([]string{"volume", "create", name + "-data", "-o", "json"}, volumeFlags...)...)
	volume := &resourcev1.CreateResourceResponse{}
	if err := protojson.Unmarshal([]byte(created.Stdout), volume); err != nil {
		t.Fatalf("read the volume of %s: %v\n%s", name, err, created.Stdout)
	}
	d.volumeID = volume.GetResourceId()
	d.serviceID = createResource(t, w, name, resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
		&resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
			Routing: &resourcev1.RoutingConfig{Port: new(int32(5432))},
			Regions: map[string]*resourcev1.RegionTarget{
				p.Region: {Enabled: true, Cpu: "100m", Memory: "256Mi", MinReplicas: 1, MaxReplicas: 1},
			},
		}}})
	if _, err := p.User.Resource.UpdateResource(t.Context(), &resourcev1.UpdateResourceRequest{
		ResourceId: d.serviceID, EnvironmentId: w.EnvironmentID,
		RunRevision: d.configuration(t, d.serviceID).GetRunRevision(),
		Run: &resourcev1.RunSettings{
			Build: &deploymentv1.BuildSource{Type: "image", Image: p.PostgresImage},
			Env:   map[string]string{"POSTGRES_HOST_AUTH_METHOD": "trust"},
			Volume: &deploymentv1.VolumeMount{
				VolumeId: d.volumeID,
				Path:     "/var/lib/postgresql",
				User:     new(int64(postgresUser)),
			},
		},
	}); err != nil {
		t.Fatalf("save the run settings of %s: %v", name, err)
	}
	if _, err := p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
		ResourceId: d.serviceID, EnvironmentId: w.EnvironmentID,
	}); err != nil {
		t.Fatalf("deploy %s: %v", name, err)
	}
	return d
}

func createResource(
	t *testing.T, w *platform.Workspace, name string, kind resourcev1.ResourceType, spec *resourcev1.ResourceSpec,
) string {
	t.Helper()
	created, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
		WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, Name: name, Type: kind, Spec: spec,
	})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return created.GetResourceId()
}

func (d *database) configuration(t *testing.T, id string) *resourcev1.ResourceEnvironment {
	t.Helper()
	got, err := p.User.Resource.GetResource(t.Context(), &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: id},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, configuration := range got.GetResource().GetEnvironments() {
		if configuration.GetEnvironmentId() == d.w.EnvironmentID {
			return configuration
		}
	}
	t.Fatalf("resource %s has no configuration", id)
	return nil
}

func (d *database) volume(t *testing.T) *resourcev1.VolumeState {
	t.Helper()
	return d.configuration(t, d.volumeID).GetVolume()
}

func (d *database) execArgs(script string) []string {
	return []string{
		"-n", d.w.Namespace, "exec", "deployment/" + v1alpha1.PlacementName(d.serviceID), "--",
		"env", "PGUSER=postgres", "PGDATABASE=postgres", "PGHOST=127.0.0.1", "sh", "-c", script,
	}
}

func (d *database) exec(t *testing.T, script string) string {
	t.Helper()
	return strings.TrimSpace(p.MustKubectl(t, d.execArgs(script)...))
}

func (d *database) query(t *testing.T, sql string) string {
	t.Helper()
	return d.exec(t, fmt.Sprintf("psql -qAt -v ON_ERROR_STOP=1 -c %q", sql))
}

// transactions is how many pgbench transactions have been committed.
func (d *database) transactions(t *testing.T) int {
	t.Helper()
	count, err := strconv.Atoi(d.query(t, "SELECT count(*) FROM pgbench_history"))
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func (d *database) awaitServer(t *testing.T) {
	t.Helper()
	platform.Eventually(t, volumeCopyTimeout, "the database server", func(ctx context.Context) error {
		_, err := p.Kubectl(ctx, d.execArgs("psql -qAt -c 'SELECT 1'")...)
		return err
	})
}

// awaitReported waits until the API lists the copy.
func (d *database) awaitReported(t *testing.T, id string) {
	t.Helper()
	platform.Eventually(t, volumeCopyTimeout, "the API to list the copy", func(ctx context.Context) error {
		listed, err := p.User.Resource.ListVolumeBackups(ctx, &resourcev1.ListVolumeBackupsRequest{
			ResourceId: d.volumeID, EnvironmentId: d.w.EnvironmentID,
		})
		if err != nil {
			return err
		}
		for _, backup := range listed.GetBackups().GetBackups() {
			if backup.GetId() == id {
				return nil
			}
		}
		return fmt.Errorf("%w: %v", errNotYet, listed)
	})
}

// deleteServer deletes the service and waits until its volume is free.
func (d *database) deleteServer(t *testing.T) {
	t.Helper()
	if _, err := p.User.Resource.DeleteResource(t.Context(), &resourcev1.DeleteResourceRequest{
		ResourceId: d.serviceID,
	}); err != nil {
		t.Fatalf("delete the service: %v", err)
	}
	platform.Eventually(t, volumeCopyTimeout, "the server to stop", func(ctx context.Context) error {
		pods, err := p.Kubectl(ctx, "-n", d.w.Namespace, "get", "pods", "-o", "name",
			"-l", "app="+v1alpha1.PlacementName(d.serviceID))
		if err != nil {
			return err
		}
		if user := d.volume(t).GetUsedBy(); user != nil || strings.TrimSpace(pods) != "" {
			return fmt.Errorf("%w: %v %s", errNotYet, user, pods)
		}
		return nil
	})
}
