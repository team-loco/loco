package main

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	yamlIndent = 2

	imageAgent          = "agent"
	imageAPI            = "api"
	imageController     = "controller"
	imageBuilder        = "builder"
	imageObsProxy       = "obs-proxy"
	imageUI             = "ui"
	fieldEnabled        = "enabled"
	fieldImage          = "image"
	fieldReleaseVersion = "releaseVersion"
)

type object = map[string]any

// releaseManifest is release.json, a release's assets by digest.
type releaseManifest struct {
	Version    string            `json:"version"`
	CoreCommit string            `json:"coreCommit"`
	Artifacts  map[string]string `json:"artifacts"`
	Images     map[string]string `json:"images"`
}

// charts are the charts a release publishes at its own version.
var charts = []string{platformrelease.Worker, platformrelease.ControlPlane}

var dockerfiles = map[string]string{
	imageAgent:      "agent/Dockerfile",
	imageController: "controller/Dockerfile",
	imageBuilder:    "builder/Dockerfile",
	imageObsProxy:   "observability-proxy/Dockerfile",
	imageAPI:        "api/Dockerfile",
	imageUI:         "web/Dockerfile",
}

// imageNames are the components a release publishes a container image for.
var imageNames = slices.Sorted(maps.Keys(dockerfiles))

// packagedCharts packages both Loco charts for the release in manifest.
func (t *tool) packagedCharts(manifest releaseManifest) ([]artifact, error) {
	directory, err := os.MkdirTemp("", "loco-release-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	packaged := make([]artifact, 0, len(charts))
	for _, name := range charts {
		chart, packageErr := t.packagedChart(directory, name, manifest)
		if packageErr != nil {
			return nil, packageErr
		}
		packaged = append(packaged, chart)
	}
	return packaged, nil
}

// packagedChart packages a Loco chart at the release's version, with the release's values as its defaults.
func (t *tool) packagedChart(directory, name string, manifest releaseManifest) (artifact, error) {
	if err := validateImages(manifest.Images); err != nil {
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
	values, err = withDefaults(values, chartDefaults(name, manifest))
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
	// helm package stamps each file with its modification time; the same content must give the same digest.
	files, err := archiveFiles(data)
	if err != nil {
		return artifact{}, err
	}
	if data, err = archive(files); err != nil {
		return artifact{}, err
	}
	config, err := t.value("charts/"+name+"/Chart.yaml", "")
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

// validateImages requires a digest-pinned reference for every image.
func validateImages(images map[string]string) error {
	for _, name := range imageNames {
		reference, ok := images[name]
		if !ok {
			return fmt.Errorf("missing image %s", name)
		}
		if _, pinned, _ := strings.Cut(reference, "@"); !digestPattern.MatchString(pinned) {
			return errors.New("image reference must contain a sha256 digest")
		}
	}
	return nil
}

// chartDefaults returns the defaults a release sets on a Loco chart. The images have passed validateImages.
func chartDefaults(name string, manifest releaseManifest) object {
	image := func(component string) object {
		repository, pinned, _ := strings.Cut(manifest.Images[component], "@")
		return object{"repository": repository, "tag": "sha-" + manifest.CoreCommit + "@" + pinned}
	}
	if name == platformrelease.Worker {
		return object{
			imageAgent:      object{fieldImage: image(imageAgent), fieldReleaseVersion: manifest.Version},
			imageController: object{fieldImage: image(imageController)},
			"builds":        object{"builderImage": image(imageBuilder)},
			"gateway-helm":  object{fieldEnabled: false},
		}
	}
	return object{
		imageAPI:   object{fieldImage: image(imageAPI), fieldReleaseVersion: manifest.Version},
		imageUI:    object{fieldImage: image(imageUI)},
		"obsProxy": object{fieldImage: image(imageObsProxy)},
	}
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
