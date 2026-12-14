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
	"github.com/team-loco/loco/api/pkg/githubapp"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	errRepositoryBuildNoRepo   = errors.New("the file does not build the service from a repository")
	errRepositoryBuildUploaded = errors.New("the request deploys the service from an uploaded build")
)

// repositoryBuild is a service the apply builds from its repository: the source the file sets
// and the branch's latest commit the plan read.
type repositoryBuild struct {
	source genDb.GithubSource
	commit githubapp.Commit
}

// repositoryBuilds returns the source and commit of each service the request builds from its repository.
func (s *PlanServer) repositoryBuilds(
	ctx context.Context,
	planned *plannedFile,
	req *planv1.ApplyRequest,
) (map[string]repositoryBuild, error) {
	names := req.GetRepositoryBuilds()
	if len(names) == 0 {
		return map[string]repositoryBuild{}, nil
	}
	if s.jobs == nil || s.builds.config.RegistryHost == "" {
		return nil, buildsUnavailable(ErrBuildsNotEnabled)
	}
	if _, err := buildCluster(ctx, s.queries, s.builds.config); err != nil {
		return nil, err
	}
	builds := make(map[string]repositoryBuild, len(names))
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
		var dockerfile *string
		if desired.Dockerfile != "" {
			dockerfile = &desired.Dockerfile
		}
		builds[service] = repositoryBuild{
			source: genDb.GithubSource{
				EnvironmentID:  planned.env.ID,
				InstallationID: resolved.InstallationID,
				Repository:     desired.Repository,
				Branch:         desired.Branch,
				Folder:         desired.Context,
				DockerfilePath: dockerfile,
			},
			commit: resolved.Commit,
		}
	}
	return builds, nil
}

func invalidRepositoryBuild(reason error, service string) error {
	return rpcerr.New(connect.CodeInvalidArgument, fmt.Errorf("%w: %s", reason, service))
}

// startRepositoryBuilds records a build of each repository build's commit and queues its download
// in tx, as a build from the dashboard or a push does, and sets it as the build the apply deploys.
func (s *PlanServer) startRepositoryBuilds(
	ctx context.Context,
	tx pgx.Tx,
	a *applier,
) ([]*planv1.StartedBuild, error) {
	qtx := genDb.New(tx)
	started := make([]*planv1.StartedBuild, 0, len(a.repositoryBuilds))
	for _, service := range slices.Sorted(maps.Keys(a.repositoryBuilds)) {
		build := a.repositoryBuilds[service]
		res := a.live.resources[service]
		buildID, err := s.builds.queueGitHubBuild(ctx, tx, s.jobs, res, build.source, build.commit)
		if err != nil {
			return nil, err
		}
		source := &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: new(buildID.String())}
		a.builds[service], err = pinDockerfileBuild(ctx, qtx, res.ID, source, s.defaults.TargetPlatform)
		if err != nil {
			return nil, err
		}
		started = append(started, &planv1.StartedBuild{
			Service:    service,
			BuildId:    buildID.String(),
			Repository: build.source.Repository,
			Branch:     build.source.Branch,
			Commit:     build.commit.SHA,
			Folder:     build.source.Folder,
		})
	}
	return started, nil
}
