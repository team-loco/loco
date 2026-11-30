package locofile

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// merge applies an environment override to a service: objects merge recursively, lists and
// scalars replace whole, and a null removes the key. Neither input is modified.
func merge(service, override map[string]any) map[string]any {
	merged := maps.Clone(service)
	if merged == nil {
		merged = map[string]any{}
	}
	for key, value := range override {
		if value == nil {
			delete(merged, key)
			continue
		}
		overrideObject, overrideIsObject := value.(map[string]any)
		baseObject, baseIsObject := merged[key].(map[string]any)
		if overrideIsObject && baseIsObject {
			merged[key] = merge(baseObject, overrideObject)
			continue
		}
		merged[key] = value
	}
	return merged
}

// Resolve returns every service as it applies to env, with that environment's override merged
// in and services the override disables left out. Each merged service is validated.
func Resolve(file *File, env string) (map[string]Service, error) {
	return resolve(file, env, keyServices, validateService)
}

func resolve[T any](file *File, env, section string, check func(string, T) []error) (map[string]T, error) {
	entries, err := rawEntries(file, section)
	if err != nil {
		return nil, err
	}

	resolved := make(map[string]T, len(entries))
	for _, name := range sortedKeys(entries) {
		base := maps.Clone(entries[name])
		environments, hasEnvironments := base[keyEnvironments].(map[string]any)
		delete(base, keyEnvironments)

		override, hasOverride := environments[env].(map[string]any)
		if hasEnvironments && hasOverride {
			if enabled, isBool := override[keyEnabled].(bool); isBool && !enabled {
				continue
			}
			override = maps.Clone(override)
			delete(override, keyEnabled)
			base = merge(base, override)
		}

		entry, err := decodeEntry[T](base)
		if err != nil {
			return nil, &FieldError{Path: entryPath(section, name, keyEnvironments, env), Err: err}
		}
		path := fmt.Sprintf("%s (environment %s)", entryPath(section, name), env)
		if errs := check(path, entry); len(errs) > 0 {
			return nil, errors.Join(errs...)
		}
		resolved[name] = entry
	}
	return resolved, nil
}

// Disabled returns, sorted, the names of the services and cron jobs the file disables for env.
func Disabled(file *File, env string) []string {
	names := disabledIn(file.Services, func(service Service) *bool { return service.Environments[env].Enabled })
	names = append(names, disabledIn(file.Crons, func(cron Cron) *bool { return cron.Environments[env].Enabled })...)
	slices.Sort(names)
	return names
}

func disabledIn[T any](entries map[string]T, enabled func(T) *bool) []string {
	var names []string
	for name, entry := range entries {
		if flag := enabled(entry); flag != nil && !*flag {
			names = append(names, name)
		}
	}
	return names
}

// rawDocument is the file as decoded JSON, the form overrides merge in.
func rawDocument(file *File) (map[string]any, error) {
	if file.raw != nil {
		return file.raw, nil
	}
	encoded, err := json.Marshal(file)
	if err != nil {
		return nil, fmt.Errorf("encode file: %w", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(encoded, &raw); err != nil {
		return nil, fmt.Errorf("decode file: %w", err)
	}
	return raw, nil
}

// rawEntries returns the entries of one section, services or crons; a missing section has none.
func rawEntries(file *File, section string) (map[string]map[string]any, error) {
	raw, err := rawDocument(file)
	if err != nil {
		return nil, err
	}
	entries, hasSection := raw[section].(map[string]any)
	if !hasSection {
		return map[string]map[string]any{}, nil
	}
	result := make(map[string]map[string]any, len(entries))
	for name, value := range entries {
		fields, ok := value.(map[string]any)
		if !ok {
			return nil, &FieldError{Path: entryPath(section, name), Err: ErrNotAnObject}
		}
		result[name] = fields
	}
	return result, nil
}

func decodeEntry[T any](fields map[string]any) (T, error) {
	var entry T
	encoded, err := json.Marshal(fields)
	if err != nil {
		return entry, fmt.Errorf("encode entry: %w", err)
	}
	if err := json.Unmarshal(encoded, &entry, json.RejectUnknownMembers(true)); err != nil {
		return entry, newDecodeError(err)
	}
	return entry, nil
}
