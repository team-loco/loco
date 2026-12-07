package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/rogpeppe/go-internal/testscript"
	"google.golang.org/protobuf/types/known/timestamppb"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	"github.com/team-loco/loco/gen/go/loco/build/v1/buildv1connect"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	"github.com/team-loco/loco/gen/go/loco/github/v1/githubv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	fakeInstallURL = "https://github.test/apps/loco/installations/new?state=synthetic"
	fakeRepoCommit = "3333333333333333333333333333333333333333"
	sourceTypeRepo = "github"
)

// fakeGitHub holds the repositories the organization's installation can read, by lowercased
// OWNER/REPO, and the sources SetSource saved, by resource ID.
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
	name := strings.TrimPrefix(strings.ToLower(req.GetRepository()), "https://github.com/")
	repo, ok := s.api.platform.github.repos[name]
	if !ok {
		connectErr := rpcerr.New(connect.CodeFailedPrecondition,
			fmt.Errorf("the organization has not installed the GitHub App on %s", strings.Split(name, "/")[0]))
		detail, err := connectproto.NewErrorDetail(&githubv1.InstallationRequired{})
		if err != nil {
			return nil, err
		}
		return nil, connectErr.WithDetail(detail)
	}
	return &githubv1.ResolveRepositoryResponse{Repository: repo}, nil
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

func (s *fakeGitHubService) SetSource(
	ctx context.Context,
	req *githubv1.SetSourceRequest,
) (*githubv1.SetSourceResponse, error) {
	if err := s.api.call(ctx, githubv1connect.GitHubServiceSetSourceProcedure); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	if req.GetFolder() == "" {
		req.Folder = "."
	}
	s.api.platform.github.sources[req.GetResourceId()] = req
	return &githubv1.SetSourceResponse{Source: &githubv1.Source{
		Repository: req.GetRepository(), Branch: req.GetBranch(), Folder: req.GetFolder(),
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
// which saves a source for a service, and github-source, which checks a service's saved source.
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
		api.platform.addResource(args[1])
		id, _ := api.platform.resourceID(args[1])
		api.platform.github.sources[id] = &githubv1.SetSourceRequest{
			ResourceId: id, Repository: args[2], Branch: args[3], Folder: ".",
		}
	case "github-source":
		if len(args) != 6 {
			ts.Fatalf("usage: fakeapi github-source <service> <OWNER/REPO> <branch> <folder> <dockerfile|->")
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
