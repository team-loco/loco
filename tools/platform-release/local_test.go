package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/team-loco/loco/internal/platformrelease"
)

func localFixture(t *testing.T) (*tool, *registryFixture) {
	t.Helper()
	tool := testTool(t)
	fixture := testRegistry(t)
	fixture.registry.username = testUsername
	fixture.registry.password = testPassword
	data := encoded(
		object{
			"schemaVersion": 2,
			"manifests": []object{
				{indexPlatform: object{"os": linuxOS, indexArchitecture: archAMD64}},
				{indexPlatform: object{"os": linuxOS, indexArchitecture: archARM64}},
			},
		},
	)
	for _, name := range platformrelease.Images {
		repository := fixture.registry.repository + "-" + name
		fixture.manifests[repository+"@0.0.0-local.g"+strings.Repeat("b", 12)] = data
		fixture.manifests[repository+"@sha-"+strings.Repeat("b", 40)] = data
		fixture.manifests[repository+"@"+digest(data)] = data
	}
	return tool, fixture
}

func TestLocalReleaseOverlapsBuildsAndPushes(t *testing.T) {
	tool, fixture := localFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(tool.root, "overlap"), nil, 0o644))
	manifest, err := tool.localRelease(fixture.registry, localOptions{address: fixtureAddress})
	require.NoError(t, err)
	require.Len(t, manifest.Images, len(platformrelease.Images))
	require.Len(t, manifest.Artifacts, 8)
	require.Contains(t, manifest.Bundle, "@sha256:")
	builds, pushes := 0, 0
	config := ""
	for _, args := range commandCalls(t, tool.root) {
		if args[0] != dockerCommand {
			continue
		}
		if args[1] == buildOperation {
			builds++
		}
		for index, arg := range args {
			if arg == pushOperation {
				pushes++
			}
			if arg == "--config" {
				config = args[index+1]
			}
		}
	}
	require.Equal(t, len(platformrelease.Images), builds)
	require.Equal(t, len(platformrelease.Images), pushes)
	_, err = os.Stat(config)
	require.True(t, os.IsNotExist(err))
	for _, reference := range manifest.Images {
		require.True(t, strings.HasPrefix(reference, "registry.localhost:15000/example/platform-"))
	}
}

func TestLocalReleaseKeepsUnchangedMirroredChartDigestsAcrossCommits(t *testing.T) {
	tool, fixture := localFixture(t)
	options := localOptions{address: fixtureAddress, prebuilt: "prebuilt-*:test"}
	first, err := tool.localRelease(fixture.registry, options)
	require.NoError(t, err)

	t.Setenv("LOCO_RELEASE_TEST_HEAD", strings.Repeat("c", 40))
	for _, name := range platformrelease.Images {
		repository := fixture.registry.repository + "-" + name
		fixture.manifests[repository+"@0.0.0-local.g"+strings.Repeat("c", 12)] =
			fixture.manifests[repository+"@0.0.0-local.g"+strings.Repeat("b", 12)]
	}
	second, err := tool.localRelease(fixture.registry, options)
	require.NoError(t, err)
	require.NotEqual(t, first.Bundle, second.Bundle)
	for _, chart := range []string{"cert-manager-chart", cloudNativePGChart, "gateway-chart"} {
		require.Equal(t, first.Artifacts[chart], second.Artifacts[chart], chart)
	}
}

func TestLocalReleaseUsesPrebuiltImages(t *testing.T) {
	tool, fixture := localFixture(t)
	_, err := tool.localRelease(
		fixture.registry,
		localOptions{address: fixtureAddress, prebuilt: "prebuilt-*:test"},
	)
	require.NoError(t, err)
	tags := 0
	for _, args := range commandCalls(t, tool.root) {
		if args[0] == dockerCommand {
			require.NotEqual(t, buildOperation, args[1])
			if args[1] == tagOperation {
				tags++
				require.True(t, strings.HasPrefix(args[2], "prebuilt-"))
			}
		}
	}
	require.Equal(t, len(platformrelease.Images), tags)
}

func TestLocalReleaseCacheBuildsOnlyChangedInputs(t *testing.T) {
	tool, fixture := localFixture(t)
	cache := filepath.Join(tool.root, "cache", "images.json")
	options := localOptions{address: fixtureAddress, cache: cache}
	_, err := tool.localRelease(fixture.registry, options)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(tool.root, "agent"), 0o750))
	ignore := filepath.Join(tool.root, dockerfiles[imageAgent]+".dockerignore")
	require.NoError(t, os.WriteFile(ignore, []byte("*\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(tool.root, "calls.jsonl"), nil, 0o644))
	_, err = tool.localRelease(fixture.registry, options)
	require.NoError(t, err)
	builds := [][]string{}
	for _, args := range commandCalls(t, tool.root) {
		if args[0] == dockerCommand && args[1] == buildOperation {
			builds = append(builds, args)
		}
	}
	require.Len(t, builds, 1)
	require.Contains(t, builds[0], dockerfiles[imageAgent])
}

func TestLocalReleaseFailurePreservesBundleAndCache(t *testing.T) {
	for _, operation := range []string{buildOperation, pushOperation} {
		t.Run(operation, func(t *testing.T) {
			tool, fixture := localFixture(t)
			cache := filepath.Join(tool.root, "images.json")
			require.NoError(t, os.WriteFile(cache, []byte("{}"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(tool.root, "failure"), []byte(operation+"-api"), 0o644))
			_, err := tool.localRelease(
				fixture.registry,
				localOptions{address: fixtureAddress, cache: cache},
			)
			require.ErrorContains(t, err, imageAPI)
			data, err := os.ReadFile(cache)
			require.NoError(t, err)
			require.Equal(t, "{}", string(data))
			_, exists := fixture.manifests[fixture.registry.repository+"/platform@0.0.0-local.g"+strings.Repeat("b", 12)]
			require.False(t, exists)
		})
	}
}

func TestReleasePublishesCompleteCharts(t *testing.T) {
	tool, fixture := localFixture(t)
	const release = "0.13.0"
	commit := strings.Repeat("b", 40)
	_, err := tool.publishArtifacts(commit, fixture.registry)
	require.NoError(t, err)
	manifest, err := tool.publishBundle(release, commit, fixture.registry)
	require.NoError(t, err)

	verified := 0
	for _, args := range commandCalls(t, tool.root) {
		if args[0] == "gh" {
			verified++
			require.Contains(t, args, "--deny-self-hosted-runners")
			require.Contains(t, args, "refs/heads/main")
			require.Contains(t, args, commit)
		}
	}
	require.Equal(t, len(platformrelease.Images), verified)

	for _, name := range charts {
		repository := repositories(fixture.registry.repository)[name]
		body, ok := fixture.manifests[repository+"@"+release]
		require.True(t, ok, name)
		require.Equal(t, fixture.registry.host+"/"+repository+"@"+digest(body), manifest.Artifacts[name])
	}
	repository := repositories(fixture.registry.repository)[platformrelease.ControlPlane]
	var published struct {
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal(fixture.manifests[repository+"@"+release], &published))
	var metadata object
	require.NoError(t, json.Unmarshal(fixture.blobs[published.Config.Digest], &metadata))
	require.Equal(t, release, metadata[fieldVersion])
	require.Equal(t, release, metadata["appVersion"])
	image := func(component string) string {
		repository, pinned, _ := strings.Cut(manifest.Images[component], "@")
		return "    repository: " + repository + "\n    tag: sha-" + commit + "@" + pinned + "\n"
	}
	values := chartValues(t, fixture, platformrelease.ControlPlane, release)
	require.Contains(t, values, "# The API.\napi:\n  image:\n"+image(imageAPI)+
		"  releaseVersion: "+release+"\n  replicaCount: 2 # Kept.\n")

	worker := chartValues(t, fixture, platformrelease.Worker, release)
	for _, component := range []string{imageAgent, imageController, "builder"} {
		repository, pinned, _ := strings.Cut(manifest.Images[component], "@")
		require.Contains(t, worker, "repository: '"+repository+"', tag: 'sha-"+commit+"@"+pinned, component)
	}
	require.Contains(t, worker, "gateway-helm:\n  enabled: false\n")

	_, err = tool.publishBundle(release, commit, fixture.registry)
	require.ErrorContains(t, err, "immutable release already exists")
}

func chartValues(t *testing.T, fixture *registryFixture, chart, version string) string {
	t.Helper()
	var published struct {
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	body := fixture.manifests[repositories(fixture.registry.repository)[chart]+"@"+version]
	require.NoError(t, json.Unmarshal(body, &published))
	require.Len(t, published.Layers, 1)
	files, err := archiveFiles(fixture.blobs[published.Layers[0].Digest])
	require.NoError(t, err)
	return string(files["values.yaml"])
}

func TestReleaseRetryAcceptsOnlyTheChartsItPublished(t *testing.T) {
	tool, fixture := localFixture(t)
	const release = "0.13.0"
	commit := strings.Repeat("b", 40)
	_, err := tool.publishArtifacts(commit, fixture.registry)
	require.NoError(t, err)
	manifest, err := tool.publishBundle(release, commit, fixture.registry)
	require.NoError(t, err)
	bundle := repositories(fixture.registry.repository)[platformName] + "@" + release
	delete(fixture.manifests, bundle)

	retried, err := tool.publishBundle(release, commit, fixture.registry)
	require.NoError(t, err)
	require.Equal(t, manifest, retried)

	delete(fixture.manifests, bundle)
	values := filepath.Join(tool.root, "charts", platformrelease.Worker, "values.yaml")
	data, err := os.ReadFile(values)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(values, append(data, "added: true\n"...), 0o600))
	_, err = tool.publishBundle(release, commit, fixture.registry)
	require.ErrorContains(t, err, "already published with different content")
}

func TestChartWithoutAReleaseValueIsRefused(t *testing.T) {
	t.Parallel()
	defaults := object{"api": object{"image": object{"repository": "a", "tag": "b"}}}
	_, err := withDefaults([]byte("api: {image: {tag: \"\"}}\n"), defaults)
	require.ErrorContains(t, err, "api: image: the file lacks 1 of the keys a release sets")
}

func TestVersionChecksRejectStaleCRDs(t *testing.T) {
	tool := testTool(t)
	stale, err := tool.unbumped("origin/main")
	require.NoError(t, err)
	require.Empty(t, stale)
	base := filepath.Join(tool.root, "base", crdSources[0].path)
	baseVersions := filepath.Join(tool.root, "base", crdVersions)
	require.NoError(t, os.MkdirAll(filepath.Dir(baseVersions), 0o750))
	previousVersions, err := os.ReadFile(filepath.Join(tool.root, crdVersions))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(baseVersions, previousVersions, 0o600))
	require.NoError(t, os.MkdirAll(filepath.Dir(base), 0o750))
	require.NoError(
		t,
		os.WriteFile(
			base,
			encoded(object{fieldKind: "CustomResourceDefinition", fieldMetadata: object{fieldName: "old"}}),
			0o644,
		),
	)
	stale, err = tool.unbumped("origin/main")
	require.NoError(t, err)
	require.Equal(t, []string{"loco-placements-crd"}, stale)
	require.NoError(
		t,
		os.WriteFile(
			filepath.Join(tool.root, crdVersions),
			encoded(object{placementsName: "0.1.1", buildsName: fixtureVersion, gatewayName: fixtureVersion}),
			0o644,
		),
	)
	stale, err = tool.unbumped("origin/main")
	require.NoError(t, err)
	require.Empty(t, stale)
}

func TestInvalidReleaseInputsPublishNothing(t *testing.T) {
	t.Parallel()
	fixture := testRegistry(t)
	tool := &tool{ctx: context.Background()}
	_, err := tool.publishBundle("0.7.0-rc.1", strings.Repeat("b", 40), fixture.registry)
	require.ErrorContains(t, err, "stable")
	require.Equal(t, 0, fixture.writes)
}

func TestProtectedCRDHasIndependentOwnership(t *testing.T) {
	tool := testTool(t)
	require.NoError(
		t,
		os.WriteFile(filepath.Join(tool.root, crdSources[0].path), []byte(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: placements.infra.loco.io
  annotations:
    existing: retained
spec:
  group: infra.loco.io
`), 0o600),
	)
	data, err := tool.protectedCRD(crdSources[0].path)
	require.NoError(t, err)
	files, err := archiveFiles(data)
	require.NoError(t, err)
	var crd object
	require.NoError(t, json.Unmarshal(files["crd.yaml"], &crd))
	annotations := fields(crd, fieldMetadata, "annotations")
	require.Equal(t, "disabled", annotations["kustomize.toolkit.fluxcd.io/prune"])
	require.Equal(t, "retained", annotations["existing"])
}
