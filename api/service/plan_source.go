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
	"github.com/team-loco/loco/api/pkg/tracing"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpc"
)

const planResolveSourcesSpan = "plan.resolve_sources"

// resolvedSources are the file's repositories and branches resolved for a plan, and the installation
// that reads each repository, by the repository as GitHub spells it.
type resolvedSources struct {
	results       map[configplan.Source]configplan.SourceResult
	installations map[string]int64
}

// resolveSources resolves every repo and branch the services and jobs build from through the
// organization's GitHub installations. A repository no installation reads, or a server without the
// GitHub App, fails the whole plan with the detail the CLI turns into the install page; any other
// answer from GitHub is a plan error at the service.
func (s *PlanServer) resolveSources(
	ctx context.Context,
	workspaceID uuid.UUID,
	services map[string]locofile.Service,
	jobs map[string]locofile.Job,
) (resolvedSources, error) {
	distinct := fileSources(services, jobs)
	resolved := resolvedSources{
		results:       make(map[configplan.Source]configplan.SourceResult, len(distinct)),
		installations: map[string]int64{},
	}
	if len(distinct) == 0 {
		return resolved, nil
	}
	ctx, span := tracing.Start(ctx, planResolveSourcesSpan)
	defer span.End()
	orgID, err := s.queries.GetOrganizationIDByWorkspaceID(ctx, workspaceID)
	if err != nil {
		return resolvedSources{}, fmt.Errorf("get workspace organization: %w", err)
	}
	for _, source := range distinct {
		result, installationID, err := s.resolveSource(ctx, orgID, source)
		if err != nil {
			return resolvedSources{}, err
		}
		resolved.results[source] = result
		if result.Err == nil {
			resolved.installations[result.Repository] = installationID
		}
	}
	return resolved, nil
}

func (s *PlanServer) resolveSource(
	ctx context.Context,
	orgID uuid.UUID,
	source configplan.Source,
) (configplan.SourceResult, int64, error) {
	installationID, repo, err := resolveRepository(ctx, s.queries, s.github, orgID, source.Repo)
	if err != nil {
		return sourceFailure(err)
	}
	branch := cmp.Or(source.Branch, repo.DefaultBranch)
	if _, err = s.github.Branch(ctx, installationID, repo.FullName, branch); err != nil {
		result, _, failErr := sourceFailure(gitHubCallError(err))
		if result.Err != nil {
			result.Err = fmt.Errorf("branch %s: %w", branch, result.Err)
		}
		return result, 0, failErr
	}
	return configplan.SourceResult{Repository: repo.FullName, Branch: branch}, installationID, nil
}

// sourceFailure makes a public GitHub answer a plan error, and fails the plan on anything else.
func sourceFailure(err error) (configplan.SourceResult, int64, error) {
	if failsPlan(err) {
		return configplan.SourceResult{}, 0, err
	}
	connectErr, _ := errors.AsType[*connect.Error](err)
	return configplan.SourceResult{Err: errors.New(connectErr.Message())}, 0, nil
}

// failsPlan reports whether resolving a repository failed for want of the GitHub App, which the
// CLI turns into the install page, or for a reason the caller may not see.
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

// syncSource saves the desired repository as the resource's source in the environment, or deletes
// the saved one when the file builds the resource from uploads, and records the change. An image
// service keeps its saved source.
func (a *applier) syncSource(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	desired configplan.State,
) error {
	if a.installations == nil || desired.Image != "" {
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
	saved, err := qtx.UpsertGitHubSource(ctx, genDb.UpsertGitHubSourceParams{
		ResourceID:     res.ID,
		EnvironmentID:  a.env.ID,
		InstallationID: a.installations[desired.Repository],
		Repository:     desired.Repository,
		Branch:         desired.Branch,
		Folder:         desired.Context,
		DockerfilePath: dockerfile,
	})
	if err != nil {
		return fmt.Errorf("save GitHub source: %w", err)
	}
	after := sourceProto(saved)
	if previous != nil && sameSource(previous, after) {
		return nil
	}
	return recordSourceChange(ctx, qtx, res, key, previous, after)
}

func sameSource(a, b *githubv1.Source) bool {
	return a.GetRepository() == b.GetRepository() && a.GetBranch() == b.GetBranch() &&
		a.GetFolder() == b.GetFolder() && a.GetDockerfilePath() == b.GetDockerfilePath()
}

// provisionSource brings the saved source of an existing service in line with the file without
// any other change of its operation, so the API can build the repository before the apply deploys it.
// A service new to the environment has no configuration there to hang the source on, so its whole
// operation runs; it has no build in the environment, so nothing deploys.
func (a *applier) provisionSource(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	res := a.live.resources[op.Service]
	config, configured := a.live.configurations[res.ID]
	if !configured {
		return a.update(ctx, qtx, op)
	}
	if err := a.syncSource(ctx, qtx, res, op.Desired); err != nil {
		return err
	}
	key := genDb.GetGitHubSourceParams{ResourceID: res.ID, EnvironmentID: a.env.ID}
	if _, err := bumpRevisionIf(ctx, qtx, key, config.Revision); err != nil {
		return err
	}
	return bumpEnvironmentRevision(ctx, qtx, a.env.ID)
}
