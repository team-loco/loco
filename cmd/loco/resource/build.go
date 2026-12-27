package resource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/logstream"
	"github.com/team-loco/loco/cmd/internal/sourcebuild"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	defaultBuildListLimit = 20
	finishedLogMargin     = time.Minute
	imageDeletedSuffix    = " (deleted)"
	imageDeletingSuffix   = " (deleting)"
	shortCommitLength     = 7
)

func BuildBuildCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "build",
		Aliases: []string{"builds"},
		Short:   "Inspect and cancel source builds",
		Long:    "Commands for the builds `loco deploy` starts when it deploys from source.",
	}
	cmd.PersistentFlags().String("host", "", "API host URL")
	cmd.AddCommand(
		newBuildListCmd(),
		newBuildGetCmd(),
		newBuildLogsCmd(),
		newBuildCancelCmd(),
	)
	return cmd
}

func follower(cmd *cobra.Command, t cmdutil.Target) *sourcebuild.Follower {
	return sourcebuild.NewFollower(t.Clients, cmd.OutOrStdout())
}

func workspaceOf(ctx context.Context, t cmdutil.Target, build *buildv1.Build) (string, error) {
	resourceID := build.GetResourceId()
	req := &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: resourceID},
	}

	resp, err := t.Clients.Resource.GetResource(ctx, req)
	if err != nil {
		return "", fmt.Errorf("get the build's service: %w", err)
	}
	return resp.GetResource().GetWorkspaceId(), nil
}

func newBuildListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list <service>",
		Short: "List a service's builds, newest first",
		Long: `List a service's builds, newest first.

Examples:
  loco build list myapp
  loco build list myapp --limit 50 --output json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBuildList(cmd, args[0])
		},
	}
	cmd.Flags().String("org", "", "Organization name")
	cmd.Flags().String("workspace", "", "Workspace name")
	cmd.Flags().Int("limit", defaultBuildListLimit, "Number of builds to show")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runBuildList(cmd *cobra.Command, name string) error {
	limit, err := cmd.Flags().GetInt("limit")
	if err != nil {
		return fmt.Errorf("error reading limit flag: %w", err)
	}
	if limit < 1 {
		return errors.New("--limit must be at least 1")
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	t, err := cmdutil.ResolveTarget(ctx, cmd)
	if err != nil {
		return err
	}
	resource, err := t.Service(ctx, name)
	if err != nil {
		return err
	}

	var builds []*buildv1.Build
	pageToken := ""
	for len(builds) < limit {
		resp, listErr := t.Clients.Build.ListBuilds(ctx, &buildv1.ListBuildsRequest{
			ResourceId: resource.GetId(), PageToken: pageToken,
		})
		if listErr != nil {
			return fmt.Errorf("list builds: %w", listErr)
		}
		builds = append(builds, resp.GetBuilds()...)
		pageToken = resp.GetNextPageToken()
		if pageToken == "" {
			break
		}
	}
	builds = builds[:min(len(builds), limit)]

	if cmdutil.JSONOutput(cmd) {
		return cmdutil.WriteJSON(cmd.OutOrStdout(), &buildv1.ListBuildsResponse{Builds: builds})
	}
	if len(builds) == 0 {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s has no builds.\n", name)
		return err
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tCOMMIT\tCREATED\tDURATION\tIMAGE DIGEST")
	for _, build := range builds {
		created := build.GetCreatedAt().AsTime().UTC().Format(time.RFC3339)
		duration := sourcebuild.Duration(build)
		if duration == "" {
			duration = "-"
		}
		digest := build.GetImageDigest()
		if digest == "" {
			digest = "-"
		}
		if build.GetImageDeletedAt() != nil {
			digest += imageDeletedSuffix
		} else if build.GetImageDeletionStartedAt() != nil {
			digest += imageDeletingSuffix
		}
		label := sourcebuild.StatusLabel(build)
		id := build.GetId()
		commit := shortCommit(build)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", id, label, commit, created, duration, digest)
	}
	return w.Flush()
}

func shortCommit(build *buildv1.Build) string {
	commit := build.GetGitCommit()
	if commit == "" {
		return "-"
	}
	return commit[:min(len(commit), shortCommitLength)]
}

func newBuildGetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "get <build-id>",
		Short: "Show one build",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			t, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			build, err := follower(cmd, t).GetBuild(ctx, args[0])
			if err != nil {
				return err
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), build)
			}
			return writeBuildDetails(cmd.OutOrStdout(), build)
		},
	}
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

// buildBuilder is empty until a repository build has its source, which shows whether it holds a Dockerfile.
func buildBuilder(build *buildv1.Build) string {
	if build.DockerfilePath != nil {
		return "Dockerfile"
	}
	if build.GitRepository != nil && build.GetSourceSize() == 0 {
		return ""
	}
	return "Railpack"
}

// buildStartCommand is empty for a build that records no start command.
func buildStartCommand(build *buildv1.Build) string {
	if build.StartCommand != nil && build.GetStartCommand() == "" {
		return "None detected"
	}
	return build.GetStartCommand()
}

func writeBuildDetails(out io.Writer, build *buildv1.Build) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	sourceSize := build.GetSourceSize()
	created := build.GetCreatedAt().AsTime().UTC().Format(time.RFC3339)
	rows := [][2]string{
		{"ID", build.GetId()},
		{"Service", build.GetResourceId()},
		{"Origin environment", build.GetOriginEnvironmentId()},
		{"Status", sourcebuild.StatusLabel(build)},
		{"Message", build.GetMessage()},
		{"Builder", buildBuilder(build)},
		{"Dockerfile path", build.GetDockerfilePath()},
		{"Start command", buildStartCommand(build)},
		{"Commit", build.GetGitCommit()},
		{"Branch", build.GetGitBranch()},
		{"Commit message", build.GetGitCommitMessage()},
		{"Source size", sourcebuild.FormatBytes(sourceSize)},
		{"Image", build.GetImageRepository()},
		{"Image digest", build.GetImageDigest()},
		{"Created", created},
	}
	if build.GetStartedAt() != nil {
		started := build.GetStartedAt().AsTime().UTC().Format(time.RFC3339)
		rows = append(rows, [2]string{"Started", started})
	}
	if build.GetFinishedAt() != nil {
		finished := build.GetFinishedAt().AsTime().UTC().Format(time.RFC3339)
		rows = append(rows, [2]string{"Finished", finished})
	}
	if build.GetImageDeletedAt() != nil {
		deleted := build.GetImageDeletedAt().AsTime().UTC().Format(time.RFC3339)
		rows = append(rows, [2]string{"Image deleted", deleted})
	} else if build.GetImageDeletionStartedAt() != nil {
		started := build.GetImageDeletionStartedAt().AsTime().UTC().Format(time.RFC3339)
		rows = append(rows, [2]string{"Image deletion started", started})
	}
	for _, row := range rows {
		if row[1] == "" {
			continue
		}
		fmt.Fprintf(w, "%s:\t%s\n", row[0], row[1])
	}
	return w.Flush()
}

func newBuildLogsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "logs <build-id>",
		Short: "Show a build's logs",
		Long: `Show a build's logs. With --follow, keeps printing them and the build's status until
the build finishes; Ctrl-C stops following without canceling the build.

Examples:
  loco build logs 0199b6c4-5d1e-7f00-8000-000000000001
  loco build logs 0199b6c4-5d1e-7f00-8000-000000000001 --follow`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBuildLogs(cmd, args[0])
		},
	}
	cmd.Flags().BoolP("follow", "f", false, "Follow the build until it finishes")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func runBuildLogs(cmd *cobra.Command, buildID string) error {
	opts, err := readLogOptions(cmd)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	emit := logEmitter(ctx, cmd.OutOrStdout(), opts.json, nil)
	t, err := cmdutil.ResolveLogin(cmd)
	if err != nil {
		return err
	}
	follow := follower(cmd, t)
	build, err := follow.GetBuild(ctx, buildID)
	if err != nil {
		return err
	}
	workspaceID, err := workspaceOf(ctx, t, build)
	if err != nil {
		return err
	}

	status := build.GetStatus()
	if opts.follow && !sourcebuild.Finished(status) {
		follow.Emit = emit
		follow.QuietState = opts.json
		_, followErr := follow.Follow(ctx, build, workspaceID)
		return followErr
	}

	start := build.GetCreatedAt().AsTime()
	end := time.Now()
	if build.GetFinishedAt() != nil {
		end = build.GetFinishedAt().AsTime().Add(finishedLogMargin)
	}
	filter := logstream.BuildFilter(workspaceID, buildID)
	logs := &logstream.Client{Observability: t.Clients.Observability}
	window := logstream.Window{Start: start, End: end}
	streamErr := logs.Stream(ctx, filter, window, emit)
	if ctx.Err() != nil {
		return nil
	}
	return streamErr
}

func newBuildCancelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cancel <build-id>",
		Short: "Cancel a build that has not finished",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			t, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			req := &buildv1.CancelBuildRequest{BuildId: args[0]}

			resp, err := t.Clients.Build.CancelBuild(ctx, req)
			if err != nil {
				return fmt.Errorf("cancel build %s: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			canceled := resp.GetBuild()
			description := sourcebuild.Describe(canceled)
			_, err = fmt.Fprintln(cmd.OutOrStdout(), description)
			return err
		},
	}
	cmdutil.AddOutputFlag(cmd)
	return cmd
}
