package infra

import (
	"context"
	"errors"
	"fmt"
	"io"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"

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
	errRepoNotInstalled     = errors.New(
		"install the Loco GitHub App with access to the repository, then run the command again",
	)
	errGitHubUnavailable = errors.New("this Loco install cannot deploy from GitHub")
)

func checkRepoFlags(cmd *cobra.Command) error {
	flags := cmd.Flags()
	if !flags.Changed("repo") && (flags.Changed("branch") || flags.Changed("root")) {
		return errRepoFlagsWithoutRepo
	}
	return nil
}

// gitHubRefusal explains a refusal for want of the GitHub App: on a server without it, or for a
// repository no installation of the organization reads, where it prints the page that installs
// the app. It returns nil for any other error.
func gitHubRefusal(ctx context.Context, t cmdutil.Target, err error, out io.Writer) error {
	if _, unavailable := rpc.ErrorDetail[*githubv1.GitHubUnavailable](err); unavailable {
		return fmt.Errorf("%w: %s", errGitHubUnavailable, connectMessage(err))
	}
	if _, required := rpc.ErrorDetail[*githubv1.InstallationRequired](err); required {
		return installationRequired(ctx, t, err, out)
	}
	return nil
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

// buildFromRepo builds the branch the apply saved as the target's source in the environment.
func buildFromRepo(ctx context.Context, t cmdutil.Target, target buildTarget, out io.Writer) (*buildv1.Build, error) {
	res, err := t.Service(ctx, target.name)
	if err != nil {
		return nil, err
	}
	created, err := t.Clients.Build.CreateGitHubBuild(ctx, &buildv1.CreateGitHubBuildRequest{
		ResourceId: res.GetId(), EnvironmentId: t.Environment.GetId(),
	})
	if unavailable := sourcebuild.BuildsUnavailable(err); unavailable != nil {
		return nil, unavailable
	}
	if err != nil {
		return nil, fmt.Errorf("build %s from %s: %w", target.name, target.repo, err)
	}
	build := created.GetBuild()
	fmt.Fprintf(out, "%s: building %s %s at %s in %s\n", target.name, build.GetGitRepository(), build.GetGitBranch(),
		build.GetGitCommit()[:min(shortSHA, len(build.GetGitCommit()))], build.GetContext())
	return build, nil
}

func connectMessage(err error) string {
	if connectErr, ok := errors.AsType[*connect.Error](err); ok {
		return connectErr.Message()
	}
	return err.Error()
}
