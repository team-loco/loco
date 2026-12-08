package infra

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/gitsource"
	"github.com/team-loco/loco/cmd/internal/sourcebuild"
	"github.com/team-loco/loco/cmd/internal/sourcepack"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/internal/locofile"
)

var (
	errImageTarget = errors.New(
		"--image requires selecting exactly one service; omit the name only for a single-service environment",
	)
	errEmptyImage       = errors.New("image reference must not be empty")
	errServiceNotInFile = errors.New("the file does not run the service or job in this environment")
	errServiceHasImage  = errors.New("the service or job runs a public image and is not built")
	errLocalWithoutFile = errors.New("only a deploy of loco.yaml takes --local")
)

// buildTarget is a service or job the deploy builds; repo is set for one the API builds from its repository.
type buildTarget struct {
	name       string
	dockerfile string
	context    string
	repo       string
}

// resolvedFile is what the file runs in one environment.
type resolvedFile struct {
	services map[string]locofile.Service
	jobs     map[string]locofile.Job
}

// source is how a service or job gets its image: a public image, or a source build from the
// uploaded directory or from a repository.
type source struct {
	image      string
	dockerfile string
	context    string
	repo       string
}

func (r resolvedFile) sources() map[string]source {
	sources := make(map[string]source, len(r.services)+len(r.jobs))
	for name, service := range r.services {
		sources[name] = source{
			image: service.Image, dockerfile: service.Dockerfile, context: service.Context, repo: service.Repo,
		}
	}
	for name, job := range r.jobs {
		sources[name] = source{image: job.Image, dockerfile: job.Dockerfile, context: job.Context, repo: job.Repo}
	}
	return sources
}

func BuildDeployCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "deploy [service...]",
		Short: "Build and deploy an application",
		Long: `Deploy from the current directory. If it has no loco.yaml, Loco deploys one
service using API defaults for the region and resources. Without --port the service
runs as a worker and takes no traffic. With --port it gets a public hostname under a
app domain: the directory name turned into a safe service name with a four-letter
suffix. It builds the directory's source as described below. In a terminal, it
asks for the service name. No file is written. Set --name, --region, --domain,
--dockerfile, or --context to override those choices; --private omits the public
domain. Use --yes without a terminal. --no-file deploys this way even when the
directory has a loco.yaml, which is then neither read nor changed. It needs a service
name, as an argument or --name; a name the file's services use would plan changes to
that service.

If loco.yaml exists, build its source services and apply the file to an environment
with the builds. The file's services and environments remain the source of truth.

The directory that holds loco.yaml is packed once and uploaded for every build; each
service builds from its own context. A service with a dockerfile builds with it, and the
deploy stops when that file is missing. A service without one builds with the Dockerfile at
the root of its context when there is one, and with Railpack (https://railpack.com)
otherwise. The archive honors the .dockerignore in that directory, keeps every Dockerfile it
builds, and never contains .git, .env or .env.* files. A new source service is created
first so it can be built; every other change of the plan is applied with the builds. With
--wait, Ctrl-C detaches without canceling builds or deployments.
Image services are applied without a build. Without service names, every source service the
file runs in the environment is built. Jobs under jobs: build and deploy the same way;
name one like a service.

A service or job with repo builds from a GitHub repository instead: the apply saves its repo,
branch, context and dockerfile as its source in the environment, and the API builds the
branch's latest commit, choosing the builder from that commit. Nothing is uploaded for it, and
other source services of the file still build from the upload. The organization needs the Loco
GitHub App installed with access to the repository; without it, the command prints the page that
installs it and changes nothing. --local builds those services from this directory as uploads
instead, and keeps their saved source.

--repo deploys one service from a GitHub repository without loco.yaml, from any directory,
empty included; it takes the flags for a new service and refuses loco.yaml and --image.
--branch (default: the repository's default branch), --root (default: its root folder) and
--dockerfile, relative to --root, become the service's source in the environment. A later
deploy without --repo builds the current directory and keeps the saved source.

--image deploys a public image without a source build. With loco.yaml, it overrides
one service's image for this deployment without editing the file. Name exactly one
service, or omit its name if the environment runs only one service. The whole file
is still planned and applied. The API resolves image tags and digests before
confirmation.

The plan is shown before anything changes. Destructive operations need
--confirm-destructive and imports need --confirm-import. Without a terminal, --yes
replaces the prompt.

The command returns once the API records the deployments it starts. With --wait it returns
once every one of them runs: its replicas run the deployed configuration and are ready. It
exits with an error when one fails, or is canceled because its service stopped or was
deleted.

Examples:
  loco deploy
  loco deploy --name web --port 8080 --yes
  loco deploy --no-file preview --port 8080 --yes
  loco deploy --name worker --image ghcr.io/acme/worker:release --yes
  loco deploy --repo acme/web --branch main --root app --name web --port 8080 --yes
  loco deploy --env staging --yes
  loco deploy --env staging --yes --wait
  loco deploy --local --yes
  loco deploy web worker --file deploy/loco.yaml
  loco deploy web --image ghcr.io/acme/web:release --yes`,
		RunE: runDeploy,
	}
	addTargetFlags(cmd)
	cmd.Flags().String("image", "", "Deploy from a public image reference without building source")
	cmd.Flags().StringP("file", "f", locofile.FileName, "Path to loco.yaml")
	cmd.Flags().Bool("no-file", false, "Ignore loco.yaml and deploy one service from flags; needs a service name")
	cmd.MarkFlagsMutuallyExclusive("no-file", "file")
	cmd.Flags().String("name", "", "Service name when deploying without loco.yaml (defaults to the directory name)")
	cmd.Flags().Int32("port", 0, "Application port without loco.yaml; without it the service is a worker")
	cmd.Flags().String("region", "", "Region when deploying without loco.yaml (defaults to the API region)")
	cmd.Flags().String("domain", "", "Public hostname when deploying without loco.yaml")
	cmd.Flags().Bool("private", false, "Deploy without a public hostname")
	cmd.Flags().String("dockerfile", "", "Dockerfile path when deploying without loco.yaml")
	cmd.Flags().String("context", "", "Build context when deploying without loco.yaml")
	cmd.Flags().String("repo", "", "Build from a GitHub repository, OWNER/REPO or a github.com URL, without loco.yaml")
	cmd.Flags().String("branch", "", "Branch to build with --repo (defaults to the repository's default branch)")
	cmd.Flags().String("root", "", "Folder inside the repository to build with --repo (defaults to its root)")
	cmd.MarkFlagsMutuallyExclusive("repo", "image")
	cmd.MarkFlagsMutuallyExclusive("repo", "context")
	cmd.Flags().Bool("local", false, "Build the loco.yaml services that have a repo from this directory")
	cmd.Flags().BoolP("yes", "y", false, "Deploy without asking for confirmation")
	cmd.Flags().Bool("confirm-destructive", false, confirmDestructiveUsage)
	cmd.Flags().Bool("confirm-import", false, confirmImportUsage)
	addWaitFlag(cmd)
	return cmd
}

func runDeploy(cmd *cobra.Command, names []string) error {
	confirm, err := readConfirmations(cmd)
	if err != nil {
		return err
	}
	wait, err := readWait(cmd)
	if err != nil {
		return err
	}
	filePath, err := cmd.Flags().GetString("file")
	if err != nil {
		return fmt.Errorf("error reading file flag: %w", err)
	}
	if err = checkRepoFlags(cmd); err != nil {
		return err
	}
	local, err := cmd.Flags().GetBool("local")
	if err != nil {
		return fmt.Errorf("error reading local flag: %w", err)
	}
	file, data, quickDeploy, err := loadDeployFile(cmd, filePath)
	if err != nil {
		return err
	}
	if quickDeploy && local {
		return errLocalWithoutFile
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	t, err := resolveTarget(ctx, cmd)
	if err != nil {
		return err
	}
	dir := filepath.Dir(filePath)
	var upload *buildTarget
	if quickDeploy {
		file, data, upload, err = buildQuickDeploy(cmd, names, t)
		if err != nil {
			return err
		}
		filePath = "current directory"
		names = nil
	}
	environment := t.Environment.GetSlug()
	file, data, err = pinBuilders(dir, file, data, environment)
	if err != nil {
		return err
	}
	resolved, err := resolveFile(file, filePath, environment)
	if err != nil {
		return err
	}
	resolved, targets, data, err := deployTargets(cmd, file, resolved, data, names, environment, quickDeploy)
	if err != nil {
		return err
	}
	if err = warnMultiRegionJobs(os.Stderr, file, []string{environment}); err != nil {
		return err
	}

	plan, err := reviewPlan(ctx, t, filePath, data, confirm)
	if err != nil {
		return err
	}
	if upload != nil {
		// The quick deploy keeps a saved repository source and builds the directory in its place.
		upload.repo = targets[0].repo
		targets, local = []buildTarget{*upload}, true
	}
	repoTargets, uploadTargets := splitTargets(dir, targets, local)
	commit, archive, err := packSource(ctx, dir, uploadTargets)
	if err != nil {
		return err
	}
	if archive != nil {
		defer func() {
			if removeErr := archive.Remove(); removeErr != nil {
				fmt.Fprintf(os.Stdout, "Could not remove %s: %v\n", archive.Path, removeErr)
			}
		}()
	}
	if proceed, askErr := cmdutil.Confirm(cmd, "Deploy?"); !proceed {
		return askErr
	}

	revision := plan.GetRevision()
	created := newTargets(plan.GetOperations(), targets)
	if provision := provisionTargets(plan.GetOperations(), created, repoTargets); len(provision) > 0 {
		provisioned, applyErr := requestApply(ctx, applyRequest{
			target:    t,
			file:      data,
			revision:  revision,
			images:    plan.GetImages(),
			confirm:   confirm,
			provision: provision,
		})
		if applyErr != nil {
			return applyErr
		}
		if len(created) > 0 {
			fmt.Fprintf(os.Stdout, "Created %s before building.\n", strings.Join(created, ", "))
		}
		revision = provisioned.GetRevision()
	}

	builds, err := startBuilds(ctx, t, archive, commit, uploadTargets, repoTargets)
	if err != nil {
		return err
	}
	applied, err := requestApply(ctx, applyRequest{
		target:   t,
		file:     data,
		revision: revision,
		images:   plan.GetImages(),
		confirm:  confirm,
		builds:   builds,
		commit:   commit,
	})
	if err != nil {
		return err
	}
	if writeErr := writeApplied(os.Stdout, applied); writeErr != nil {
		return writeErr
	}
	if reachErr := writeReachability(os.Stdout, resolved); reachErr != nil || !wait {
		return reachErr
	}
	return waitRunning(ctx, t, os.Stdout, applied.GetDeployments())
}

// packSource reads the directory's commit and packs the targets' source.
func packSource(
	ctx context.Context,
	dir string,
	targets []buildTarget,
) (gitsource.Commit, *sourcepack.Archive, error) {
	commit, err := gitsource.Read(ctx, dir)
	if err != nil || len(targets) == 0 {
		return commit, nil, err
	}
	archive, err := packTargets(dir, targets, os.Stdout)
	return commit, archive, err
}

// splitTargets separates the targets the API builds from their repository from those built from
// dir's upload. With local every target builds from dir, and one with a repository and no
// dockerfile builds with the Dockerfile at the root of its context when there is one, as
// pinBuilders settles for the others.
func splitTargets(dir string, targets []buildTarget, local bool) (repo, upload []buildTarget) {
	for _, target := range targets {
		switch {
		case target.repo == "":
			upload = append(upload, target)
		case local:
			if target.dockerfile == "" &&
				isRegularFile(filepath.Join(dir, target.context, locofile.DefaultDockerfile)) {
				target.dockerfile = locofile.DefaultDockerfile
			}
			upload = append(upload, target)
		default:
			repo = append(repo, target)
		}
	}
	return repo, upload
}

// provisionTargets names the services the provisioning apply creates, and the repository ones
// whose saved source the plan changes, which it saves so the API builds the file's source.
func provisionTargets(operations []*planv1.PlanOperation, created []string, repoTargets []buildTarget) []string {
	provision := slices.Clone(created)
	for _, op := range operations {
		if !changesSource(op) || slices.Contains(provision, op.GetService()) {
			continue
		}
		if slices.ContainsFunc(repoTargets, func(target buildTarget) bool { return target.name == op.GetService() }) {
			provision = append(provision, op.GetService())
		}
	}
	return provision
}

// changesSource reports whether an operation changes a saved repository source; configplan.ChangesSource
// in the API owns the same list of paths, update both together.
func changesSource(op *planv1.PlanOperation) bool {
	return slices.ContainsFunc(op.GetChanges(), func(change *planv1.FieldChange) bool {
		switch change.GetPath() {
		case "repo", "branch", "context", "dockerfile":
			return true
		}
		return false
	})
}

// startBuilds builds the upload targets from the archive and the repository targets through the
// API, and returns the builds by service.
func startBuilds(
	ctx context.Context,
	t cmdutil.Target,
	archive *sourcepack.Archive,
	commit gitsource.Commit,
	uploadTargets, repoTargets []buildTarget,
) (map[string]string, error) {
	builds := map[string]string{}
	if len(uploadTargets) > 0 {
		uploaded, err := buildServices(ctx, t, archive, commit, uploadTargets, os.Stdout)
		if err != nil {
			return nil, err
		}
		maps.Copy(builds, uploaded)
	}
	for _, target := range repoTargets {
		build, err := buildFromRepo(ctx, t, target, os.Stdout)
		if err != nil {
			return nil, err
		}
		builds[target.name] = build.GetId()
	}
	return builds, nil
}

func resolveFile(file *locofile.File, filePath, environment string) (resolvedFile, error) {
	services, err := locofile.Resolve(file, environment)
	if err != nil {
		return resolvedFile{}, fmt.Errorf("%s does not resolve for environment %s: %w", filePath, environment, err)
	}
	jobs, err := locofile.ResolveJobs(file, environment)
	if err != nil {
		return resolvedFile{}, fmt.Errorf("%s does not resolve for environment %s: %w", filePath, environment, err)
	}
	return resolvedFile{services: services, jobs: jobs}, nil
}

func deployTargets(
	cmd *cobra.Command,
	file *locofile.File,
	resolved resolvedFile,
	data []byte,
	names []string,
	environment string,
	quickDeploy bool,
) (resolvedFile, []buildTarget, []byte, error) {
	if cmd.Flags().Changed("image") && !quickDeploy {
		image, err := cmd.Flags().GetString("image")
		if err != nil {
			return resolvedFile{}, nil, nil, fmt.Errorf("read image flag: %w", err)
		}
		data, err = imageOverride(file, resolved.sources(), names, environment, image)
		if err != nil {
			return resolvedFile{}, nil, nil, err
		}
		file, err = locofile.Parse(data)
		if err != nil {
			return resolvedFile{}, nil, nil, err
		}
		resolved, err = resolveFile(file, "the file with --image", environment)
		return resolved, nil, data, err
	}
	targets, err := buildTargets(resolved.sources(), names)
	return resolved, targets, data, err
}

func imageOverride(
	file *locofile.File,
	sources map[string]source,
	names []string,
	environment, image string,
) ([]byte, error) {
	if strings.TrimSpace(image) == "" {
		return nil, errEmptyImage
	}
	if len(names) == 0 && len(sources) == 1 {
		names = slices.Collect(maps.Keys(sources))
	}
	if len(names) != 1 {
		return nil, errImageTarget
	}
	if _, exists := sources[names[0]]; !exists {
		return nil, fmt.Errorf("%w: %s", errServiceNotInFile, names[0])
	}
	return locofile.OverrideImage(file, names[0], environment, image)
}

func buildTargets(sources map[string]source, names []string) ([]buildTarget, error) {
	if len(names) == 0 {
		for _, name := range slices.Sorted(maps.Keys(sources)) {
			if sources[name].image == "" {
				names = append(names, name)
			}
		}
	}
	targets := make([]buildTarget, 0, len(names))
	for _, name := range names {
		source, inFile := sources[name]
		if !inFile {
			return nil, fmt.Errorf("%w: %s", errServiceNotInFile, name)
		}
		if source.image != "" {
			return nil, fmt.Errorf("%w: %s", errServiceHasImage, name)
		}
		targets = append(targets, buildTarget{
			name:       name,
			dockerfile: source.dockerfile,
			context:    firstSet(source.context, locofile.DefaultContext),
			repo:       source.repo,
		})
	}
	return targets, nil
}

func firstSet(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

func newTargets(operations []*planv1.PlanOperation, targets []buildTarget) []string {
	var created []string
	for _, op := range operations {
		if op.GetKind() != planv1.PlanOperationKind_PLAN_OPERATION_KIND_CREATE {
			continue
		}
		if slices.ContainsFunc(targets, func(target buildTarget) bool { return target.name == op.GetService() }) {
			created = append(created, op.GetService())
		}
	}
	return created
}

func packTargets(dir string, targets []buildTarget, out io.Writer) (*sourcepack.Archive, error) {
	var dockerfiles []string
	for _, target := range targets {
		if target.dockerfile != "" {
			dockerfiles = append(dockerfiles, path.Join(target.context, target.dockerfile))
		}
	}
	archive, err := sourcepack.Pack(dir, dockerfiles)
	if err != nil {
		return nil, fmt.Errorf("pack %s: %w", dir, err)
	}
	sourcebuild.PackedArchive(out, archive, dir)
	return archive, nil
}

func buildServices(
	ctx context.Context,
	t cmdutil.Target,
	archive *sourcepack.Archive,
	commit gitsource.Commit,
	targets []buildTarget,
	out io.Writer,
) (map[string]string, error) {
	builder := sourcebuild.New(t.Clients, out)
	builds := make(map[string]string, len(targets))
	for _, target := range targets {
		res, lookupErr := t.Service(ctx, target.name)
		if lookupErr != nil {
			return nil, lookupErr
		}
		fmt.Fprintln(out, builderLine(target))
		build, buildErr := builder.Start(ctx, sourcebuild.Input{
			OriginEnvironmentID: t.Environment.GetId(),
			ResourceID:          res.GetId(),
			Archive:             archive,
			Commit:              commit,
			Dockerfile:          target.dockerfile,
			Context:             target.context,
		})
		if buildErr != nil {
			return nil, buildErr
		}
		builds[target.name] = build.GetId()
	}
	return builds, nil
}

func writeReachability(w io.Writer, resolved resolvedFile) error {
	services := resolved.services
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(resolved.jobs)) {
		job := resolved.jobs[name]
		if job.Manual() {
			fmt.Fprintf(&b, "%s runs only on request.\n", name)
			continue
		}
		fmt.Fprintf(&b, "%s runs on schedule %q", name, job.Schedule)
		if job.Timezone != "" {
			fmt.Fprintf(&b, " in %s", job.Timezone)
		}
		b.WriteString(".\n")
	}
	for _, name := range slices.Sorted(maps.Keys(services)) {
		if domains := services[name].Domains; len(domains) > 0 {
			fmt.Fprintf(&b, "%s: https://%s\n", name, domains[0])
			continue
		}
		if services[name].Port == nil {
			fmt.Fprintf(&b, "%s has no port, so it runs as a worker and takes no traffic.\n", name)
			continue
		}
		fmt.Fprintf(&b, "%s has no public URL and takes no internet traffic.\n", name)
	}
	_, err := fmt.Fprint(w, b.String())
	return err
}
