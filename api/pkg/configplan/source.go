package configplan

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/team-loco/loco/internal/locofile"
)

const (
	pathRepo   = "repo"
	pathBranch = "branch"
	// PathAutoDeploy is the plan path of whether a push to the branch deploys it.
	PathAutoDeploy = "autoDeploy"
)

var (
	ErrRepoUnresolved = errors.New("repository could not be resolved")
	ErrRepoFolder     = errors.New("with repo, context must be '.' or a relative folder inside the repository")
	ErrRepoDockerfile = errors.New("with repo, dockerfile must be a relative path inside context")
)

// Source is a repo and branch as the file writes them; Branch is empty for the repository's default.
type Source struct {
	Repo   string
	Branch string
}

// SourceResult is a Source resolved through an installation of the organization, or why it was not.
type SourceResult struct {
	Repository     string
	Branch         string
	InstallationID int64
	Err            error
}

// setSource fills the desired repository and branch from the resolution made before Compute, and
// auto-deploy as the file sets it, on when unset.
func setSource(
	name string, desired *State, source Source, autoDeploy *bool, sources map[Source]SourceResult,
) []Error {
	if source.Repo == "" {
		return nil
	}
	desired.AutoDeploy = autoDeploy == nil || *autoDeploy
	result := sources[source]
	if result.Err != nil {
		unresolved := fmt.Errorf("%w: %s: %w", ErrRepoUnresolved, source.Repo, result.Err)
		return []Error{{Service: name, Path: pathRepo, Err: unresolved}}
	}
	desired.Repository = result.Repository
	desired.Branch = result.Branch
	var errs []Error
	if desired.Context != locofile.DefaultContext && !insideRepository(desired.Context) {
		errs = append(errs, Error{Service: name, Path: pathContext, Err: ErrRepoFolder})
	}
	if desired.Dockerfile != "" && !insideRepository(desired.Dockerfile) {
		errs = append(errs, Error{Service: name, Path: pathDockerfile, Err: ErrRepoDockerfile})
	}
	return errs
}

// insideRepository reports whether path is relative with no '.', '..' or empty segment, as SetSource requires.
func insideRepository(path string) bool {
	if strings.HasPrefix(path, "/") {
		return false
	}
	return !slices.ContainsFunc(strings.Split(path, "/"), func(segment string) bool {
		return segment == "" || segment == "." || segment == ".."
	})
}

// ChangesSource reports whether an operation changes the repository, branch, folder or Dockerfile.
func ChangesSource(op Operation) bool {
	return slices.ContainsFunc(op.Changes, func(change Change) bool {
		switch change.Path {
		case pathRepo, pathBranch, pathContext, pathDockerfile:
			return true
		}
		return false
	})
}
