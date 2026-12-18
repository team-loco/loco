package builds

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	previewv1 "github.com/team-loco/loco/gen/go/loco/preview/v1"
	"github.com/team-loco/loco/internal/githubtest"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// TestPullRequestPreviewBuildsTheBranchUntilItCloses deploys a loco.yaml service that builds from
// a repository, whose default branch turns previews on. Opening a pull request from a branch of
// the repository builds the branch and runs it in the preview pr-<number> and says so in a comment
// on the pull request; closing the pull request deletes the preview and says that instead.
func TestPullRequestPreviewBuildsTheBranchUntilItCloses(t *testing.T) {
	t.Parallel()
	const (
		app        = "e2e-pr-app"
		mainBranch = "main"
		branch     = "feature/e2e"
		number     = 3
	)
	w := p.NewTenant(t)
	owner := "e2e-" + platform.RandomHex(4)
	repository := owner + "/web"
	base, head := platform.RandomHex(20), platform.RandomHex(20)
	repoID, err := strconv.ParseInt("1"+platform.RandomHex(6), 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	locoFile := fmt.Sprintf(`version: 1
partial: %[1]s
services:
  %[1]s:
    repo: %[2]s
    context: app
    port: 8080
    regions:
      %[3]s: { cpu: 100m, memory: 256Mi, replicas: { min: 1, max: 1 } }
previews:
  base: %[4]s
`, app, repository, p.Region, platform.Production)
	source := t.TempDir()
	p.CopyFixture(t, "railpack-app", filepath.Join(source, "app"))
	installationID, login := connectGitHub(t, w, owner, &githubtest.Repo{
		ID: repoID, FullName: repository, DefaultBranch: mainBranch,
		Branches: map[string]githubtest.Commit{
			mainBranch: {SHA: base, Message: "e2e base commit"},
			branch:     {SHA: head, Message: "e2e pull request commit"},
		},
		Archives: map[string][]byte{
			base: commitArchive(t, source, owner+"-web-"+base[:7]),
			head: commitArchive(t, source, owner+"-web-"+head[:7]),
		},
		Files: map[string]map[string]string{mainBranch: {"loco.yaml": locoFile}, head: {"loco.yaml": locoFile}},
		PullRequests: map[int32]githubtest.PullRequest{number: {
			State: "open", HeadRef: branch, HeadSHA: head, HeadRepoID: repoID, BaseRef: mainBranch,
		}},
	})
	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "loco.yaml"), []byte(locoFile), 0o600); err != nil {
		t.Fatal(err)
	}
	w.MustLoco(t, dir, "deploy", "--yes")

	deliver := func(action string) {
		t.Helper()
		status, deliverErr := githubtest.DeliverPullRequest(t.Context(), p.APIURL, githubtest.PullRequestEvent{
			InstallationID: installationID, Repository: repository, Number: number, Action: action, Login: login,
		})
		if deliverErr != nil || status != http.StatusAccepted {
			t.Fatalf("%s delivery answered %d (%v), want %d", action, status, deliverErr, http.StatusAccepted)
		}
	}
	// comment is the app's comment on the pull request, or an error until there is exactly one.
	comment := func(want string) error {
		comments := p.GitHub.Comments(repository, number)
		if len(comments) != 1 || comments[0].Author != githubtest.AppLogin {
			return fmt.Errorf("comments = %+v, want the app's one", comments)
		}
		if !strings.Contains(comments[0].Body, want) {
			return fmt.Errorf("comment = %q, want it to say %q", comments[0].Body, want)
		}
		return nil
	}
	preview := func(ctx context.Context) (*previewv1.Preview, error) {
		listed, listErr := p.User.Preview.ListPreviews(ctx, &previewv1.ListPreviewsRequest{WorkspaceId: w.ID})
		if listErr != nil {
			return nil, listErr
		}
		index := slices.IndexFunc(listed.GetPreviews(), func(preview *previewv1.Preview) bool {
			return preview.GetSlug() == "pr-"+strconv.Itoa(number)
		})
		if index < 0 {
			return nil, nil
		}
		return listed.GetPreviews()[index], nil
	}

	deliver("opened")
	resourceID := w.ResourceID(t, app)
	platform.Eventually(t, pushDeployTimeout, "the preview to run the pull request's head",
		func(ctx context.Context) error {
			found, findErr := preview(ctx)
			if findErr != nil {
				return findErr
			}
			if found == nil {
				return errors.New("no preview of the pull request")
			}
			type previewOf struct {
				ref, repository string
				pullRequest     int32
			}
			if got := (previewOf{found.GetRef(), found.GetRepository(), found.GetPullRequest()}); got !=
				(previewOf{branch, repository, number}) {
				return fmt.Errorf("preview = %v, want %s#%d at %s", found, repository, number, branch)
			}
			listed, listErr := p.User.Deployment.ListDeployments(ctx, &deploymentv1.ListDeploymentsRequest{
				ResourceId: resourceID, EnvironmentId: found.GetEnvironmentId(),
			})
			if listErr != nil {
				return listErr
			}
			for _, deployment := range listed.GetDeployments() {
				if deployment.GetCommit().GetSha() == head &&
					deployment.GetStatus() == deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING {
					return nil
				}
			}
			return fmt.Errorf("no running deployment of %s in the preview among %v", head[:7], listed.GetDeployments())
		})
	if err = comment("**Loco preview** of `" + head[:7] + "`"); err != nil {
		t.Fatal(err)
	}

	p.GitHub.UpdateRepo(repository, func(repo *githubtest.Repo) {
		pr := repo.PullRequests[number]
		pr.State = "closed"
		repo.PullRequests[number] = pr
	})
	deliver("closed")
	platform.Eventually(t, webhookTimeout, "the closed pull request's preview to go", func(ctx context.Context) error {
		found, findErr := preview(ctx)
		if findErr != nil {
			return findErr
		}
		if found != nil {
			return fmt.Errorf("the preview is still listed: %v", found)
		}
		return comment("**Loco preview** deleted: the pull request is closed.")
	})
}
