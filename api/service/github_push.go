package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/api/reqctx"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	// GitHubWebhookPath receives the GitHub App's webhook deliveries.
	GitHubWebhookPath = "/github/webhook"
	// GitHubDeliveryRetention outlasts the three days GitHub lets a delivery be redelivered.
	GitHubDeliveryRetention = 7 * 24 * time.Hour
	// gitHubPushAttempts is how often a push deploy runs before it is dropped.
	gitHubPushAttempts = 5
	// maxWebhookBytes is GitHub's cap on a delivery's payload.
	maxWebhookBytes = 25 << 20

	gitHubEventPush        = "push"
	gitHubEventPullRequest = "pull_request"
)

// GitHubWebhook receives GitHub's deliveries: it queues a deploy of each saved source tracking a
// pushed branch, and an update of a pull request's previews.
type GitHubWebhook struct {
	db      *pgxpool.Pool
	queries genDb.Querier
	jobs    *river.Client[pgx.Tx]
	secret  []byte
}

func NewGitHubWebhook(
	db *pgxpool.Pool, queries genDb.Querier, jobs *river.Client[pgx.Tx], secret string,
) *GitHubWebhook {
	return &GitHubWebhook{db: db, queries: queries, jobs: jobs, secret: []byte(secret)}
}

func (h *GitHubWebhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > maxWebhookBytes {
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBytes))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		http.Error(w, "unreadable payload", http.StatusBadRequest)
		return
	}
	if !githubapp.ValidSignature(h.secret, body, r.Header.Get("X-Hub-Signature-256")) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	event := r.Header.Get("X-Github-Event")
	if event != gitHubEventPush && event != gitHubEventPullRequest {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	delivery, err := uuid.Parse(r.Header.Get("X-Github-Delivery"))
	if err != nil {
		http.Error(w, "invalid delivery ID", http.StatusBadRequest)
		return
	}
	var jobs []river.InsertManyParams
	if event == gitHubEventPush {
		jobs, err = h.pushJobs(r.Context(), body)
	} else {
		jobs, err = h.pullRequestJobs(r.Context(), body)
	}
	if errors.Is(err, errInvalidPayload) {
		http.Error(w, "invalid "+event+" payload", http.StatusBadRequest)
		return
	}
	queued := 0
	if err == nil {
		queued, err = h.queue(r.Context(), delivery, jobs)
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to queue a GitHub delivery", "delivery", delivery, "event", event,
			"error", err)
		http.Error(w, "could not queue the "+event, http.StatusInternalServerError)
		return
	}
	if queued == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// pushJobs is a deploy per saved source tracking the pushed branch: none for a tag or a deleted
// branch.
func (h *GitHubWebhook) pushJobs(ctx context.Context, body []byte) ([]river.InsertManyParams, error) {
	var push githubapp.Push
	if err := json.Unmarshal(body, &push); err != nil {
		return nil, errInvalidPayload
	}
	branch, isBranch := push.Branch()
	if !isBranch {
		return nil, nil
	}
	sources, err := h.queries.ListGitHubPushSources(ctx, genDb.ListGitHubPushSourcesParams{
		InstallationID: push.Installation.ID, Repository: push.Repository.FullName, Branch: branch,
	})
	if err != nil {
		return nil, fmt.Errorf("list sources tracking the branch: %w", err)
	}
	jobs := make([]river.InsertManyParams, 0, len(sources))
	for _, source := range sources {
		jobs = append(jobs, river.InsertManyParams{
			Args: GitHubPushArgs{
				ResourceID:    source.ResourceID,
				EnvironmentID: source.EnvironmentID,
				Repository:    source.Repository,
				Branch:        branch,
				Commit:        push.After,
				Message:       push.HeadCommit.Message,
				Pusher:        push.Sender.Login,
			},
			InsertOpts: &river.InsertOpts{MaxAttempts: gitHubPushAttempts},
		})
	}
	return jobs, nil
}

// queue records the delivery and queues its jobs, and returns how many it queued: none for a
// delivery seen before.
func (h *GitHubWebhook) queue(ctx context.Context, delivery uuid.UUID, jobs []river.InsertManyParams) (int, error) {
	if len(jobs) == 0 {
		return 0, nil
	}
	err := inTx(ctx, h.db, func(tx pgx.Tx) error {
		recorded, recordErr := genDb.New(tx).RecordGitHubDelivery(ctx, delivery)
		if recordErr != nil {
			return fmt.Errorf("record delivery: %w", recordErr)
		}
		if recorded == 0 {
			jobs = nil
			return nil
		}
		if _, insertErr := h.jobs.InsertManyTx(ctx, tx, jobs); insertErr != nil {
			return fmt.Errorf("queue jobs: %w", insertErr)
		}
		return nil
	})
	return len(jobs), err
}

// GitHubPushArgs is one saved source a push deploys, and the pushed commit.
type GitHubPushArgs struct {
	ResourceID    uuid.UUID `json:"resource_id"`
	EnvironmentID uuid.UUID `json:"environment_id"`
	Repository    string    `json:"repository"`
	Branch        string    `json:"branch"`
	Commit        string    `json:"commit"`
	Message       string    `json:"message"`
	Pusher        string    `json:"pusher"`
}

func (GitHubPushArgs) Kind() string { return "github_push_deploy" }

// GitHubPushWorker builds the pushed commit of a saved source and deploys it to the regions that
// run the resource in the source's environment, as the dashboard's deploy of a source does.
type GitHubPushWorker struct {
	river.WorkerDefaults[GitHubPushArgs]

	db          *pgxpool.Pool
	builds      buildRecorder
	deployments *DeploymentServer
}

func NewGitHubPushWorker(
	db *pgxpool.Pool,
	config BuildConfig,
	counts *configv1.CountLimits,
	deployments *DeploymentServer,
) *GitHubPushWorker {
	return &GitHubPushWorker{db: db, builds: buildRecorder{config: config, counts: counts}, deployments: deployments}
}

func (w *GitHubPushWorker) Work(ctx context.Context, job *river.Job[GitHubPushArgs]) error {
	ctx = audit.WithPush(ctx, audit.Push{Login: job.Args.Pusher, Commit: job.Args.Commit})
	// Completing the job in the deploy's transaction keeps a rescued run from deploying the push again.
	err := inTx(ctx, w.db, func(tx pgx.Tx) error {
		if err := w.deploy(ctx, tx, job); err != nil {
			return err
		}
		return completeJob(ctx, tx, job)
	})
	refusal, refused := pushRefusal(err)
	if !refused {
		return err
	}
	slog.InfoContext(ctx, "push deploy refused", "resourceId", job.Args.ResourceID,
		"environmentId", job.Args.EnvironmentID, "commit", job.Args.Commit, "error", err)
	return inTx(ctx, w.db, func(tx pgx.Tx) error {
		if err := w.refuse(ctx, tx, job, refusal); err != nil {
			return err
		}
		return completeJob(ctx, tx, job)
	})
}

// hasVersionSince reports whether someone chose another version for the environment at or after since.
func hasVersionSince(
	ctx context.Context, qtx *genDb.Queries, resourceID, environmentID uuid.UUID, since time.Time,
) (bool, error) {
	built, err := qtx.HasBuildRequestedSince(ctx, genDb.HasBuildRequestedSinceParams{
		ResourceID: resourceID, EnvironmentID: environmentID, Since: since,
	})
	if err != nil {
		return false, fmt.Errorf("look for a build newer than the push: %w", err)
	}
	if built {
		return true, nil
	}
	deployed, err := qtx.HasOtherVersionDeployedSince(ctx, genDb.HasOtherVersionDeployedSinceParams{
		ResourceID: resourceID, EnvironmentID: environmentID, Since: since,
	})
	if err != nil {
		return false, fmt.Errorf("look for a deployment newer than the push: %w", err)
	}
	return deployed, nil
}

// deploy builds the commit and deploys it in tx, unless the source stopped tracking the branch,
// the environment got another version after the push arrived, or nothing runs there to replace.
func (w *GitHubPushWorker) deploy(ctx context.Context, tx pgx.Tx, job *river.Job[GitHubPushArgs]) error {
	qtx := genDb.New(tx)
	target, tracked, err := lockPushTarget(ctx, qtx, job.Args)
	if err != nil || !tracked {
		return err
	}
	replaced, err := hasVersionSince(ctx, qtx, target.resource.ID, target.env.ID, job.CreatedAt)
	if err != nil {
		return err
	}
	if replaced {
		slog.InfoContext(ctx, "push not deployed: the environment has a newer version",
			"resourceId", target.resource.ID, "environmentId", target.env.ID, "commit", job.Args.Commit)
		return nil
	}
	live, err := listLiveDeploymentsForEnvironment(ctx, qtx, target.resource.ID, target.env.ID)
	if err != nil {
		return err
	}
	if len(live) == 0 {
		slog.InfoContext(ctx, "push not deployed: nothing runs in the environment",
			"resourceId", target.resource.ID, "environmentId", target.env.ID)
		return nil
	}
	if _, err = buildCluster(ctx, qtx, w.builds.config, string(w.builds.config.TargetPlatform)); err != nil {
		return err
	}
	buildID, err := w.builds.queueGitHubBuild(ctx, tx, river.ClientFromContext[pgx.Tx](ctx), target.resource,
		target.source, pushCommit(job.Args), job.CreatedAt)
	if err != nil {
		return err
	}
	ctx = reqctx.WithPrincipal(ctx, pushPrincipal(target.resource.WorkspaceID))
	for _, running := range runningDeployments(live) {
		if err = w.redeploy(ctx, qtx, target.resource, target.env, running, buildID); err != nil {
			return err
		}
	}
	return nil
}

// refuse records the push as a failed build with the refusal's message, where the build of a
// push the API accepted shows.
func (w *GitHubPushWorker) refuse(
	ctx context.Context,
	tx pgx.Tx,
	job *river.Job[GitHubPushArgs],
	refusal *connect.Error,
) error {
	qtx := genDb.New(tx)
	target, tracked, err := lockPushTarget(ctx, qtx, job.Args)
	if err != nil || !tracked {
		return err
	}
	buildID, err := w.builds.insertGitHubBuild(
		ctx, qtx, target.resource, target.source, pushCommit(job.Args), job.CreatedAt,
	)
	if err != nil {
		return err
	}
	message := refusal.Message()
	if _, err = qtx.FailAwaitingBuild(ctx, genDb.FailAwaitingBuildParams{ID: buildID, Message: message}); err != nil {
		return fmt.Errorf("fail refused push build: %w", err)
	}
	return events.ObserveBuild(ctx, qtx, buildID, target.resource.ID, events.Observation{
		Type: events.BuildFailed, Reason: events.BuildFailurePushRefused, Message: message,
	})
}

// pushTarget is the resource, environment and saved source a push deploys.
type pushTarget struct {
	resource genDb.Resource
	env      genDb.Environment
	source   genDb.GithubSource
}

// lockPushTarget locks the resource's organization, environment and resource for the push, and
// reports false when either is gone or its source no longer tracks the push.
func lockPushTarget(ctx context.Context, qtx *genDb.Queries, args GitHubPushArgs) (pushTarget, bool, error) {
	var target pushTarget
	var err error
	target.resource, err = qtx.GetResourceByID(ctx, args.ResourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return pushTarget{}, false, nil
	}
	if err != nil {
		return pushTarget{}, false, fmt.Errorf("get resource: %w", err)
	}
	target.env, err = qtx.GetEnvironmentByID(ctx, args.EnvironmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return pushTarget{}, false, nil
	}
	if err != nil {
		return pushTarget{}, false, fmt.Errorf("get environment: %w", err)
	}
	if err = lockOrganization(ctx, qtx, target.resource.WorkspaceID); err != nil {
		return pushTarget{}, false, err
	}
	if _, err = lockEnvironment(ctx, qtx, target.env.ID); err != nil {
		return pushTarget{}, false, err
	}
	if err = lockResource(ctx, qtx, target.resource.ID); err != nil {
		return pushTarget{}, false, err
	}
	target.source, err = qtx.GetGitHubSource(ctx, genDb.GetGitHubSourceParams{
		ResourceID: target.resource.ID, EnvironmentID: target.env.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return pushTarget{}, false, nil
	}
	if err != nil {
		return pushTarget{}, false, fmt.Errorf("get GitHub source: %w", err)
	}
	return target, tracksPush(target.source, args), nil
}

// pushPrincipal is who a push deploys as: the system, reading the resource's workspace, which
// covers the secrets and resources the variables of the deployment it replaces refer to.
func pushPrincipal(workspaceID uuid.UUID) reqctx.Principal {
	return reqctx.Principal{Scopes: []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeRead},
	}}
}

// errInvalidPayload means a delivery's body is not the event its header names.
var errInvalidPayload = errors.New("invalid payload")

// permanentRefusals are the codes of a refusal a retry of the same push meets again.
var permanentRefusals = []connect.Code{
	connect.CodeInvalidArgument,
	connect.CodeFailedPrecondition,
	connect.CodeAlreadyExists,
	connect.CodeResourceExhausted,
	connect.CodeNotFound,
	connect.CodePermissionDenied,
	connect.CodeOutOfRange,
}

// pushRefusal returns err as a refusal that fails every retry; a transient error is not one.
func pushRefusal(err error) (*connect.Error, bool) {
	refusal, isConnect := rpcerr.Public(err)
	if !isConnect {
		refusal, isConnect = errors.AsType[*connect.Error](err)
	}
	if !isConnect {
		return nil, false
	}
	return refusal, slices.Contains(permanentRefusals, refusal.Code())
}

func completeJob(ctx context.Context, tx pgx.Tx, job *river.Job[GitHubPushArgs]) error {
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return fmt.Errorf("complete push job: %w", err)
	}
	return nil
}

func pushCommit(args GitHubPushArgs) githubapp.Commit {
	return githubapp.Commit{SHA: args.Commit, Message: args.Message}
}

// redeploy deploys the build to the regions the running deployment holds, with that deployment's
// spec and the resource's stored variables, command and args.
func (w *GitHubPushWorker) redeploy(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	env genDb.Environment,
	running runningDeployment,
	buildID uuid.UUID,
) error {
	spec, err := converter.StoredDeploymentSpec(running.deployment, resource.Type)
	if err != nil {
		return fmt.Errorf("decode deployment %s: %w", running.deployment.ID, err)
	}
	// lockPushTarget holds the environment's lock, which a save of the run settings waits on, so
	// the push deploys the settings it reads here.
	stored, err := storedRun(ctx, qtx, resource.ID, env.ID)
	if err != nil {
		return err
	}
	build := &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: new(buildID.String())}
	spec = specWithRun(spec, stored, build, running.regions)
	d := deploymentRequest{
		req: &deploymentv1.CreateDeploymentRequest{
			ResourceId: resource.ID.String(), EnvironmentId: env.ID.String(), Regions: running.regions, Spec: spec,
		},
		resource: resource,
		env:      env,
		trigger:  genDb.DeploymentTriggerPush,
	}
	if d.input, err = w.deployments.loadInput(ctx, qtx, d); err != nil {
		return err
	}
	_, err = w.deployments.deploy(ctx, qtx, d)
	return err
}

// tracksPush reports whether the source still builds the pushed branch with auto-deploy on.
func tracksPush(source genDb.GithubSource, args GitHubPushArgs) bool {
	if !source.AutoDeploy {
		return false
	}
	return source.Branch == args.Branch && strings.EqualFold(source.Repository, args.Repository)
}

// runningDeployment is a deployment that runs the resource now, and the regions it runs.
type runningDeployment struct {
	deployment genDb.Deployment
	regions    []string
}

// runningDeployments groups the live regions by the deployment running them, newest first.
func runningDeployments(live []liveDeployment) []runningDeployment {
	var running []runningDeployment
	index := map[uuid.UUID]int{}
	for _, region := range live {
		i, seen := index[region.ID]
		if !seen {
			i = len(running)
			index[region.ID] = i
			running = append(running, runningDeployment{deployment: region.Deployment})
		}
		running[i].regions = append(running[i].regions, region.Region)
	}
	return running
}

func onlyRegions(
	targets map[string]*deploymentv1.RegionDeploymentTarget, regions []string,
) map[string]*deploymentv1.RegionDeploymentTarget {
	kept := make(map[string]*deploymentv1.RegionDeploymentTarget, len(regions))
	for _, region := range regions {
		kept[region] = targets[region]
	}
	return kept
}

// withPushData adds the pusher's GitHub login and the pushed commit to an event's data when ctx acts on a push.
func withPushData(ctx context.Context, data map[string]any) map[string]any {
	if push, ok := audit.PushFrom(ctx); ok {
		data[events.FieldGitHubLogin] = push.Login
		data[events.FieldCommit] = push.Commit
	}
	return data
}
