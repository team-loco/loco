package builds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/encoding/protojson"
	appsv1 "k8s.io/api/apps/v1"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const secretTimeout = 2 * time.Minute
const cliApp = "e2e-cli-app"
const dockerfileBuild = "dockerfile"

// imageFolder is the folder that TestCLIBuildDeploy's image declares with VOLUME.
const imageFolder = "/data/files"

// TestCLIBuildDeploy deploys from source with the loco CLI: the build, its commit, its logs and
// listing, a volume its image refuses, a deploy without loco.yaml, and secrets set, delivered and
// rotated through Transit.
func TestCLIBuildDeploy(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	p.CopyFixture(t, "build-app", dir)
	declareImageFolder(t, filepath.Join(dir, platform.FixtureDockerfile))
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=never-uploaded\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	platform.WriteLocoFile(
		t,
		dir,
		locofile.File{
			Partial:  cliApp,
			Services: map[string]locofile.Service{cliApp: platform.SourceService(w.Host(cliApp))},
		},
	)
	git := func(args ...string) string {
		out, err := p.Command(
			t.Context(),
			"git",
			append([]string{"-C", dir, "-c", "user.name=e2e", "-c", "user.email=e2e@loco.test"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	git("init", "-q", "-b", "e2e-branch")
	git("add", "-A")
	git("commit", "-q", "-m", "e2e source commit")

	t.Run("deploys from source", func(t *testing.T) {
		started := time.Now()
		deployed := w.MustLoco(t, dir, "deploy", "--yes", "--wait")
		t.Logf("loco deploy took %s", time.Since(started))
		url := cliApp + ": https://" + w.Host(cliApp)
		for _, want := range []string{"Packed", "Build succeeded", "Started deployment", url} {
			if !strings.Contains(deployed.Stdout, want) {
				t.Errorf("loco deploy output lacks %q:\n%s", want, deployed.Stdout)
			}
		}
		w.MustLoco(t, dir, "build", "logs", listBuilds(t, w, dir, cliApp)[0].ID)
	})

	t.Run("lists and shows the source deployment", func(t *testing.T) {
		var listed deploymentv1.ListDeploymentsResponse
		listedJSON := w.MustLoco(t, dir, "deployment", "list", cliApp, "-o", "json").Stdout
		if err := protojson.Unmarshal([]byte(listedJSON), &listed); err != nil || len(listed.GetDeployments()) == 0 {
			t.Fatalf("deployments list -o json=%q: %v", listedJSON, err)
		}
		id := listed.GetDeployments()[0].GetId()
		if listed.GetDeployments()[0].GetBuild().GetBuildId() == "" {
			t.Fatalf("listed deployment has no build ID: %v", listed.GetDeployments()[0])
		}
		var got deploymentv1.GetDeploymentResponse
		if err := protojson.Unmarshal(
			[]byte(w.MustLoco(t, dir, "deployment", "get", id, "-o", "json").Stdout),
			&got,
		); err != nil {
			t.Fatal(err)
		}
		if got.GetDeployment().GetSpec().GetService().GetBuild().GetBuildId() == "" {
			t.Fatalf("deployment %s has no build ID in its spec", id)
		}
		if out := w.MustLoco(t, dir, "deployment", "get", id).Stdout; !strings.Contains(out, "Image:") {
			t.Fatalf("deployments get lacks the build source:\n%s", out)
		}
		if out := w.MustLoco(t, dir, "deployment", "get", id, "--follow").Stdout; !strings.Contains(out, "running") {
			t.Fatalf("deployments get --follow output lacks the final status:\n%s", out)
		}
	})

	t.Run("build and workload use the worker target", func(t *testing.T) {
		id := listBuilds(t, w, dir, cliApp)[0].ID
		response, err := p.User.Build.GetBuild(t.Context(), &buildv1.GetBuildRequest{BuildId: id})
		if err != nil {
			t.Fatal(err)
		}
		if response.GetBuild().GetPlatform() != p.TargetPlatform {
			t.Fatalf("build target %s, worker target %s", response.GetBuild().GetPlatform(), p.TargetPlatform)
		}
		application, err := p.Placement(t.Context(), w.ResourceID(t, cliApp), w.EnvironmentID)
		if err != nil {
			t.Fatal(err)
		}
		if application.Spec.ServiceSpec.Deployment.Platform != p.TargetPlatform {
			t.Fatalf("application target %s", application.Spec.ServiceSpec.Deployment.Platform)
		}
		var deployment appsv1.Deployment
		p.MustGet(t, &deployment, "-n", w.Namespace, "deployment", "resource-"+w.ResourceID(t, cliApp))
		if deployment.Spec.Template.Spec.NodeSelector["kubernetes.io/arch"] != strings.TrimPrefix(
			p.TargetPlatform,
			"linux/",
		) {
			t.Fatalf("workload node selector %v", deployment.Spec.Template.Spec.NodeSelector)
		}
	})

	t.Run("lists the build with its commit", func(t *testing.T) {
		if out := w.MustLoco(t, dir, "build", "list", cliApp).Stdout; !strings.Contains(out, "succeeded") {
			t.Errorf("loco build list does not show the build succeeded:\n%s", out)
		}
		if out := w.MustLoco(
			t,
			dir,
			"build",
			"list",
			cliApp,
			"--output",
			"json",
		).Stdout; !strings.Contains(
			out,
			`"imageDigest":"sha256:`,
		) {
			t.Errorf("loco build list --output json reports no digest:\n%s", out)
		}
		build := listBuilds(t, w, dir, cliApp)[0]
		got := build.GitCommit + " " + build.GitBranch + " " + build.GitCommitMessage
		if want := git("rev-parse", "HEAD") + " e2e-branch e2e source commit"; got != want {
			t.Errorf("the build records commit %q, want %q", got, want)
		}
	})

	t.Run("the deployment runs the build", func(t *testing.T) {
		build := listBuilds(t, w, dir, cliApp)[0]
		if !platform.IsDigest(build.ImageDigest) {
			t.Fatalf("loco build list reported image digest %q", build.ImageDigest)
		}
		image := build.ImageRepository + "@" + build.ImageDigest
		var deployment appsv1.Deployment
		p.MustGet(t, &deployment, "-n", w.Namespace, "deployment", "resource-"+w.ResourceID(t, cliApp))
		if got := deployment.Spec.Template.Spec.Containers[0].Image; got != image {
			t.Errorf("the app runs %s, want the CLI's build %s", got, image)
		}
	})

	t.Run("refuses a volume above a folder the built image declares", func(t *testing.T) {
		requireVolumeRefused(t, w, w.ResourceID(t, cliApp), listBuilds(t, w, dir, cliApp)[0].ID)
	})

	t.Run("deploys without loco.yaml", func(t *testing.T) {
		const minimal = "e2e-cli-minimal"
		minimalDir := t.TempDir()
		p.CopyFixture(t, "build-app", minimalDir)
		out := w.MustLoco(t, minimalDir, "deploy", "--name", minimal, "--port", "8080", "--region", p.Region,
			"--dockerfile", platform.FixtureDockerfile, "--yes", "--wait").Stdout
		if _, err := os.Stat(filepath.Join(minimalDir, locofile.FileName)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a deploy without loco.yaml wrote one (%v)", err)
		}
		url := regexp.MustCompile(
			`(?m)^` + minimal + `: https://` + minimal + `-[a-z]{4}\.` + regexp.QuoteMeta(p.Domain) + `$`,
		)
		if !url.MatchString(out) {
			t.Errorf("loco deploy reports no suffixed public URL:\n%s", out)
		}
	})

	const secretApp = "e2e-cli-secret" //nolint:gosec // an app name
	secretDir := t.TempDir()
	service := platform.ImageService(p.PublicImage)
	const secretRef = "${{ secrets.E2E_SECRET }}" //nolint:gosec // a reference, not a value
	service.Env = map[string]string{"E2E_SECRET": secretRef}
	platform.WriteLocoFile(
		t,
		secretDir,
		locofile.File{Partial: secretApp, Services: map[string]locofile.Service{secretApp: service}},
	)

	t.Run("deploys a secret", func(t *testing.T) {
		result := w.Loco(t.Context(), secretDir, nil, "deploy", "--env", platform.Production, "--yes")
		if result.Err == nil || !strings.Contains(result.Output(), "env.E2E_SECRET") {
			t.Fatalf("the first deploy did not stop for the missing secret (%v):\n%s", result.Err, result.Output())
		}
		w.MustLoco(t, secretDir, "secret", "set", "--env", platform.Production, "E2E_SECRET=e2e-secret-initial")
		w.MustLoco(t, secretDir, "deploy", "--env", platform.Production, "--yes")
		waitPodSecret(t, w, secretApp, "e2e-secret-initial")
	})

	t.Run("rotates a secret", func(t *testing.T) {
		w.MustLoco(t, secretDir, "secret", "set", "--env", platform.Production, "E2E_SECRET=e2e-secret-rotated")
		w.MustLoco(t, secretDir, "resource", "restart", secretApp, "--env", platform.Production)
		waitPodSecret(t, w, secretApp, "e2e-secret-rotated")
		w.MustLoco(t, secretDir, "deploy", "--env", platform.Production, "--yes")
		waitPodSecret(t, w, secretApp, "e2e-secret-rotated")
	})
}

// declareImageFolder makes the image of the Dockerfile declare imageFolder.
func declareImageFolder(t *testing.T, dockerfile string) {
	t.Helper()
	source, err := os.ReadFile(dockerfile)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(dockerfile, append(source, "VOLUME "+imageFolder+"\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// requireVolumeRefused deploys the build with a volume above imageFolder.
func requireVolumeRefused(t *testing.T, w *platform.Workspace, resourceID, buildID string) {
	t.Helper()
	const name = "built-files"
	volume, err := p.User.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
		WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, Name: name,
		Type: resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{
			Volume: &deploymentv1.VolumeSpec{Region: p.Region, SizeGib: 1},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.User.Deployment.CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{
		ResourceId: resourceID, EnvironmentId: w.EnvironmentID, Regions: []string{p.Region},
		Spec: &deploymentv1.DeploymentSpec{
			Spec: &deploymentv1.DeploymentSpec_Service{Service: &deploymentv1.ServiceDeploymentSpec{
				Build:  &deploymentv1.BuildSource{Type: dockerfileBuild, BuildId: &buildID},
				Port:   new(int32(8080)),
				Volume: &deploymentv1.VolumeMount{VolumeId: volume.GetResourceId(), Path: path.Dir(imageFolder)},
			}},
		},
	})
	if connect.CodeOf(err) != connect.CodeInvalidArgument ||
		!strings.Contains(err.Error(), imageFolder) {
		t.Fatalf("mount above the image's folder = %v, want INVALID_ARGUMENT that names %s", err, imageFolder)
	}
	w.DeleteVolume(t, volume.GetResourceId(), name)
}

// TestCLIRailpackDeploy deploys a source directory without a Dockerfile: the CLI picks Railpack, the
// build pod prepares a Railpack plan, and the deployed app serves its response.
func TestCLIRailpackDeploy(t *testing.T) {
	t.Parallel()
	const app = "e2e-railpack-app"
	w := p.NewTenant(t)
	dir := t.TempDir()
	p.CopyFixture(t, "railpack-app", dir)
	service := platform.Service(8080, w.Host(app))
	service.Health = platform.Health("/healthz")
	platform.WriteLocoFile(t, dir, locofile.File{Partial: app, Services: map[string]locofile.Service{app: service}})

	out := w.MustLoco(t, dir, "deploy", "--yes", "--wait").Stdout
	if !strings.Contains(out, app+": building with Railpack in .") {
		t.Errorf("loco deploy did not build with Railpack:\n%s", out)
	}
	response := w.MustLoco(t, dir, "build", "get", listBuilds(t, w, dir, app)[0].ID).Stdout
	if !regexp.MustCompile(`(?m)^Builder: +Railpack$`).MatchString(response) {
		t.Errorf("loco build get does not name Railpack:\n%s", response)
	}
	stored := w.MustLoco(t, dir, "build", "get", listBuilds(t, w, dir, app)[0].ID, "-o", "json").Stdout
	if !regexp.MustCompile(`"startCommand": ?"[^"]*(npm|node)[^"]*"`).MatchString(stored) {
		t.Errorf("the build records no detected start command:\n%s", stored)
	}
	id := w.ResourceID(t, app)
	served, err := p.Kubectl(t.Context(), "-n", w.Namespace, "exec", "deployment/resource-"+id, "--",
		"node", "-e", `fetch("http://127.0.0.1:8080/").then(r => r.text()).then(t => process.stdout.write(t))`)
	if err != nil || strings.TrimSpace(served) != "built by railpack" {
		t.Fatalf("the Railpack app served %q (%v)", served, err)
	}
}

type listedBuild struct {
	ID               string `json:"id"`
	ImageRepository  string `json:"imageRepository"`
	ImageDigest      string `json:"imageDigest"`
	GitCommit        string `json:"gitCommit"`
	GitBranch        string `json:"gitBranch"`
	GitCommitMessage string `json:"gitCommitMessage"`
}

func listBuilds(t *testing.T, w *platform.Workspace, dir, app string) []listedBuild {
	t.Helper()
	var listed struct {
		Builds []listedBuild `json:"builds"`
	}
	if err := json.Unmarshal(
		[]byte(w.MustLoco(t, dir, "build", "list", app, "--output", "json").Stdout),
		&listed,
	); err != nil {
		t.Fatal(err)
	}
	if len(listed.Builds) == 0 {
		t.Fatalf("loco build list shows no build of %s", app)
	}
	return listed.Builds
}

// waitPodSecret waits until the app's production deployment runs and its pod holds want.
func waitPodSecret(t *testing.T, w *platform.Workspace, app, want string) {
	t.Helper()
	platform.Eventually(
		t,
		secretTimeout,
		"the pod to receive "+want+" through Transit",
		func(ctx context.Context) error {
			resource, err := w.Resource(ctx, app)
			if err != nil {
				return err
			}
			// The pod can start before the agent reports rollout completion to the API.
			for _, environment := range resource.GetEnvironmentStatuses() {
				for _, region := range environment.GetRegions() {
					if environment.GetEnvironmentSlug() == platform.Production &&
						region.GetPlacementStatus() != deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING {
						return fmt.Errorf("deployment %v", region.GetPlacementStatus())
					}
				}
			}
			value, err := p.Kubectl(
				ctx,
				"-n",
				w.Namespace,
				"exec",
				"deployment/resource-"+resource.GetId(),
				"--",
				"printenv",
				"E2E_SECRET",
			)
			if err != nil {
				return err
			}
			if got := strings.TrimSpace(value); got != want {
				return fmt.Errorf("E2E_SECRET is %q", got)
			}
			return nil
		},
	)
}
