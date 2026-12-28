package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"

	"github.com/team-loco/loco/internal/platformrelease"
)

const yamlIndent = 2

// publishCharts publishes the release's Loco charts and records their references, on the registry clusters know
// as address, in manifest.
func (t *tool) publishCharts(
	directory string, r *registry, address string, manifest releaseManifest, replace bool,
) error {
	names := repositories(r.repository)
	for _, name := range charts {
		chart, err := t.packagedChart(directory, name, manifest)
		if err != nil {
			return err
		}
		published, err := r.publish(t.ctx, names[name], manifest.Version, chart, replace)
		if err != nil {
			return err
		}
		if !replace {
			found, publicErr := r.public().manifest(t.ctx, names[name], published, false)
			if publicErr != nil {
				return fmt.Errorf("chart must permit anonymous pulls: %w", publicErr)
			}
			if found != published {
				return fmt.Errorf("chart must permit anonymous pulls: %s", name)
			}
		}
		manifest.Artifacts[name] = address + "/" + names[name] + "@" + published
	}
	return nil
}

func (t *tool) renderCharts(output string, manifest releaseManifest) error {
	directory, err := os.MkdirTemp("", "loco-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	for _, name := range charts {
		chart, packageErr := t.packagedChart(directory, name, manifest)
		if packageErr != nil {
			return packageErr
		}
		if err = os.WriteFile(filepath.Join(output, name+".tgz"), chart.data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// packagedChart packages a Loco chart at the release's version, with the release's values as its defaults.
func (t *tool) packagedChart(directory, name string, manifest releaseManifest) (artifact, error) {
	release, ok := platformrelease.Lookup(name)
	if !ok {
		return artifact{}, fmt.Errorf("unknown chart %s", name)
	}
	if err := platformrelease.ValidateImages(manifest.Images); err != nil {
		return artifact{}, err
	}
	source := filepath.Join(directory, name)
	if err := os.CopyFS(source, os.DirFS(filepath.Join(t.root, "charts", name))); err != nil {
		return artifact{}, err
	}
	path := filepath.Join(source, "values.yaml")
	values, err := os.ReadFile(path)
	if err != nil {
		return artifact{}, err
	}
	values, err = withDefaults(values, release.Values(manifest.Version, manifest.CoreCommit, manifest.Images))
	if err != nil {
		return artifact{}, fmt.Errorf("set the release's values of %s: %w", name, err)
	}
	// #nosec G703 -- The path is a repository chart's name under a new temporary directory.
	if err = os.WriteFile(path, values, 0o600); err != nil {
		return artifact{}, err
	}
	if _, err = t.run(
		"helm", "package", source,
		"--version", manifest.Version, "--app-version", manifest.Version, "--destination", directory,
	); err != nil {
		return artifact{}, err
	}
	data, err := os.ReadFile(filepath.Join(directory, name+"-"+manifest.Version+".tgz"))
	if err != nil {
		return artifact{}, err
	}
	config, err := t.value("charts/"+name+"/Chart.yaml", "", "")
	if err != nil {
		return artifact{}, err
	}
	metadata, ok := config.(object)
	if !ok {
		return artifact{}, fmt.Errorf("the Chart.yaml of %s must be an object", name)
	}
	metadata[fieldVersion], metadata["appVersion"] = manifest.Version, manifest.Version
	return artifact{name, manifest.Version, data, metadata, helmLayerType}, nil
}

// withDefaults returns a values file with defaults set and its comments kept. The file must hold every key it sets.
func withDefaults(data []byte, defaults map[string]any) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 {
		return nil, fmt.Errorf("want one YAML document, found %d", len(document.Content))
	}
	if err := setDefaults(document.Content[0], defaults); err != nil {
		return nil, err
	}
	var result bytes.Buffer
	encoder := yaml.NewEncoder(&result)
	encoder.SetIndent(yamlIndent)
	if err := encoder.Encode(&document); err != nil {
		return nil, err
	}
	return result.Bytes(), encoder.Close()
}

func setDefaults(mapping *yaml.Node, defaults map[string]any) error {
	found := 0
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		key, current := mapping.Content[index].Value, mapping.Content[index+1]
		value, ok := defaults[key]
		if !ok {
			continue
		}
		found++
		if nested, isMap := value.(map[string]any); isMap {
			if err := setDefaults(current, nested); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			continue
		}
		var scalar yaml.Node
		if err := scalar.Encode(value); err != nil {
			return err
		}
		current.Kind, current.Tag, current.Value, current.Style = scalar.Kind, scalar.Tag, scalar.Value, scalar.Style
	}
	if found != len(defaults) {
		return fmt.Errorf("the file lacks %d of the keys a release sets", len(defaults)-found)
	}
	return nil
}
