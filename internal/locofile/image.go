package locofile

import (
	"encoding/json/v2"
	"fmt"
	"maps"
)

// OverrideImage returns the file with the service or cron job called name running image in
// environment, in place of a source build.
func OverrideImage(file *File, name, environment, image string) ([]byte, error) {
	section := keyServices
	if _, isCron := file.Crons[name]; isCron {
		section = keyCrons
	}
	entries, err := rawEntries(file, section)
	if err != nil {
		return nil, err
	}
	fields, found := entries[name]
	if !found {
		return nil, fmt.Errorf("%w: %s", ErrServiceNotFound, name)
	}
	entry := maps.Clone(fields)
	environments, hasEnvironments := entry[keyEnvironments].(map[string]any)
	if hasEnvironments {
		environments = maps.Clone(environments)
	} else {
		environments = map[string]any{}
	}
	override, hasOverride := environments[environment].(map[string]any)
	if hasOverride {
		override = maps.Clone(override)
	} else {
		override = map[string]any{}
	}
	override["image"] = image
	override["dockerfile"] = nil
	override["context"] = nil
	environments[environment] = override
	entry[keyEnvironments] = environments
	entries[name] = entry

	raw, err := rawDocument(file)
	if err != nil {
		return nil, err
	}
	document := maps.Clone(raw)
	document[section] = entries
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("encode image override: %w", err)
	}
	return encoded, nil
}
