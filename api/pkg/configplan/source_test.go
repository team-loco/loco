package configplan

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/team-loco/loco/internal/locofile"
)

const (
	testRepo       = "acme/web"
	testRepository = "Acme/Web"
	testBranch     = "main"
	testNextBranch = "next"
)

func repoService(branch string) locofile.Service {
	service := fileService()
	service.Dockerfile = ""
	service.Repo = testRepo
	service.Branch = branch
	return service
}

func repoInput(service locofile.Service, live ...Service) Input {
	in := input(map[string]locofile.Service{webService: service}, live...)
	in.Sources = map[Source]SourceResult{
		{Repo: testRepo}:                         {Repository: testRepository, Branch: testBranch},
		{Repo: testRepo, Branch: testNextBranch}: {Repository: testRepository, Branch: testNextBranch},
	}
	return in
}

func builtRepoService() Service {
	state := liveState()
	state.Dockerfile = ""
	state.Repository = testRepository
	state.Branch = testBranch
	state.AutoDeploy = true
	return Service{
		Name:           webService,
		Partial:        testPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          state,
	}
}

func TestRepoServiceIsCreatedWithTheResolvedRepositoryAndBranch(t *testing.T) {
	op := onlyOperation(t, compute(t, repoInput(repoService(""))))
	if op.Kind != KindCreate || !op.NeedsDeploy {
		t.Fatalf("operation = %+v, want a create that needs a deploy", op)
	}
	if op.Desired.Repository != testRepository || op.Desired.Branch != testBranch || op.Desired.Dockerfile != "" {
		t.Fatalf("desired = %+v, want %s on the default branch without a Dockerfile", op.Desired, testRepository)
	}
	for _, want := range []Change{
		{Path: pathRepo, After: testRepository},
		{Path: pathBranch, After: testBranch},
		{Path: PathAutoDeploy, After: strconv.FormatBool(true)},
	} {
		if !slices.Contains(op.Changes, want) {
			t.Fatalf("changes = %v, want %v", op.Changes, want)
		}
	}
}

func TestChangedBranchIsAnUpdateThatNeedsADeploy(t *testing.T) {
	op := onlyOperation(t, compute(t, repoInput(repoService(testNextBranch), builtRepoService())))
	want := []Change{{Path: pathBranch, Before: testBranch, After: testNextBranch}}
	if op.Kind != KindUpdate || !op.NeedsDeploy || !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("operation = %+v, want an update of the branch that needs a deploy", op)
	}
}

func TestUnchangedRepoServicePlansNothing(t *testing.T) {
	plan := compute(t, repoInput(repoService(""), builtRepoService()))
	if len(plan.Operations) != 0 || len(plan.Errors) != 0 {
		t.Fatalf("plan = %+v, want nothing", plan)
	}
}

func TestDroppedRepoShowsTheSourceRemoved(t *testing.T) {
	service := repoService("")
	service.Repo = ""
	op := onlyOperation(t, compute(t, repoInput(service, builtRepoService())))
	want := []Change{
		{Path: PathAutoDeploy, Before: strconv.FormatBool(true)},
		{Path: pathBranch, Before: testBranch},
		{Path: pathRepo, Before: testRepository},
	}
	if op.Kind != KindUpdate || !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("operation = %+v, want the repository and branch removed", op)
	}
}

func TestAutoDeployOffIsAnUpdateThatNeedsNoDeploy(t *testing.T) {
	service := repoService("")
	service.AutoDeploy = new(false)
	op := onlyOperation(t, compute(t, repoInput(service, builtRepoService())))
	want := []Change{{Path: PathAutoDeploy, Before: strconv.FormatBool(true), After: strconv.FormatBool(false)}}
	if op.Kind != KindUpdate || op.NeedsDeploy || !reflect.DeepEqual(want, op.Changes) || op.Desired.AutoDeploy {
		t.Fatalf("operation = %+v, want an update turning auto-deploy off without a deploy", op)
	}
}

func TestUnresolvedRepoIsAnError(t *testing.T) {
	in := repoInput(repoService(""))
	in.Sources[Source{Repo: testRepo}] = SourceResult{Err: errors.New("GitHub: Branch not found")}
	planErr := onlyError(t, compute(t, in), ErrRepoUnresolved)
	if planErr.Service != webService || planErr.Path != pathRepo {
		t.Fatalf("error = %+v, want one at %s.%s", planErr, webService, pathRepo)
	}
}

func TestRepoPathsOutsideTheRepositoryAreErrors(t *testing.T) {
	service := repoService("")
	service.Context = "./app"
	service.Dockerfile = "../Dockerfile"
	plan := compute(t, repoInput(service))
	paths := make([]string, 0, len(plan.Errors))
	for _, planErr := range plan.Errors {
		paths = append(paths, planErr.Path)
	}
	if want := []string{pathContext, pathDockerfile}; !reflect.DeepEqual(want, paths) || len(plan.Operations) != 0 {
		t.Fatalf("plan = %+v, want errors at %v", plan, want)
	}
}

func TestRepoJobIsCreatedWithTheRepository(t *testing.T) {
	job := fileJob()
	job.Image = ""
	job.Repo = testRepo
	in := jobInput(map[string]locofile.Job{backupJob: job})
	in.Sources = map[Source]SourceResult{{Repo: testRepo}: {Repository: testRepository, Branch: testBranch}}
	op := onlyOperation(t, compute(t, in))
	if op.Desired.Repository != testRepository || op.Desired.Branch != testBranch {
		t.Fatalf("desired = %+v, want %s on the default branch", op.Desired, testRepository)
	}
}
