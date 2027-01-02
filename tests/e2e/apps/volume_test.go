package apps

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	corev1 "k8s.io/api/core/v1"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// volumeTimeout covers the time an old replica may take to stop and release the disk.
const volumeTimeout = 4 * time.Minute

// alertTimeout covers two of the API's one-minute alert evaluations.
const alertTimeout = 4 * time.Minute

// volumeFolder is where the tests mount a volume.
const volumeFolder = "/data"

// volumeApp is a service and the volume a test attaches to it.
type volumeApp struct {
	w         *platform.Workspace
	image     string
	env       map[string]string
	command   []string
	serviceID string
	volumeID  string
}

// TestVolumeKeepsFilesUntilItIsDeletedForGood attaches a volume to a service, finds a file again
// after a redeploy, and takes the volume through a refused delete, a detach, a delete, a restore and
// a permanent delete.
func TestVolumeKeepsFilesUntilItIsDeletedForGood(t *testing.T) {
	t.Parallel()
	const app, volume, file = "volume-app", "files", volumeFolder + "/kept"
	a := newVolumeApp(t, app, volume, p.PublicImage)

	a.saveRun(t, &deploymentv1.VolumeMount{VolumeId: a.volumeID, Path: volumeFolder, User: new(int64(101))})
	a.deploy(t)
	a.exec(t, "cp", "/etc/hostname", file)
	written := a.exec(t, "cat", file)
	listed := a.listedVolume(t)
	if listed.GetSizeGib() != 1 || listed.GetUsedBy().GetResourceId() != a.serviceID || listed.GetDeleteAfter() != nil {
		t.Fatalf("the listed volume = %v, want 1 GiB used by the service", listed)
	}
	a.deploy(t)
	if kept := a.exec(t, "cat", file); kept != written {
		t.Fatalf("%s after a redeploy = %q, want %q", file, kept, written)
	}
	p.MustKubectl(t, "-n", a.w.Namespace, "delete", "pod", a.exec(t, "hostname"))
	a.waitFile(t, file, written)
	if user := a.exec(t, "id", "-u"); user != "101" {
		t.Fatalf("the service runs as user %s, want 101", user)
	}

	if err := a.tryResize(t, 1025); err == nil || !strings.Contains(err.Error(), "a volume can have at most 1024 GiB") {
		t.Fatalf("grow the volume past the largest size = %v, want the limit", err)
	}
	a.resize(t, 2)
	// kind's storage class cannot grow a disk, which the volume says while it keeps its data.
	platform.Eventually(t, statusTimeout, "the volume to say its disk did not grow", func(context.Context) error {
		region := regionStatus(t, a.w, volume)
		if region.GetStatus() != resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED ||
			!strings.Contains(region.GetDetail(), "keeps its current size") {
			return fmt.Errorf("the volume is %v: %q", region.GetStatus(), region.GetDetail())
		}
		return nil
	})
	platform.Eventually(
		t,
		alertTimeout,
		"the install webhook to receive the alert on the disk",
		func(context.Context) error {
			for _, event := range p.Webhook.Events() {
				if event.Type == "alert.firing" && event.Data.Labels["alertname"] == "VolumeNotUpdated" {
					return nil
				}
			}
			return fmt.Errorf("no VolumeNotUpdated among %d events", len(p.Webhook.Events()))
		},
	)
	a.checkOperatorStorage(t)
	if kept := a.exec(t, "cat", file); kept != written {
		t.Fatalf("%s after the resize = %q, want %q", file, kept, written)
	}
	a.resize(t, 1)
	platform.Eventually(t, statusTimeout, "the volume to be healthy", func(context.Context) error {
		region := regionStatus(t, a.w, volume)
		if region.GetStatus() != resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY {
			return fmt.Errorf("the volume is %v: %q", region.GetStatus(), region.GetDetail())
		}
		return nil
	})

	if _, err := a.deleteVolume(t, volume); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("delete a volume in use = %v, want FAILED_PRECONDITION", err)
	}
	a.saveRun(t, nil)
	a.waitFree(t)
	deleted, err := a.deleteVolume(t, volume)
	if err != nil || deleted.GetDeleteAfter() == nil {
		t.Fatalf("delete the detached volume = %v, %v, want the time its disk goes", deleted, err)
	}
	// The database keeps microseconds.
	want := deleted.GetDeleteAfter().AsTime().Truncate(time.Microsecond)
	if gone := a.listedVolume(t).GetDeleteAfter().AsTime(); !gone.Equal(want) {
		t.Fatalf("the listed volume goes at %v, want %v", gone, want)
	}
	if _, err = p.User.Resource.RestoreVolume(t.Context(), &resourcev1.RestoreVolumeRequest{
		ResourceId: a.volumeID, EnvironmentId: a.w.EnvironmentID,
	}); err != nil {
		t.Fatalf("restore the volume: %v", err)
	}
	a.saveRun(t, &deploymentv1.VolumeMount{VolumeId: a.volumeID, Path: volumeFolder, User: new(int64(101))})
	a.waitFile(t, file, written)

	a.saveRun(t, nil)
	a.waitFree(t)
	a.w.DeleteVolume(t, a.volumeID, volume)
	platform.Eventually(t, volumeTimeout, "the disk to go", func(ctx context.Context) error {
		var claims corev1.PersistentVolumeClaimList
		if listErr := p.Get(ctx, &claims, "-n", a.w.Namespace, "persistentvolumeclaims"); listErr != nil {
			return listErr
		}
		for _, claim := range claims.Items {
			if claim.Name == loco.VolumeClaimName(a.volumeID) {
				return fmt.Errorf("claim %s is %s", claim.Name, claim.Status.Phase)
			}
		}
		return nil
	})
}

// TestLocoYAMLKeepsADroppedVolumesFiles deploys a service with a volume from loco.yaml, drops the volume from
// the file, restores it, and finds its file again once the file names it.
func TestLocoYAMLKeepsADroppedVolumesFiles(t *testing.T) {
	t.Parallel()
	const app, volume, file = "yaml-volume-app", "yaml-files", volumeFolder + "/kept"
	w := p.NewTenant(t)
	dir := t.TempDir()
	service := platform.ImageService(p.PublicImage)
	service.Volume = &locofile.VolumeMount{Name: volume, Path: volumeFolder, User: new(int64(101))}
	mounted := locofile.File{
		Partial:  app,
		Services: map[string]locofile.Service{app: service},
		Volumes:  map[string]locofile.Volume{volume: {Region: p.Region, Size: "1Gi"}},
	}
	service.Volume = nil
	dropped := locofile.File{Partial: app, Services: map[string]locofile.Service{app: service}}

	platform.WriteLocoFile(t, dir, mounted)
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	a := &volumeApp{w: w, serviceID: w.ResourceID(t, app), volumeID: w.ResourceID(t, volume)}
	a.exec(t, "cp", "/etc/hostname", file)
	written := a.exec(t, "cat", file)

	platform.WriteLocoFile(t, dir, dropped)
	if result := w.Loco(t.Context(), dir, nil, "deploy", "--yes"); result.Err == nil {
		t.Fatalf("dropped a volume without --confirm-destructive:\n%s", result.Output())
	}
	w.MustLoco(t, dir, "deploy", "--yes", "--wait", "--confirm-destructive")
	w.MustLoco(t, dir, "volume", "restore", volume)

	platform.WriteLocoFile(t, dir, mounted)
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	a.waitFile(t, file, written)

	platform.WriteLocoFile(t, dir, dropped)
	w.MustLoco(t, dir, "deploy", "--yes", "--wait", "--confirm-destructive")
	a.waitFree(t)
	w.MustLoco(t, dir, "volume", "delete", volume, "--now", "--yes")
}

// TestAServiceDefinesItsVolume deploys a service that defines its volume in loco.yaml, moves the definition under
// volumes and back without losing a file, and deletes the volume with the service's volume field.
func TestAServiceDefinesItsVolume(t *testing.T) {
	t.Parallel()
	const app, volume, size, file = "defined-volume", "defined-volume-volume", "1Gi", volumeFolder + "/kept"
	w := p.NewTenant(t)
	dir := t.TempDir()
	service := platform.ImageService(p.PublicImage)
	service.Volume = &locofile.VolumeMount{Size: size, Path: volumeFolder, User: new(int64(101))}
	defined := locofile.File{Partial: app, Services: map[string]locofile.Service{app: service}}
	service.Volume = &locofile.VolumeMount{Name: volume, Path: volumeFolder, User: new(int64(101))}
	separate := locofile.File{
		Partial:  app,
		Services: map[string]locofile.Service{app: service},
		Volumes:  map[string]locofile.Volume{volume: {Region: p.Region, Size: size}},
	}

	platform.WriteLocoFile(t, dir, defined)
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	a := &volumeApp{w: w, serviceID: w.ResourceID(t, app), volumeID: w.ResourceID(t, volume)}
	a.exec(t, "cp", "/etc/hostname", file)
	written := a.exec(t, "cat", file)

	for _, same := range []locofile.File{separate, defined} {
		platform.WriteLocoFile(t, dir, same)
		w.MustLoco(t, dir, "deploy", "--yes", "--wait")
		a.waitFile(t, file, written)
	}

	service.Volume = nil
	platform.WriteLocoFile(t, dir, locofile.File{Partial: app, Services: map[string]locofile.Service{app: service}})
	w.MustLoco(t, dir, "deploy", "--yes", "--wait", "--confirm-destructive")
	a.waitFree(t)
	w.MustLoco(t, dir, "volume", "delete", volume, "--now", "--yes")
}

// TestAVolumeAboveAFolderTheImageKeepsIsRefused uses an image that declares a folder with VOLUME: a mount above
// the folder is refused, one beside it is warned about, and a mount at it keeps its files.
func TestAVolumeAboveAFolderTheImageKeepsIsRefused(t *testing.T) {
	t.Parallel()
	const volume, file = "image-files", platform.VolumeImageFolder + "/kept"
	a := newVolumeApp(t, "volume-image", volume, p.VolumeImage)
	mount := &deploymentv1.VolumeMount{VolumeId: a.volumeID, Path: volumeFolder, User: new(int64(101))}
	err := a.trySaveRun(t, mount)
	if connect.CodeOf(err) != connect.CodeInvalidArgument ||
		!strings.Contains(err.Error(), platform.VolumeImageFolder) {
		t.Fatalf(
			"mount above the image's folder = %v, want INVALID_ARGUMENT that names %s",
			err,
			platform.VolumeImageFolder,
		)
	}
	mount.Path = "/beside"
	a.saveRun(t, mount)
	if got := strings.Join(a.volumeWarnings(t), "\n"); !strings.Contains(got, platform.VolumeImageFolder) {
		t.Errorf("a mount beside the image's folder warns %q, want it to name %s", got, platform.VolumeImageFolder)
	}
	mount.Path = platform.VolumeImageFolder
	a.saveRun(t, mount)
	if got := a.volumeWarnings(t); len(got) != 0 {
		t.Errorf("a mount at the image's folder warns %q, want nothing", got)
	}
	a.deploy(t)
	a.exec(t, "cp", "/etc/hostname", file)
	written := a.exec(t, "cat", file)
	p.MustKubectl(t, "-n", a.w.Namespace, "delete", "pod", a.exec(t, "hostname"))
	a.waitFile(t, file, written)

	a.saveRun(t, nil)
	a.waitFree(t)
	a.w.DeleteVolume(t, a.volumeID, volume)
}

// TestACopiedEnvironmentGetsAnEmptyVolume copies an environment whose service has a file on its volume: the service
// starts in the copy with an empty volume at the same folder, and the file stays where it was.
func TestACopiedEnvironmentGetsAnEmptyVolume(t *testing.T) {
	t.Parallel()
	const volume, file = "copied-files", volumeFolder + "/kept"
	a := newVolumeApp(t, "copied-volume-app", volume, p.PublicImage)
	a.saveRun(t, &deploymentv1.VolumeMount{VolumeId: a.volumeID, Path: volumeFolder, User: new(int64(101))})
	a.deploy(t)
	a.exec(t, "cp", "/etc/hostname", file)
	written := a.exec(t, "cat", file)

	created, err := p.User.Environment.CreateEnvironment(t.Context(), &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: a.w.ID, Name: "copy", SourceEnvironmentId: &a.w.EnvironmentID,
	})
	if err != nil {
		t.Fatalf("copy the environment: %v", err)
	}
	w := *a.w
	w.EnvironmentID = created.GetEnvironmentId()
	w.Namespace = p.EnvironmentNamespace(w.EnvironmentID)
	copied := *a
	copied.w = &w
	copied.deploy(t)
	if mounts := copied.exec(t, "grep", "-c", " "+volumeFolder+" ", "/proc/mounts"); mounts != "1" {
		t.Errorf("%s is mounted %s times in the copy, want its volume there", volumeFolder, mounts)
	}
	if files := copied.exec(t, "find", volumeFolder, "-type", "f"); files != "" {
		t.Errorf("the volume of the copy holds %q, want it empty", files)
	}
	copied.exec(t, "touch", volumeFolder+"/copy")
	if files := a.exec(t, "find", volumeFolder, "-type", "f"); files != file {
		t.Errorf("the volume of the source holds %q, want only %s", files, file)
	}
	if kept := a.exec(t, "cat", file); kept != written {
		t.Errorf("%s in the source = %q, want %q", file, kept, written)
	}

	deleteService(t, a.serviceID)
	for _, app := range []*volumeApp{a, &copied} {
		app.waitFree(t)
		app.w.DeleteVolume(t, app.volumeID, volume)
	}
}

// diskFull is what a service with a volume says when its process fails on a full disk.
const diskFull = "a disk is full; if it is the volume, make the volume larger"

// TestADatabaseThatFillsItsVolumeSaysADiskIsFull writes PostgreSQL's log until its volume is full, which ends
// the server and every restart.
func TestADatabaseThatFillsItsVolumeSaysADiskIsFull(t *testing.T) {
	t.Parallel()
	const app, volume, password = "full-database", "database", "full-database-e2e"
	a := newVolumeApp(t, app, volume, p.PostgresImage)
	// The service's port is 8080. Small buffers leave its memory to the disk below, which counts toward it.
	a.env = map[string]string{"PGPORT": "8080", "POSTGRES_PASSWORD": password}
	a.command = []string{"docker-entrypoint.sh", "postgres", "-c", "shared_buffers=16MB"}
	a.saveRun(t, &deploymentv1.VolumeMount{VolumeId: a.volumeID, Path: "/var/lib/postgresql", User: new(int64(70))})
	a.deploy(t)

	// kind's disks have no size limit, so the next replica finds one that has.
	var claim corev1.PersistentVolumeClaim
	p.MustGet(t, &claim, "-n", a.w.Namespace, "persistentvolumeclaim", loco.VolumeClaimName(a.volumeID))
	var disk corev1.PersistentVolume
	p.MustGet(t, &disk, "persistentvolume", claim.Spec.VolumeName)
	folder := volumeDiskFolder(t, &disk)
	if _, err := p.Command(t.Context(), "docker", "exec", p.Node(),
		"mount", "-t", "tmpfs", "-o", "size=96m,mode=0777", "tmpfs", folder); err != nil {
		t.Fatalf("limit the volume's disk: %v", err)
	}
	unmount := sync.OnceFunc(func() {
		if _, err := p.Command(t.Context(), "docker", "exec", p.Node(), "umount", folder); err != nil {
			t.Errorf("remove the limit of the volume's disk: %v", err)
		}
	})
	defer unmount()
	a.deploy(t)
	if out, err := p.Kubectl(t.Context(), a.execArgs("psql", "-U", "postgres", "-c",
		"SELECT count(pg_logical_emit_message(false, 'fill', repeat('x', 1000000))) FROM generate_series(1, 200)",
	)...); err == nil {
		t.Fatalf("PostgreSQL wrote 200 MB to a disk of 96 MB: %s", out)
	}
	platform.Eventually(t, volumeTimeout, "the service to say that a disk is full", func(context.Context) error {
		if region := regionStatus(t, a.w, app); region.GetDetail() != diskFull {
			return fmt.Errorf("the service is %v: %q, %q", region.GetStatus(), region.GetMessage(), region.GetDetail())
		}
		return nil
	})

	if _, err := p.User.Resource.DeleteResource(t.Context(), &resourcev1.DeleteResourceRequest{
		ResourceId: a.serviceID,
	}); err != nil {
		t.Fatalf("delete the service: %v", err)
	}
	a.waitFree(t)
	unmount()
	a.w.DeleteVolume(t, a.volumeID, volume)
}

// volumeDiskFolder is the disk's folder on its node.
func volumeDiskFolder(t *testing.T, disk *corev1.PersistentVolume) string {
	t.Helper()
	switch {
	case disk.Spec.HostPath != nil:
		return disk.Spec.HostPath.Path
	case disk.Spec.Local != nil:
		return disk.Spec.Local.Path
	default:
		t.Fatalf("disk %s has no folder on its node", disk.Name)
		return ""
	}
}

// newVolumeApp creates a volume and a service that runs the image in a new tenant.
func newVolumeApp(t *testing.T, app, volume, image string) *volumeApp {
	t.Helper()
	a := &volumeApp{w: p.NewTenant(t), image: image}
	a.volumeID = a.create(t, volume, resourcev1.ResourceType_RESOURCE_TYPE_VOLUME, &resourcev1.ResourceSpec{
		Spec: &resourcev1.ResourceSpec_Volume{Volume: &deploymentv1.VolumeSpec{Region: p.Region, SizeGib: 1}},
	})
	a.serviceID = a.create(t, app, resourcev1.ResourceType_RESOURCE_TYPE_SERVICE, &resourcev1.ResourceSpec{
		Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
			Routing: &resourcev1.RoutingConfig{Port: new(int32(8080))},
			Regions: map[string]*resourcev1.RegionTarget{p.Region: {Enabled: true, MinReplicas: 1, MaxReplicas: 1}},
		}},
	})
	return a
}

func (a *volumeApp) create(
	t *testing.T, name string, resourceType resourcev1.ResourceType, spec *resourcev1.ResourceSpec,
) string {
	t.Helper()
	created, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
		WorkspaceId: a.w.ID, EnvironmentId: a.w.EnvironmentID, Name: name, Type: resourceType, Spec: spec,
	})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return created.GetResourceId()
}

// checkOperatorStorage checks that the installation admin, and not the tenant, sees the disk that did not grow and
// its cluster's totals.
func (a *volumeApp) checkOperatorStorage(t *testing.T) {
	t.Helper()
	filter := &adminv1.ListStorageProblemsRequest{ClusterId: p.ClusterID, Query: a.w.OrgName}
	listed, err := p.Admin.StorageAdmin.ListStorageProblems(t.Context(), filter)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(listed.GetProblems(), func(problem *adminv1.StorageProblem) bool {
		return problem.GetType() == adminv1.StorageProblemType_STORAGE_PROBLEM_TYPE_VOLUME_NOT_UPDATED &&
			problem.GetResourceId() == a.volumeID && problem.GetOrgId() == a.w.OrgID &&
			problem.GetClusterId() == p.ClusterID
	}) {
		t.Fatalf("storage problems = %v, want volume %s as not updated", listed.GetProblems(), a.volumeID)
	}
	storage, err := p.Admin.StorageAdmin.ListClusterStorage(t.Context(), &adminv1.ListClusterStorageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(storage.GetClusters(), func(cluster *adminv1.ClusterStorage) bool {
		return cluster.GetClusterId() == p.ClusterID && cluster.GetVolumeCount() > 0 && cluster.GetCountedAt() != nil
	}) {
		t.Fatalf("cluster storage = %v, want cluster %s counted with a volume", storage.GetClusters(), p.ClusterID)
	}
	_, problemsErr := p.User.StorageAdmin.ListStorageProblems(t.Context(), filter)
	_, storageErr := p.User.StorageAdmin.ListClusterStorage(t.Context(), &adminv1.ListClusterStorageRequest{})
	for _, err = range []error{problemsErr, storageErr} {
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("read storage as the tenant = %v, want PERMISSION_DENIED", err)
		}
	}
}

// listedVolume is the tenant's one volume as ListVolumes returns it.
func (a *volumeApp) listedVolume(t *testing.T) *resourcev1.ListedVolume {
	t.Helper()
	listed, err := p.User.Resource.ListVolumes(t.Context(), &resourcev1.ListVolumesRequest{
		EnvironmentId: a.w.EnvironmentID,
	})
	if err != nil || len(listed.GetVolumes()) != 1 || listed.GetVolumes()[0].GetResourceId() != a.volumeID {
		t.Fatalf("list volumes = %v, %v, want the volume", listed.GetVolumes(), err)
	}
	return listed.GetVolumes()[0]
}

func (a *volumeApp) resize(t *testing.T, sizeGiB int32) {
	t.Helper()
	if err := a.tryResize(t, sizeGiB); err != nil {
		t.Fatalf("resize the volume to %d GiB: %v", sizeGiB, err)
	}
}

func (a *volumeApp) tryResize(t *testing.T, sizeGiB int32) error {
	t.Helper()
	_, err := p.User.Resource.UpdateResource(t.Context(), &resourcev1.UpdateResourceRequest{
		ResourceId: a.volumeID, EnvironmentId: a.w.EnvironmentID, VolumeSizeGib: &sizeGiB,
		Revision: environmentConfiguration(t, a.volumeID, a.w.EnvironmentID).GetRevision(),
	})
	return err
}

// saveRun saves the service's run settings with the volume, nil for none.
func (a *volumeApp) saveRun(t *testing.T, mount *deploymentv1.VolumeMount) {
	t.Helper()
	if err := a.trySaveRun(t, mount); err != nil {
		t.Fatalf("save run settings: %v", err)
	}
}

// volumeWarnings are the warnings about the folders of the service's image.
func (a *volumeApp) volumeWarnings(t *testing.T) []string {
	t.Helper()
	return environmentConfiguration(t, a.serviceID, a.w.EnvironmentID).GetVolumeWarnings()
}

func (a *volumeApp) trySaveRun(t *testing.T, mount *deploymentv1.VolumeMount) error {
	t.Helper()
	_, err := p.User.Resource.UpdateResource(t.Context(), &resourcev1.UpdateResourceRequest{
		ResourceId: a.serviceID, EnvironmentId: a.w.EnvironmentID,
		RunRevision: environmentConfiguration(t, a.serviceID, a.w.EnvironmentID).GetRunRevision(),
		Run: &resourcev1.RunSettings{
			Build: &deploymentv1.BuildSource{Type: imageBuild, Image: a.image}, Volume: mount,
			Env: a.env, Command: a.command,
		},
	})
	return err
}

// deploy deploys the service and waits until the new version runs. The service's status reads healthy
// until its cluster reports that the old replica stopped.
func (a *volumeApp) deploy(t *testing.T) {
	t.Helper()
	deployment, err := p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
		ResourceId: a.serviceID, EnvironmentId: a.w.EnvironmentID,
	})
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	platform.Eventually(t, volumeTimeout, "the deployment to run", func(ctx context.Context) error {
		got, getErr := p.User.Deployment.GetDeployment(ctx, &deploymentv1.GetDeploymentRequest{
			DeploymentId: deployment.GetDeploymentId(),
		})
		if getErr != nil {
			return getErr
		}
		status := got.GetDeployment().GetStatus()
		if status != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING {
			return fmt.Errorf("deployment is %v", status)
		}
		return nil
	})
}

// waitFile waits until the service reads the contents from the file.
func (a *volumeApp) waitFile(t *testing.T, file, contents string) {
	t.Helper()
	platform.Eventually(t, volumeTimeout, file+" in the service", func(ctx context.Context) error {
		out, err := p.Kubectl(ctx, a.execArgs("cat", file)...)
		if err != nil || strings.TrimSpace(out) != contents {
			return fmt.Errorf("%s = %q, want %q: %w", file, out, contents, err)
		}
		return nil
	})
}

// waitFree waits until no version of the service holds the volume.
func (a *volumeApp) waitFree(t *testing.T) {
	t.Helper()
	platform.Eventually(t, volumeTimeout, "the older version to release the volume", func(context.Context) error {
		if user := environmentConfiguration(t, a.volumeID, a.w.EnvironmentID).GetVolume().GetUsedBy(); user != nil {
			return fmt.Errorf("%s holds the volume, detached %t", user.GetResourceSlug(), user.GetDetached())
		}
		return nil
	})
}

func (a *volumeApp) deleteVolume(t *testing.T, name string) (*resourcev1.DeleteVolumeResponse, error) {
	t.Helper()
	return p.User.Resource.DeleteVolume(t.Context(), &resourcev1.DeleteVolumeRequest{
		ResourceId: a.volumeID, EnvironmentId: a.w.EnvironmentID, ConfirmSlug: name,
	})
}

func (a *volumeApp) execArgs(command ...string) []string {
	return append([]string{
		"-n", a.w.Namespace, "exec", "deployment/" + loco.PlacementName(a.serviceID), "--",
	}, command...)
}

func (a *volumeApp) exec(t *testing.T, command ...string) string {
	t.Helper()
	return strings.TrimSpace(p.MustKubectl(t, a.execArgs(command...)...))
}
