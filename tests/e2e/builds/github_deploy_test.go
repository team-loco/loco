package builds

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/githubtest"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// pushDeployTimeout bounds a push's build and rollout.
const pushDeployTimeout = 10 * time.Minute

// TestGitHubDeploy connects the organization to a fake GitHub installation, then deploys a
// Railpack app from a repository folder with loco deploy --repo in an empty directory: the API
// downloads the commit, the worker builds it like an upload, and the app serves. A loco.yaml
// service with repo then builds the same folder through the API without an upload, and so does a
// job created with the calls the dashboard makes, whose run succeeds. A second
// organization connects the installation and deploys the same folder. A push to the branch then
// builds the pushed commit and deploys it in both organizations. After the first organization
// disconnects, it cannot plan from the repository, its app keeps serving, and the second still
// reads the repository.
func TestGitHubDeploy(t *testing.T) {
	t.Parallel()
	const (
		app        = "e2e-github-app"
		fileApp    = "e2e-github-file"
		job        = "e2e-github-job"
		mainBranch = "main"
	)
	w := p.NewTenant(t)
	owner := "e2e-" + platform.RandomHex(4)
	sha := platform.RandomHex(20)
	pushed := platform.RandomHex(20)
	source := t.TempDir()
	p.CopyFixture(t, "railpack-app", filepath.Join(source, "app"))
	installationID, login := connectGitHub(t, w, owner, &githubtest.Repo{
		FullName: owner + "/web", DefaultBranch: mainBranch,
		Branches: map[string]githubtest.Commit{mainBranch: {SHA: sha, Message: "e2e repository commit"}},
		Archives: map[string][]byte{
			sha:    commitArchive(t, source, owner+"-web-"+sha[:7]),
			pushed: commitArchive(t, source, owner+"-web-"+pushed[:7]),
		},
		Files: map[string]map[string]string{mainBranch: {"web/Dockerfile": "FROM scratch\nEXPOSE 8080\n"}},
	})
	exposed, err := p.User.GitHub.GetExposedPort(t.Context(), &githubv1.GetExposedPortRequest{
		WorkspaceId: w.ID, Repository: owner + "/web", Branch: mainBranch, Folder: "web",
	})
	if err != nil || exposed.GetPort() != 8080 {
		t.Fatalf("exposed port = %v, %v; want 8080", exposed, err)
	}

	empty := t.TempDir()
	out := w.MustLoco(t, empty, "deploy", "--repo", "https://github.com/"+owner+"/web", "--root", "app",
		"--name", app, "--port", "8080", "--yes", "--wait").Stdout
	if want := app + ": building " + owner + "/web main at " + sha[:7] + " in app"; !strings.Contains(out, want) {
		t.Errorf("loco deploy output lacks %q:\n%s", want, out)
	}
	if build := listBuilds(t, w, empty, app)[0]; build.GitCommit != sha || build.GitBranch != mainBranch {
		t.Errorf("build commit %s on %s, want %s on main", build.GitCommit, build.GitBranch, sha)
	}
	id := w.ResourceID(t, app)
	wantServing := func(when string) {
		t.Helper()
		served, serveErr := p.Kubectl(t.Context(), "-n", w.Namespace, "exec", "deployment/resource-"+id, "--",
			"node", "-e", `fetch("http://127.0.0.1:8080/").then(r => r.text()).then(t => process.stdout.write(t))`)
		if serveErr != nil || strings.TrimSpace(served) != "built by railpack" {
			t.Fatalf("the app served %q (%v) %s", served, serveErr, when)
		}
	}
	wantServing("after its first deploy")

	fileDir := t.TempDir()
	locoFile := fmt.Sprintf(`version: 1
partial: %[1]s
services:
  %[1]s:
    repo: %[2]s/web
    context: app
    port: 8080
    regions:
      %[3]s: { cpu: 100m, memory: 256Mi, replicas: { min: 1, max: 1 } }
`, fileApp, owner, p.Region)
	if err = os.WriteFile(filepath.Join(fileDir, "loco.yaml"), []byte(locoFile), 0o600); err != nil {
		t.Fatal(err)
	}
	out = w.MustLoco(t, fileDir, "deploy", "--yes").Stdout
	if want := fileApp + ": building " + owner + "/web main at " + sha[:7] + " in app"; !strings.Contains(out, want) ||
		strings.Contains(out, "Packed") {
		t.Errorf("loco deploy of loco.yaml lacks %q or uploaded the directory:\n%s", want, out)
	}

	deployRepositoryJob(t, w, job, owner+"/web", mainBranch, "app")

	second := p.NewTenant(t)
	connectInstallation(t, second, owner, installationID)
	second.MustLoco(t, t.TempDir(), "deploy", "--repo", owner+"/web", "--root", "app",
		"--name", app, "--port", "8080", "--yes", "--wait")

	status, err := githubtest.Push(t.Context(), p.APIURL, githubtest.PushEvent{
		InstallationID: installationID, Repository: owner + "/web", Branch: mainBranch, SHA: pushed, Login: login,
	})
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("push delivery answered %d (%v), want %d", status, err, http.StatusAccepted)
	}
	for _, target := range []struct {
		workspace *platform.Workspace
		service   string
	}{{w, app}, {w, fileApp}, {w, job}, {second, app}} {
		resourceID := target.workspace.ResourceID(t, target.service)
		what := target.service + " of " + target.workspace.OrgName + " runs the pushed commit"
		platform.Eventually(t, pushDeployTimeout, what, func(ctx context.Context) error {
			listed, listErr := p.User.Deployment.ListDeployments(ctx, &deploymentv1.ListDeploymentsRequest{
				ResourceId: resourceID, EnvironmentId: target.workspace.EnvironmentID,
			})
			if listErr != nil {
				return listErr
			}
			for _, deployment := range listed.GetDeployments() {
				if deployment.GetTrigger() == deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_PUSH &&
					deployment.GetCommit().GetSha() == pushed &&
					deployment.GetStatus() == deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING {
					return nil
				}
			}
			return fmt.Errorf("no running push deployment of %s in %v", pushed[:7], listed.GetDeployments())
		})
	}

	if _, err = p.User.GitHub.DisconnectInstallation(t.Context(), &githubv1.DisconnectInstallationRequest{
		OrgId: w.OrgID, InstallationId: installationID,
	}); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	if _, err = p.User.GitHub.ResolveRepository(t.Context(), &githubv1.ResolveRepositoryRequest{
		WorkspaceId: second.ID, Repository: owner + "/web",
	}); err != nil {
		t.Errorf("the second organization lost the repository: %v", err)
	}
	refused := w.Loco(t.Context(), fileDir, nil, "infra", "plan")
	if want := "not connected to the GitHub account " + owner; refused.Err == nil ||
		!strings.Contains(refused.Stderr, want) {
		t.Errorf("plan after the disconnect lacks %q: %v\n%s", want, refused.Err, refused.Stderr)
	}
	wantServing("after the disconnect")
}

// deployRepositoryJob creates a job built from the repository folder as the dashboard does, deploying
// the build while it is pending, and runs it once.
func deployRepositoryJob(t *testing.T, w *platform.Workspace, name, repository, branch, folder string) {
	t.Helper()
	size := platform.OneReplica()
	created, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
		WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, Name: name,
		Type: resourcev1.ResourceType_RESOURCE_TYPE_JOB,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Job{Job: &resourcev1.JobSpec{
			Regions: map[string]*resourcev1.RegionTarget{
				p.Region: {Enabled: true, Cpu: size.CPU, Memory: size.Memory},
			},
		}}},
	})
	if err != nil {
		t.Fatalf("create the job: %v", err)
	}
	id := created.GetResourceId()
	loaded, err := p.User.GitHub.GetSource(t.Context(), &githubv1.GetSourceRequest{
		ResourceId: id, EnvironmentId: w.EnvironmentID,
	})
	if err != nil {
		t.Fatalf("get the job's source: %v", err)
	}
	if _, err = p.User.GitHub.SetSource(t.Context(), &githubv1.SetSourceRequest{
		ResourceId: id, EnvironmentId: w.EnvironmentID, Revision: loaded.GetRevision(),
		Repository: repository, Branch: branch, Folder: folder,
	}); err != nil {
		t.Fatalf("save the job's source: %v", err)
	}
	built, err := p.User.Build.CreateGitHubBuild(t.Context(), &buildv1.CreateGitHubBuildRequest{
		ResourceId: id, EnvironmentId: w.EnvironmentID,
	})
	if err != nil {
		t.Fatalf("build the job: %v", err)
	}
	deployed, err := p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
		ResourceId: id, EnvironmentId: w.EnvironmentID, Regions: []string{p.Region},
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{Job: &deploymentv1.JobDeploymentSpec{
			Build: &deploymentv1.BuildSource{Type: dockerfileBuild, BuildId: new(built.GetBuild().GetId())},
			// The one line a Railpack image runs.
			Args: []string{"echo built by railpack"},
		}}},
	})
	if err != nil {
		t.Fatalf("deploy the job: %v", err)
	}
	platform.Eventually(t, pushDeployTimeout, "the job's build to roll out", func(ctx context.Context) error {
		got, getErr := p.User.Deployment.GetDeployment(ctx, &deploymentv1.GetDeploymentRequest{
			DeploymentId: deployed.GetDeploymentId(),
		})
		if getErr != nil {
			return getErr
		}
		if got.GetDeployment().GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING {
			return fmt.Errorf("the job's deployment is %v", got.GetDeployment())
		}
		return nil
	})
	w.MustLoco(t, t.TempDir(), "resource", "run", name, "--wait")
}

// gitHubConnecting serializes connectInstallation: the API keeps one pending connection per user, and
// every test connects as p.User.
var gitHubConnecting sync.Mutex

// connectGitHub installs the GitHub App on the account owner of the fake GitHub, with access to
// repo, and connects the installation to the workspace's organization as an admin of the account.
// It returns the installation's ID and the admin's login.
func connectGitHub(t *testing.T, w *platform.Workspace, owner string, repo *githubtest.Repo) (int64, string) {
	t.Helper()
	installationID, err := strconv.ParseInt("1"+platform.RandomHex(6), 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	p.GitHub.AddInstallation(installationID, owner, repo)
	return installationID, connectInstallation(t, w, owner, installationID)
}

// connectInstallation connects the installation on owner to the workspace's organization as an
// admin of the account, and returns the admin's login.
func connectInstallation(t *testing.T, w *platform.Workspace, owner string, installationID int64) string {
	t.Helper()
	gitHubConnecting.Lock()
	defer gitHubConnecting.Unlock()
	code, login := platform.RandomHex(8), owner+"-admin"
	p.GitHub.AddCode(code, login)
	p.GitHub.SetRole(owner, login, "admin")

	started, err := p.User.GitHub.StartInstallation(t.Context(), &githubv1.StartInstallationRequest{OrgId: w.OrgID})
	if err != nil {
		t.Fatalf("start installation: %v", err)
	}
	authorizeURL, err := url.Parse(started.GetAuthorizeUrl())
	if err != nil {
		t.Fatal(err)
	}
	state := authorizeURL.Query().Get("state")
	if _, err = p.User.GitHub.AuthorizeInstallation(t.Context(), &githubv1.AuthorizeInstallationRequest{
		State: state, Code: code,
	}); err != nil {
		t.Fatalf("authorize installation: %v", err)
	}
	if _, err = p.User.GitHub.CompleteInstallation(t.Context(), &githubv1.CompleteInstallationRequest{
		State: state, InstallationId: installationID,
	}); err != nil {
		t.Fatalf("complete installation: %v", err)
	}
	return login
}

// commitArchive packs dir as a repository host serves a commit: a gzipped tarball of every file
// under one top-level folder.
func commitArchive(t *testing.T, dir, top string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	fsys := os.DirFS(dir)
	err := fs.WalkDir(fsys, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = path.Join(top, name)
		if entry.IsDir() {
			hdr.Name += "/"
		}
		if err = tw.WriteHeader(hdr); err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err = gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
