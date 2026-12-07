package infra

import (
	"context"
	"errors"
	"fmt"
	"io"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/gitsource"
	"github.com/team-loco/loco/cmd/internal/sourcebuild"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const shortSHA = 7

var (
	errRepoFlagsWithoutRepo = errors.New("--branch and --root need --repo")
	errRepoNotInstalled     = errors.New("install the Loco GitHub App with access to the repository, then deploy again")
	errGitHubUnavailable    = errors.New("this Loco install cannot deploy from GitHub")
	errRepoOneService       = errors.New("--repo deploys exactly one service")
)

// repoSource is the repository --repo, --branch, --root and --dockerfile name; zero without --repo.
type repoSource struct {
	repository string
	branch     string
	root       string
	dockerfile string
}

func readRepoSource(cmd *cobra.Command) (repoSource, error) {
	flags := cmd.Flags()
	if !flags.Changed("repo") {
		if flags.Changed("branch") || flags.Changed("root") {
			return repoSource{}, errRepoFlagsWithoutRepo
		}
		return repoSource{}, nil
	}
	repository, err := flags.GetString("repo")
	if err != nil {
		return repoSource{}, err
	}
	branch, err := flags.GetString("branch")
	if err != nil {
		return repoSource{}, err
	}
	root, err := flags.GetString("root")
	if err != nil {
		return repoSource{}, err
	}
	dockerfile, err := flags.GetString("dockerfile")
	if err != nil {
		return repoSource{}, err
	}
	return repoSource{repository: repository, branch: branch, root: root, dockerfile: dockerfile}, nil
}

// enabled reports whether the deploy builds from a repository.
func (s repoSource) enabled() bool {
	return s.repository != ""
}

// resolveRepo finds the repository through the organization's GitHub installation, and fills in
// its default branch. Without an installation that can read it, it prints where to install the app.
func resolveRepo(ctx context.Context, t cmdutil.Target, source repoSource, out io.Writer) (repoSource, error) {
	resolved, err := t.Clients.GitHub.ResolveRepository(ctx, &githubv1.ResolveRepositoryRequest{
		WorkspaceId: t.WorkspaceID, Repository: source.repository,
	})
	if _, unavailable := rpc.ErrorDetail[*githubv1.GitHubUnavailable](err); unavailable {
		return repoSource{}, fmt.Errorf("%w: %s", errGitHubUnavailable, connectMessage(err))
	}
	if _, required := rpc.ErrorDetail[*githubv1.InstallationRequired](err); required {
		return repoSource{}, installationRequired(ctx, t, err, out)
	}
	if err != nil {
		return repoSource{}, fmt.Errorf("find repository %s: %w", source.repository, err)
	}
	source.repository = resolved.GetRepository().GetFullName()
	if source.branch == "" {
		source.branch = resolved.GetRepository().GetDefaultBranch()
	}
	return source, nil
}

func installationRequired(ctx context.Context, t cmdutil.Target, cause error, out io.Writer) error {
	fmt.Fprintln(out, connectMessage(cause)+".")
	workspace, err := t.Clients.Workspace.GetWorkspace(
		ctx,
		&workspacev1.GetWorkspaceRequest{WorkspaceId: t.WorkspaceID},
	)
	if err != nil {
		return fmt.Errorf("%w (look up the workspace: %w)", errRepoNotInstalled, err)
	}
	started, err := t.Clients.GitHub.StartInstallation(ctx, &githubv1.StartInstallationRequest{
		OrgId: workspace.GetWorkspace().GetOrgId(),
	})
	if err != nil {
		return fmt.Errorf("%w (an organization admin can start it: %w)", errRepoNotInstalled, err)
	}
	fmt.Fprintf(out, "Install the app in your browser: %s\n", started.GetInstallUrl())
	return errRepoNotInstalled
}

// buildFromRepo saves the repository as the service's source in the environment and builds it.
func buildFromRepo(
	ctx context.Context,
	t cmdutil.Target,
	target buildTarget,
	source repoSource,
	out io.Writer,
) (*buildv1.Build, error) {
	res, err := t.Service(ctx, target.name)
	if err != nil {
		return nil, err
	}
	var revision int64
	for _, env := range res.GetEnvironments() {
		if env.GetEnvironmentId() == t.Environment.GetId() {
			revision = env.GetRevision()
		}
	}
	var dockerfile *string
	if source.dockerfile != "" {
		dockerfile = &source.dockerfile
	}
	if _, err = t.Clients.GitHub.SetSource(ctx, &githubv1.SetSourceRequest{
		ResourceId: res.GetId(), EnvironmentId: t.Environment.GetId(), Revision: revision,
		Repository: source.repository, Branch: source.branch, Folder: source.root, DockerfilePath: dockerfile,
	}); err != nil {
		return nil, fmt.Errorf("save %s as the source of %s: %w", source.repository, target.name, err)
	}
	created, err := t.Clients.Build.CreateGitHubBuild(ctx, &buildv1.CreateGitHubBuildRequest{
		ResourceId: res.GetId(), EnvironmentId: t.Environment.GetId(),
	})
	if unavailable := sourcebuild.BuildsUnavailable(err); unavailable != nil {
		return nil, unavailable
	}
	if err != nil {
		return nil, fmt.Errorf("build %s from %s: %w", target.name, source.repository, err)
	}
	build := created.GetBuild()
	fmt.Fprintf(out, "%s: building %s %s at %s in %s\n", target.name, source.repository, source.branch,
		build.GetGitCommit()[:min(shortSHA, len(build.GetGitCommit()))], build.GetContext())
	return build, nil
}

// repoCommit is the commit a repository build deploys, for the deployment's commit.
func repoCommit(build *buildv1.Build) gitsource.Commit {
	return gitsource.Commit{
		SHA:     build.GetGitCommit(),
		Branch:  build.GetGitBranch(),
		Message: build.GetGitCommitMessage(),
	}
}

func connectMessage(err error) string {
	if connectErr, ok := errors.AsType[*connect.Error](err); ok {
		return connectErr.Message()
	}
	return err.Error()
}
