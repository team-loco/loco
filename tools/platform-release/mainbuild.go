package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// ciRun is the CI push run of a main commit, as the GitHub API reports it.
type ciRun struct {
	Number  int       `json:"run_number"`
	Created time.Time `json:"created_at"`
	Commit  string    `json:"head_sha"`
}

// publishMain publishes both Loco charts of the main commit that CI run id built, at the run's pre-release version.
func (t *tool) publishMain(id string, r *registry) (map[string]string, error) {
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return nil, fmt.Errorf("--run must be a workflow run ID: %s", id)
	}
	out, err := t.run("gh", "api", "repos/"+r.repository+"/actions/runs/"+id)
	if err != nil {
		return nil, err
	}
	var run ciRun
	if err = json.Unmarshal([]byte(out), &run); err != nil {
		return nil, fmt.Errorf("read CI run %s: %w", id, err)
	}
	released, err := t.releases(r.repository)
	if err != nil {
		return nil, err
	}
	version, err := t.mainVersion(run, released)
	if err != nil {
		return nil, err
	}
	manifest, err := t.publishCharts(version, run.Commit, r)
	if err != nil {
		return nil, err
	}
	result := map[string]string{}
	for _, name := range charts {
		result[name] = strings.Replace(manifest.Artifacts[name], "@", ":"+version+"@", 1)
	}
	return result, nil
}

// releases returns when each published GitHub release of repository was published, by tag.
func (t *tool) releases(repository string) (map[string]time.Time, error) {
	out, err := t.run("gh", "api", "--paginate", "repos/"+repository+"/releases?per_page=100")
	if err != nil {
		return nil, err
	}
	result := map[string]time.Time{}
	// --paginate writes one JSON array per page.
	decoder := json.NewDecoder(strings.NewReader(out))
	for {
		var page []struct {
			Tag       string     `json:"tag_name"`
			Published *time.Time `json:"published_at"`
		}
		if err = decoder.Decode(&page); errors.Is(err, io.EOF) {
			return result, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the releases of %s: %w", repository, err)
		}
		for _, release := range page {
			if release.Published != nil {
				result[release.Tag] = *release.Published
			}
		}
	}
}

// mainVersion returns the version of the charts run publishes: X.Y.Z-main.N after release vX.Y.(Z-1), and
// X.Y.Z-rc.K.main.N after vX.Y.Z-rc.K, where N is the run number. The release is the newest v* tag reachable from
// the run's commit among the releases published before the run was created; a release published later leaves the
// version of every earlier run unchanged.
func (t *tool) mainVersion(run ciRun, released map[string]time.Time) (string, error) {
	if run.Number < 1 || run.Created.IsZero() {
		return "", errors.New("the CI run has no run number or creation time")
	}
	if !shaPattern.MatchString(run.Commit) {
		return "", errors.New("core commit must be a full lowercase Git SHA")
	}
	out, err := t.run("git", "tag", "--merged", run.Commit, "--list", "v*")
	if err != nil {
		return "", err
	}
	newest := ""
	for tag := range strings.FieldsSeq(out) {
		published, ok := released[tag]
		if !ok || !published.Before(run.Created) {
			continue
		}
		if err = validateVersion(strings.TrimPrefix(tag, "v")); err != nil {
			return "", fmt.Errorf("tag %s: %w", tag, err)
		}
		if newest == "" || semver.Compare(tag, newest) > 0 {
			newest = tag
		}
	}
	build := "main." + strconv.Itoa(run.Number)
	if semver.Prerelease(newest) != "" {
		return strings.TrimPrefix(newest, "v") + "." + build, nil
	}
	major, minor, patch := 0, 0, 0
	if newest != "" {
		if _, err = fmt.Sscanf(newest, "v%d.%d.%d", &major, &minor, &patch); err != nil {
			return "", fmt.Errorf("tag %s: %w", newest, err)
		}
	}
	return fmt.Sprintf("%d.%d.%d-%s", major, minor, patch+1, build), nil
}
