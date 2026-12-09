package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/githubapp"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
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

	gitHubEventPush = "push"
)

// GitHubWebhook receives GitHub's push deliveries and queues a deploy of each saved source tracking the branch.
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
	if r.Header.Get("X-Github-Event") != gitHubEventPush {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	delivery, err := uuid.Parse(r.Header.Get("X-Github-Delivery"))
	if err != nil {
		http.Error(w, "invalid delivery ID", http.StatusBadRequest)
		return
	}
	var push githubapp.Push
	if err = json.Unmarshal(body, &push); err != nil {
		http.Error(w, "invalid push payload", http.StatusBadRequest)
		return
	}
	queued, err := h.queue(r.Context(), delivery, push)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to queue a GitHub push", "delivery", delivery, "error", err)
		http.Error(w, "could not queue the push", http.StatusInternalServerError)
		return
	}
	if queued == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// queue records the delivery and queues a deploy per source tracking the pushed branch, and
// returns how many it queued: none for a tag, a deleted branch or a delivery seen before.
func (h *GitHubWebhook) queue(ctx context.Context, delivery uuid.UUID, push githubapp.Push) (int, error) {
	branch, isBranch := push.Branch()
	if !isBranch {
		return 0, nil
	}
	sources, err := h.queries.ListGitHubPushSources(ctx, genDb.ListGitHubPushSourcesParams{
		InstallationID: push.Installation.ID, Repository: push.Repository.FullName, Branch: branch,
	})
	if err != nil {
		return 0, fmt.Errorf("list sources tracking the branch: %w", err)
	}
	if len(sources) == 0 {
		return 0, nil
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
	err = inTx(ctx, h.db, func(tx pgx.Tx) error {
		recorded, recordErr := genDb.New(tx).RecordGitHubDelivery(ctx, delivery)
		if recordErr != nil {
			return fmt.Errorf("record delivery: %w", recordErr)
		}
		if recorded == 0 {
			jobs = nil
			return nil
		}
		if _, insertErr := h.jobs.InsertManyTx(ctx, tx, jobs); insertErr != nil {
			return fmt.Errorf("queue push deploys: %w", insertErr)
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
	args := job.Args
	ctx = audit.WithPush(ctx, audit.Push{Login: args.Pusher, Commit: args.Commit})
	// Completing the job in the deploy's transaction keeps a rescued run from deploying the push again.
	err := inTx(ctx, w.db, func(tx pgx.Tx) error {
		if err := w.deploy(ctx, tx, args); err != nil {
			return err
		}
		_, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job)
		return err
	})
	if _, refused := errors.AsType[*connect.Error](err); refused {
		// A refusal, such as no build cluster or a region without a cluster, fails every retry too.
		slog.WarnContext(ctx, "push deploy refused",
			"resourceId", args.ResourceID, "environmentId", args.EnvironmentID, "commit", args.Commit, "error", err)
		return river.JobCancel(err)
	}
	return err
}

// deploy builds the commit and deploys it in tx, unless the source stopped tracking the branch,
// turned auto-deploy off, or nothing runs in the environment to replace.
func (w *GitHubPushWorker) deploy(ctx context.Context, tx pgx.Tx, args GitHubPushArgs) error {
	qtx := genDb.New(tx)
	resource, err := qtx.GetResourceByID(ctx, args.ResourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get resource: %w", err)
	}
	env, err := qtx.GetEnvironmentByID(ctx, args.EnvironmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get environment: %w", err)
	}
	if err = lockOrganization(ctx, qtx, resource.WorkspaceID); err != nil {
		return err
	}
	if _, err = lockEnvironment(ctx, qtx, env.ID); err != nil {
		return err
	}
	if err = lockResource(ctx, qtx, resource.ID); err != nil {
		return err
	}
	source, err := qtx.GetGitHubSource(ctx, genDb.GetGitHubSourceParams{
		ResourceID: resource.ID, EnvironmentID: env.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get GitHub source: %w", err)
	}
	if !tracksPush(source, args) {
		return nil
	}
	live, err := listLiveDeploymentsForEnvironment(ctx, qtx, resource.ID, env.ID)
	if err != nil {
		return err
	}
	if len(live) == 0 {
		slog.InfoContext(ctx, "push not deployed: nothing runs in the environment",
			"resourceId", resource.ID, "environmentId", env.ID)
		return nil
	}
	if _, err = buildCluster(ctx, qtx, w.builds.config); err != nil {
		return err
	}
	buildID, err := w.builds.queueGitHubBuild(ctx, tx, river.ClientFromContext[pgx.Tx](ctx), resource, source,
		githubapp.Commit{SHA: args.Commit, Message: args.Message})
	if err != nil {
		return err
	}
	for _, running := range runningDeployments(live) {
		if err = w.redeploy(ctx, qtx, resource, env, running, buildID); err != nil {
			return err
		}
	}
	return nil
}

// redeploy deploys the build to the regions the running deployment holds, with that deployment's spec.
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
	spec = specWithBuild(spec, buildID, running.regions)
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
	return source.AutoDeploy && source.Branch == args.Branch && strings.EqualFold(source.Repository, args.Repository)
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

// specWithBuild is the deployment spec for the regions with its image replaced by the build's output.
func specWithBuild(
	spec *deploymentv1.DeploymentSpec, buildID uuid.UUID, regions []string,
) *deploymentv1.DeploymentSpec {
	spec = proto.CloneOf(spec)
	build := &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: new(buildID.String())}
	if job := spec.GetJob(); job != nil {
		job.Build, job.Regions = build, onlyRegions(job.GetRegions(), regions)
		return spec
	}
	service := spec.GetService()
	service.Build, service.Regions = build, onlyRegions(service.GetRegions(), regions)
	return spec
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
