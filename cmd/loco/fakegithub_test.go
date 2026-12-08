package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/rogpeppe/go-internal/testscript"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	"github.com/team-loco/loco/gen/go/loco/build/v1/buildv1connect"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	"github.com/team-loco/loco/gen/go/loco/github/v1/githubv1connect"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	fakeInstallURL = "https://github.test/apps/loco/installations/new?state=synthetic"
	fakeRepoCommit = "3333333333333333333333333333333333333333"
	sourceTypeRepo = "github"
)

// fakeGitHub holds the repositories the organization's installation can read, by lowercased
// OWNER/REPO, and the sources applies saved, by resource ID.
type fakeGitHub struct {
	repos   map[string]*githubv1.Repository
	sources map[string]*githubv1.SetSourceRequest
}

type fakeGitHubService struct {
	githubv1connect.UnimplementedGitHubServiceHandler

	api *fakeAPI
}

func (f *fakeAPI) call(ctx context.Context, procedure string) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	_, _, err := f.authenticate(connect.Spec{Procedure: procedure}, info.RequestHeader())
	return err
}

func (s *fakeGitHubService) ResolveRepository(
	ctx context.Context,
	req *githubv1.ResolveRepositoryRequest,
) (*githubv1.ResolveRepositoryResponse, error) {
	if err := s.api.call(ctx, githubv1connect.GitHubServiceResolveRepositoryProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	repo, err := s.api.platform.github.resolve(req.GetRepository())
	if err != nil {
		return nil, err
	}
	return &githubv1.ResolveRepositoryResponse{Repository: repo}, nil
}

// resolve finds a repository the installation reads, or fails with an InstallationRequired detail.
func (g *fakeGitHub) resolve(repository string) (*githubv1.Repository, error) {
	name := strings.TrimPrefix(strings.ToLower(repository), "https://github.com/")
	repo, ok := g.repos[name]
	if !ok {
		connectErr := rpcerr.New(connect.CodeFailedPrecondition,
			fmt.Errorf("the organization has not installed the GitHub App on %s", strings.Split(name, "/")[0]))
		detail, err := connectproto.NewErrorDetail(&githubv1.InstallationRequired{})
		if err != nil {
			return nil, err
		}
		return nil, connectErr.WithDetail(detail)
	}
	return repo, nil
}

// fileSources returns the repository source of every service and job the file runs in the fake
// environment, nil for one built from uploads, as the API's plan resolves them.
func (p *fakePlatform) fileSources(data []byte) (map[string]*githubv1.SetSourceRequest, error) {
	file, err := locofile.Parse(data)
	if err != nil {
		return nil, err
	}
	services, err := locofile.Resolve(file, fakeEnvironmentName)
	if err != nil {
		return nil, err
	}
	jobs, err := locofile.ResolveJobs(file, fakeEnvironmentName)
	if err != nil {
		return nil, err
	}
	// An image service or job keeps its saved source, so it has no entry.
	written := map[string][4]string{}
	for name, service := range services {
		if service.Image == "" {
			written[name] = [4]string{service.Repo, service.Branch, service.Context, service.Dockerfile}
		}
	}
	for name, job := range jobs {
		if job.Image == "" {
			written[name] = [4]string{job.Repo, job.Branch, job.Context, job.Dockerfile}
		}
	}
	sources := make(map[string]*githubv1.SetSourceRequest, len(written))
	for name, fields := range written {
		if fields[0] == "" {
			sources[name] = nil
			continue
		}
		repo, resolveErr := p.github.resolve(fields[0])
		if resolveErr != nil {
			return nil, resolveErr
		}
		source := &githubv1.SetSourceRequest{
			Repository: repo.GetFullName(), Branch: cmp.Or(fields[1], repo.GetDefaultBranch()),
			Folder: cmp.Or(fields[2], "."),
		}
		if fields[3] != "" {
			source.DockerfilePath = new(fields[3])
		}
		sources[name] = source
	}
	return sources, nil
}

// saveSources saves or deletes the sources of the named services that exist, as an apply does.
func (p *fakePlatform) saveSources(sources map[string]*githubv1.SetSourceRequest, names []string) {
	for _, name := range names {
		id, exists := p.resourceID(name)
		if !exists {
			continue
		}
		if sources[name] == nil {
			delete(p.github.sources, id)
			continue
		}
		source := proto.CloneOf(sources[name])
		source.ResourceId = id
		p.github.sources[id] = source
	}
}

func (s *fakeGitHubService) StartInstallation(
	ctx context.Context,
	_ *githubv1.StartInstallationRequest,
) (*githubv1.StartInstallationResponse, error) {
	if err := s.api.call(ctx, githubv1connect.GitHubServiceStartInstallationProcedure); err != nil {
		return nil, err
	}
	return &githubv1.StartInstallationResponse{InstallUrl: fakeInstallURL}, nil
}

func (s *fakeGitHubService) GetSource(
	ctx context.Context,
	req *githubv1.GetSourceRequest,
) (*githubv1.GetSourceResponse, error) {
	if err := s.api.call(ctx, githubv1connect.GitHubServiceGetSourceProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	saved, ok := s.api.platform.github.sources[req.GetResourceId()]
	if !ok {
		return &githubv1.GetSourceResponse{}, nil
	}
	return &githubv1.GetSourceResponse{Source: &githubv1.Source{
		Repository: saved.GetRepository(), Branch: saved.GetBranch(), Folder: saved.GetFolder(),
		DockerfilePath: saved.DockerfilePath,
	}}, nil
}

func (s *fakeBuildService) CreateGitHubBuild(
	ctx context.Context,
	req *buildv1.CreateGitHubBuildRequest,
) (*buildv1.CreateGitHubBuildResponse, error) {
	f := s.api
	if err := f.call(ctx, buildv1connect.BuildServiceCreateGitHubBuildProcedure); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	source, ok := f.platform.github.sources[req.GetResourceId()]
	if !ok {
		return nil, rpcerr.New(connect.CodeFailedPrecondition, errors.New("no saved GitHub source"))
	}
	build := &buildv1.Build{
		Id:                  fmt.Sprintf("0199b6c4-5d1e-7f00-8000-%012d", len(f.platform.builds)+1),
		ResourceId:          req.GetResourceId(),
		OriginEnvironmentId: &req.EnvironmentId,
		Status:              buildv1.BuildStatus_BUILD_STATUS_QUEUED,
		SourceType:          sourceTypeRepo,
		DockerfilePath:      source.DockerfilePath,
		Context:             source.GetFolder(),
		ImageRepository:     fakeImageRepo,
		CreatedAt:           timestamppb.Now(),
		GitRepository:       &source.Repository,
		GitCommit:           new(fakeRepoCommit),
		GitBranch:           &source.Branch,
		GitCommitMessage:    new("Ship it"),
	}
	f.platform.builds = append(f.platform.builds, build)
	return &buildv1.CreateGitHubBuildResponse{Build: build}, nil
}

// cmdFakeGitHub handles github-repo, which lets the installation read a repository, github-saved,
// which saves a source for a service whose repository the installation reads, and github-source,
// which checks a service's saved source or, negated, that it has none.
func cmdFakeGitHub(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	switch args[0] {
	case "github-repo":
		requireArgs(ts, neg, args, 3, "fakeapi github-repo <OWNER/REPO> <default branch>")
		api.mu.Lock()
		defer api.mu.Unlock()
		api.platform.github.repos[strings.ToLower(args[1])] = &githubv1.Repository{
			FullName: args[1], DefaultBranch: args[2], InstallationId: 1,
		}
	case "github-saved":
		requireArgs(ts, neg, args, 4, "fakeapi github-saved <service> <OWNER/REPO> <branch>")
		api.mu.Lock()
		defer api.mu.Unlock()
		api.platform.github.repos[strings.ToLower(args[2])] = &githubv1.Repository{
			FullName: args[2], DefaultBranch: args[3], InstallationId: 1,
		}
		api.platform.addResource(args[1])
		id, _ := api.platform.resourceID(args[1])
		api.platform.github.sources[id] = &githubv1.SetSourceRequest{
			ResourceId: id, Repository: args[2], Branch: args[3], Folder: ".",
		}
	case "github-source":
		if (neg && len(args) != 2) || (!neg && len(args) != 6) {
			ts.Fatalf("usage: [!] fakeapi github-source <service> [<OWNER/REPO> <branch> <folder> <dockerfile|->]")
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		id, _ := api.platform.resourceID(args[1])
		source, saved := api.platform.github.sources[id]
		if neg {
			if saved {
				ts.Fatalf("fakeapi: %s has a saved source %v", args[1], source)
			}
			return true
		}
		dockerfile := source.GetDockerfilePath()
		if dockerfile == "" {
			dockerfile = "-"
		}
		got := []string{source.GetRepository(), source.GetBranch(), source.GetFolder(), dockerfile}
		if !saved || strings.Join(got, " ") != strings.Join(args[2:], " ") {
			ts.Fatalf("fakeapi: source of %s = %v (saved %v), want %v", args[1], got, saved, args[2:])
		}
	default:
		return false
	}
	return true
}
