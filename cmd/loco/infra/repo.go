package infra

import (
	"context"
	"errors"
	"fmt"
	"io"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const shortSHA = 7

var (
	errRepoFlagsWithoutRepo = errors.New("--branch and --root need --repo")
	errRepoNotInstalled     = errors.New(
		"connect the GitHub account and give the Loco app access to the repository, then run the command again",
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
// repository no installation of the organization reads, where it prints the page that connects a
// GitHub account. It returns nil for any other error.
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
	fmt.Fprintf(out, "Connect GitHub in your browser: %s\n", started.GetAuthorizeUrl())
	return errRepoNotInstalled
}

// writeRepositoryBuilds names the commit each repository build of the apply builds.
func writeRepositoryBuilds(out io.Writer, builds []*planv1.StartedBuild) {
	for _, build := range builds {
		fmt.Fprintf(out, "%s: building %s %s at %s in %s\n", build.GetService(), build.GetRepository(),
			build.GetBranch(), build.GetCommit()[:min(shortSHA, len(build.GetCommit()))], build.GetFolder())
	}
}

func connectMessage(err error) string {
	if connectErr, ok := errors.AsType[*connect.Error](err); ok {
		return connectErr.Message()
	}
	return err.Error()
}
