package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	errRepositoryBuildNoRepo   = errors.New("the file does not build the service from a repository")
	errRepositoryBuildUploaded = errors.New("the request deploys the service from an uploaded build")
)

// repositoryBuilds returns the source the plan resolved for each service the request builds
// from its repository.
func (s *PlanServer) repositoryBuilds(
	ctx context.Context,
	planned *plannedFile,
	req *planv1.ApplyRequest,
) (map[string]configplan.SourceResult, error) {
	names := req.GetRepositoryBuilds()
	builds := make(map[string]configplan.SourceResult, len(names))
	for _, service := range names {
		desired := planned.plan.Desired[service]
		if desired.Repository == "" {
			return nil, invalidRepositoryBuild(errRepositoryBuildNoRepo, service)
		}
		if _, uploaded := req.GetBuilds()[service]; uploaded {
			return nil, invalidRepositoryBuild(errRepositoryBuildUploaded, service)
		}
		resolved, err := resolvedSource(planned.sources, desired)
		if err != nil {
			return nil, err
		}
		builds[service] = resolved
	}
	if len(builds) == 0 {
		return builds, nil
	}
	if s.jobs == nil || s.builds.config.RegistryHost == "" {
		return nil, buildsUnavailable(ErrBuildsNotEnabled)
	}
	if _, err := buildCluster(ctx, s.queries, s.builds.config, string(s.builds.config.TargetPlatform)); err != nil {
		return nil, err
	}
	return builds, nil
}

func invalidRepositoryBuild(reason error, service string) error {
	return rpcerr.New(connect.CodeInvalidArgument, fmt.Errorf("%w: %s", reason, service))
}

// startRepositoryBuilds builds each repository build's commit from the source the operations
// saved, queues its download in tx as a build from the dashboard or a push does, and sets it as
// the build the apply deploys.
func (s *PlanServer) startRepositoryBuilds(
	ctx context.Context,
	tx pgx.Tx,
	a *applier,
) ([]*planv1.StartedBuild, error) {
	qtx := genDb.New(tx)
	started := make([]*planv1.StartedBuild, 0, len(a.repositoryBuilds))
	for _, service := range slices.Sorted(maps.Keys(a.repositoryBuilds)) {
		resolved := a.repositoryBuilds[service]
		res := a.live.resources[service]
		key := genDb.GetGitHubSourceParams{ResourceID: res.ID, EnvironmentID: a.env.ID}
		source, err := qtx.GetGitHubSource(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("get the saved source of %s: %w", service, err)
		}
		buildID, err := s.builds.queueGitHubBuild(ctx, tx, s.jobs, res, source, resolved.Commit, resolved.ReadAt)
		if err != nil {
			return nil, err
		}
		build := &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: new(buildID.String())}
		a.builds[service], err = pinDockerfileBuild(ctx, qtx, res.ID, build, s.defaults.TargetPlatform)
		if err != nil {
			return nil, err
		}
		started = append(started, &planv1.StartedBuild{
			Service:    service,
			BuildId:    buildID.String(),
			Repository: source.Repository,
			Branch:     source.Branch,
			Commit:     resolved.Commit.SHA,
			Folder:     source.Folder,
		})
	}
	return started, nil
}
