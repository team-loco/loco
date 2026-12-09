package locofile

import (
	"encoding/json/v2"
	"fmt"
	"maps"
)

// OverrideImage returns the file with the service or job called name running image in
// environment, in place of a source build.
func OverrideImage(file *File, name, environment, image string) ([]byte, error) {
	fields := map[string]any{
		"image":      image,
		"dockerfile": nil,
		"context":    nil,
		"repo":       nil,
		"branch":     nil,
		"autoDeploy": nil,
	}
	return withOverrides(file, environment, map[string]map[string]any{name: fields})
}

// OverrideUploads returns the file with each named service or job building from the uploaded
// directory in environment, without its repo, branch and autoDeploy.
func OverrideUploads(file *File, environment string, names []string) ([]byte, error) {
	overrides := make(map[string]map[string]any, len(names))
	for _, name := range names {
		overrides[name] = map[string]any{"repo": nil, "branch": nil, "autoDeploy": nil}
	}
	return withOverrides(file, environment, overrides)
}

// OverrideDockerfiles returns the file with each named service or job building with its
// Dockerfile, a path relative to its context, in environment.
func OverrideDockerfiles(file *File, environment string, dockerfiles map[string]string) ([]byte, error) {
	overrides := make(map[string]map[string]any, len(dockerfiles))
	for name, dockerfile := range dockerfiles {
		overrides[name] = map[string]any{"dockerfile": dockerfile}
	}
	return withOverrides(file, environment, overrides)
}

// cloneObject copies a decoded mapping, or starts an empty one where the document has none.
func cloneObject(value any) map[string]any {
	object, isObject := value.(map[string]any)
	if !isObject {
		return map[string]any{}
	}
	return maps.Clone(object)
}

// withOverrides returns the file with fields merged into the environment override of each
// named service or job, leaving the rest of the document as written.
func withOverrides(file *File, environment string, overrides map[string]map[string]any) ([]byte, error) {
	raw, err := rawDocument(file)
	if err != nil {
		return nil, err
	}
	document := maps.Clone(raw)
	for name, fields := range overrides {
		section := keyServices
		if _, isJob := file.Jobs[name]; isJob {
			section = keyJobs
		}
		entries, ok := document[section].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrServiceNotFound, name)
		}
		entry, found := entries[name].(map[string]any)
		if !found {
			return nil, fmt.Errorf("%w: %s", ErrServiceNotFound, name)
		}
		entry = maps.Clone(entry)
		environments := cloneObject(entry[keyEnvironments])
		override := cloneObject(environments[environment])
		maps.Copy(override, fields)
		environments[environment] = override
		entry[keyEnvironments] = environments
		entries = maps.Clone(entries)
		entries[name] = entry
		document[section] = entries
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("encode environment override: %w", err)
	}
	return encoded, nil
}
