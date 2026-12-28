package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/team-loco/loco/internal/platformrelease"
)

func (t *tool) publishArtifacts(commit string, r *registry) (map[string]string, error) {
	if checkErr := t.validateCommit(commit); checkErr != nil {
		return nil, checkErr
	}
	directory, err := os.MkdirTemp("", "loco-release-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	artifacts, err := t.packagedArtifacts(directory, commit)
	if err != nil {
		return nil, err
	}
	names := repositories(r.repository)
	result := map[string]string{}
	for _, artifact := range artifacts {
		ref, err := t.ensurePublic(r, names[artifact.name], artifact)
		if err != nil {
			return nil, err
		}
		result[artifact.name] = r.host + "/" + names[artifact.name] + ":" + artifact.version + "@" + ref
	}
	return result, nil
}

// ensurePublic publishes item, or accepts the same content published before, and requires anonymous pulls.
func (t *tool) ensurePublic(r *registry, repository string, item artifact) (string, error) {
	published, err := r.ensure(t.ctx, repository, item.version, item.data, item.config, item.mediaType)
	if err != nil {
		return "", err
	}
	found, err := r.public().manifest(t.ctx, repository, published, false)
	if err != nil {
		return "", err
	}
	if found != published {
		return "", fmt.Errorf("artifact must permit anonymous pulls: %s", item.name)
	}
	return published, nil
}

// checkPublished fails when a mirrored chart or the Gateway CRD bundle differs from the same version in the registry.
func (t *tool) checkPublished(r *registry) error {
	directory, err := os.MkdirTemp("", "loco-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	artifacts, err := t.packagedArtifacts(directory, "")
	if err != nil {
		return err
	}
	names := repositories(r.repository)
	for _, artifact := range artifacts {
		if _, err = r.verify(t.ctx, names[artifact.name], artifact.version, artifact.data); err != nil {
			return err
		}
	}
	return nil
}

// published returns the Gateway CRD bundle, mirrored charts and images CI published for commit.
func (t *tool) published(commit string, r *registry) (releaseManifest, error) {
	manifest := releaseManifest{CoreCommit: commit, Artifacts: map[string]string{}, Images: map[string]string{}}
	names := repositories(r.repository)
	public := r.public()
	versions, err := t.versions()
	if err != nil {
		return manifest, err
	}
	for name, pinned := range versions {
		digest, err := public.manifest(t.ctx, names[name], pinned, true)
		if err != nil {
			return manifest, err
		}
		if digest == "" {
			return manifest, fmt.Errorf("%s %s is not published", name, pinned)
		}
		manifest.Artifacts[name] = r.host + "/" + names[name] + "@" + digest
	}
	for _, name := range platformrelease.Images {
		repository := r.repository + "-" + name
		digest, err := r.manifest(t.ctx, repository, "sha-"+commit, false)
		if err != nil {
			return manifest, err
		}
		if checkErr := r.requireImagePlatforms(t.ctx, repository, digest); checkErr != nil {
			return manifest, checkErr
		}
		reference := r.host + "/" + repository + "@" + digest
		manifest.Images[name] = reference
		if _, checkErr := t.run(
			"gh",
			"attestation",
			"verify",
			"oci://"+reference,
			"--repo",
			r.repository,
			"--signer-workflow",
			r.repository+"/.github/workflows/build-push.yml",
			"--source-ref",
			"refs/heads/main",
			"--source-digest",
			commit,
			"--deny-self-hosted-runners",
		); checkErr != nil {
			return manifest, checkErr
		}
		found, err := public.manifest(t.ctx, repository, digest, false)
		if err != nil {
			return manifest, err
		}
		if found != digest {
			return manifest, errors.New("platform images must permit anonymous pulls")
		}
	}
	return manifest, nil
}

func (t *tool) publishBundle(version, commit string, r *registry) (releaseManifest, error) {
	if checkErr := validateVersion(version); checkErr != nil {
		return releaseManifest{}, checkErr
	}
	if strings.Contains(version, "-") {
		return releaseManifest{}, errors.New("platform bundles require a stable X.Y.Z release")
	}
	if checkErr := t.validateCommit(commit); checkErr != nil {
		return releaseManifest{}, checkErr
	}
	repository := repositories(r.repository)[platformName]
	if checkErr := r.assertAbsent(t.ctx, repository, version); checkErr != nil {
		return releaseManifest{}, checkErr
	}
	manifest, err := t.published(commit, r)
	if err != nil {
		return manifest, err
	}
	manifest.Version = version
	if _, err = t.run("mise", "run", "helm:deps"); err != nil {
		return manifest, err
	}
	packaged, err := t.packagedCharts(manifest)
	if err != nil {
		return manifest, err
	}
	names := repositories(r.repository)
	for _, chart := range packaged {
		published, publishErr := t.ensurePublic(r, names[chart.name], chart)
		if publishErr != nil {
			return manifest, publishErr
		}
		manifest.Artifacts[chart.name] = r.host + "/" + names[chart.name] + "@" + published
	}
	files, err := t.bundle(manifest)
	if err != nil {
		return manifest, err
	}
	data, err := archive(files)
	if err != nil {
		return manifest, err
	}
	digest, err := r.publish(
		t.ctx,
		repository,
		version,
		artifact{
			version: version, data: data,
			config: object{fieldVersion: version, fieldCoreCommit: commit}, mediaType: layerType,
		},
		false,
	)
	if err != nil {
		return manifest, err
	}
	found, err := r.public().manifest(t.ctx, repository, digest, false)
	if err != nil {
		return manifest, err
	}
	if found != digest {
		return manifest, errors.New("published platform bundle must permit anonymous pulls")
	}
	fmt.Fprintf(os.Stderr, "published %s/%s:%s@%s\n", r.host, repository, version, digest)
	return manifest, nil
}
