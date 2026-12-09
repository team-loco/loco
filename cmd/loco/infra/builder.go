package infra

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/team-loco/loco/internal/locofile"
)

// pinBuilders settles how each source service and job of the environment is built and writes
// that into the file the API plans: one without a configured Dockerfile builds with the
// Dockerfile at the root of its context when it is a regular file, and with Railpack otherwise;
// the builder refuses a symlinked Dockerfile. dir is the directory the source is packed from. One
// with a repo is left to the API, which picks its builder from the commit it builds.
func pinBuilders(dir string, file *locofile.File, data []byte, environment string) (*locofile.File, []byte, error) {
	resolved, err := resolveFile(file, "the file", environment)
	if err != nil {
		return nil, nil, err
	}
	sources := resolved.sources()
	detected := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		source := sources[name]
		if source.image != "" || source.dockerfile != "" || source.repo != "" {
			continue
		}
		context := firstSet(source.context, locofile.DefaultContext)
		if isRegularFile(filepath.Join(dir, context, locofile.DefaultDockerfile)) {
			detected[name] = locofile.DefaultDockerfile
		}
	}
	if len(detected) == 0 {
		return file, data, nil
	}
	data, err = locofile.OverrideDockerfiles(file, environment, detected)
	if err != nil {
		return nil, nil, err
	}
	file, err = locofile.Parse(data)
	if err != nil {
		return nil, nil, err
	}
	return file, data, nil
}

func isRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// builderLine names the builder a service's build uses.
func builderLine(target buildTarget) string {
	if target.dockerfile == "" {
		return fmt.Sprintf("%s: building with Railpack in %s", target.name, target.context)
	}
	return fmt.Sprintf("%s: building with Dockerfile %s in %s", target.name, target.dockerfile, target.context)
}

// deployBuilders pins the builders of the file a deploy plans; with local, repository services build from dir too.
func deployBuilders(
	dir string,
	file *locofile.File,
	data []byte,
	environment string,
	local bool,
) (*locofile.File, []byte, error) {
	if local {
		var err error
		if file, data, err = localUploads(file, data, environment); err != nil {
			return nil, nil, err
		}
	}
	return pinBuilders(dir, file, data, environment)
}

// localUploads returns the file with every repository service and job of the environment building
// from the uploaded directory instead, for --local.
func localUploads(file *locofile.File, data []byte, environment string) (*locofile.File, []byte, error) {
	resolved, err := resolveFile(file, "the file", environment)
	if err != nil {
		return nil, nil, err
	}
	var names []string
	for name, source := range resolved.sources() {
		if source.repo != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return file, data, nil
	}
	data, err = locofile.OverrideUploads(file, environment, names)
	if err != nil {
		return nil, nil, err
	}
	file, err = locofile.Parse(data)
	if err != nil {
		return nil, nil, err
	}
	return file, data, nil
}
