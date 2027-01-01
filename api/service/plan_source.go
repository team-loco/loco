package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/api/pkg/tracing"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpc"
	"google.golang.org/protobuf/proto"
)

const planResolveSourcesSpan = "plan.resolve_sources"

// resolveSources resolves each repo and branch of the file through the organization's GitHub installations.
func (s *PlanServer) resolveSources(
	ctx context.Context,
	workspaceID uuid.UUID,
	services map[string]locofile.Service,
	jobs map[string]locofile.Job,
) (map[configplan.Source]configplan.SourceResult, error) {
	distinct := fileSources(services, jobs)
	resolved := make(map[configplan.Source]configplan.SourceResult, len(distinct))
	if len(distinct) == 0 {
		return resolved, nil
	}
	ctx, span := tracing.Start(ctx, planResolveSourcesSpan)
	defer span.End()
	orgID, err := s.queries.GetOrganizationIDByWorkspaceID(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("get workspace organization: %w", err)
	}
	readAt, err := s.queries.GetDatabaseTime(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the request time: %w", err)
	}
	// Sources that name one branch differently, such as by omitting the default branch, build one commit.
	commits := map[[2]string]githubapp.Commit{}
	for _, source := range distinct {
		result, err := s.resolveSource(ctx, orgID, source)
		if err != nil {
			return nil, err
		}
		branch := [2]string{result.Repository, result.Branch}
		if commit, seen := commits[branch]; seen {
			result.Commit = commit
		} else if result.Err == nil {
			commits[branch] = result.Commit
		}
		result.ReadAt = readAt
		resolved[source] = result
	}
	return resolved, nil
}

func (s *PlanServer) resolveSource(
	ctx context.Context,
	orgID uuid.UUID,
	source configplan.Source,
) (configplan.SourceResult, error) {
	installationID, repo, err := resolveRepository(ctx, s.queries, s.github, orgID, source.Repo)
	if err != nil {
		return sourceFailure(err)
	}
	branch := cmp.Or(source.Branch, repo.DefaultBranch)
	commit, err := s.github.Branch(ctx, installationID, repo.FullName, branch)
	if err != nil {
		result, failErr := sourceFailure(gitHubCallError(err))
		if result.Err != nil {
			result.Err = fmt.Errorf("branch %s: %w", branch, result.Err)
		}
		return result, failErr
	}
	return configplan.SourceResult{
		Repository: repo.FullName, Branch: branch, InstallationID: installationID, Commit: commit,
	}, nil
}

// sourceFailure makes a public GitHub answer a plan error, and fails the plan on anything else.
func sourceFailure(err error) (configplan.SourceResult, error) {
	if failsPlan(err) {
		return configplan.SourceResult{}, err
	}
	connectErr, _ := errors.AsType[*connect.Error](err)
	return configplan.SourceResult{Err: errors.New(connectErr.Message())}, nil
}

// failsPlan reports a missing GitHub App, which the CLI turns into the install page, or a private error.
func failsPlan(err error) bool {
	_, installRequired := rpc.ErrorDetail[*githubv1.InstallationRequired](err)
	_, unavailable := rpc.ErrorDetail[*githubv1.GitHubUnavailable](err)
	_, public := errors.AsType[*connect.Error](err)
	return installRequired || unavailable || !public
}

// fileSources returns, sorted and once each, the repos and branches the services and jobs build from.
func fileSources(services map[string]locofile.Service, jobs map[string]locofile.Job) []configplan.Source {
	sources := map[configplan.Source]bool{}
	for _, service := range services {
		if service.Repo != "" {
			sources[configplan.Source{Repo: service.Repo, Branch: service.Branch}] = true
		}
	}
	for _, job := range jobs {
		if job.Repo != "" {
			sources[configplan.Source{Repo: job.Repo, Branch: job.Branch}] = true
		}
	}
	return slices.SortedFunc(maps.Keys(sources), func(a, b configplan.Source) int {
		return strings.Compare(a.Repo+"\x00"+a.Branch, b.Repo+"\x00"+b.Branch)
	})
}

// syncSource saves or deletes the resource's source in the environment as the desired state sets it.
func (a *applier) syncSource(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	desired configplan.State,
) error {
	if a.sources == nil {
		return nil
	}
	if leftAlone := desired.Image != "" || (a.keepSavedSources && desired.Repository == ""); leftAlone {
		return nil
	}
	key := genDb.GetGitHubSourceParams{ResourceID: res.ID, EnvironmentID: a.env.ID}
	previous, err := gitHubSourceIfAny(ctx, qtx, key)
	if err != nil {
		return err
	}
	if desired.Repository == "" {
		if previous == nil {
			return nil
		}
		if _, err = qtx.DeleteGitHubSource(ctx, genDb.DeleteGitHubSourceParams(key)); err != nil {
			return fmt.Errorf("delete GitHub source: %w", err)
		}
		return recordSourceChange(ctx, qtx, res, key, previous, nil)
	}
	var dockerfile *string
	if desired.Dockerfile != "" {
		dockerfile = &desired.Dockerfile
	}
	resolved, err := resolvedSource(a.sources, desired)
	if err != nil {
		return err
	}
	saved, err := saveSource(ctx, qtx, genDb.UpsertGitHubSourceParams{
		ResourceID:     res.ID,
		EnvironmentID:  a.env.ID,
		InstallationID: resolved.InstallationID,
		Repository:     desired.Repository,
		Branch:         desired.Branch,
		Folder:         desired.Context,
		DockerfilePath: dockerfile,
		AutoDeploy:     &desired.AutoDeploy,
	})
	if err != nil {
		return err
	}
	after := sourceProto(saved)
	if proto.Equal(previous, after) {
		return nil
	}
	return recordSourceChange(ctx, qtx, res, key, previous, after)
}

// resolvedSource is how the plan resolved the desired state's repository and branch.
func resolvedSource(
	sources map[configplan.Source]configplan.SourceResult, desired configplan.State,
) (configplan.SourceResult, error) {
	for _, result := range sources {
		if result.Repository == desired.Repository && result.Branch == desired.Branch {
			return result, nil
		}
	}
	return configplan.SourceResult{}, fmt.Errorf("%w: %s", configplan.ErrRepoUnresolved, desired.Repository)
}
