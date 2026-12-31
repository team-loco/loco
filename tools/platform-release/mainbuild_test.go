package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"

	"github.com/team-loco/loco/internal/platformrelease"
)

// tagRepository commits root, then one commit per tag in order on one line, then a side commit off root tagged side.
// It returns the commits by tag, root under "root".
func tagRepository(t *testing.T, tags []string, side string) (string, map[string]string) {
	t.Helper()
	directory := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		command := exec.CommandContext(t.Context(), "git", append([]string{
			"-c", "user.name=test", "-c", "user.email=test@example.invalid",
			"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null",
		}, args...)...)
		command.Dir = directory
		command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := command.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	commit := func(message string) string {
		git("commit", "-q", "--allow-empty", "-m", message)
		return git("rev-parse", "HEAD")
	}
	commits := map[string]string{"root": commit("root")}
	for _, tag := range tags {
		commits[tag] = commit(tag)
		git("tag", tag)
	}
	git("checkout", "-q", "-b", "side", commits["root"])
	commits[side] = commit(side)
	git("tag", side)
	return directory, commits
}

const (
	firstRelease  = "v0.13.0"
	secondRelease = "v0.13.1"
	candidate     = "v0.14.0-rc.1"
	laterRelease  = "v0.15.0"
)

func TestMainVersionFollowsTheNewestReleaseOfItsHistoryBeforeTheRun(t *testing.T) {
	t.Parallel()
	directory, commits := tagRepository(t, []string{firstRelease, secondRelease, candidate, laterRelease}, "v0.20.0")
	tool := &tool{root: directory, ctx: context.Background()}
	created := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	before, after := created.Add(-time.Minute), created.Add(time.Minute)
	released := map[string]time.Time{
		firstRelease: before, secondRelease: before, candidate: before, laterRelease: after, "v0.20.0": before,
	}
	for _, test := range []struct {
		name, commit, want string
		released           map[string]time.Time
	}{
		{"no tag", commits["root"], "0.0.1-main.7", released},
		{"tags reachable, newer tag on another line", commits[secondRelease], "0.13.2-main.7", released},
		{"tag on the commit", commits[firstRelease], "0.13.1-main.7", released},
		{"tag published after the run", commits[laterRelease], "0.14.0-rc.1.main.7", released},
		{"prerelease tag reachable", commits[candidate], "0.14.0-rc.1.main.7", released},
		{"tag without a release", commits[secondRelease], "0.13.1-main.7", map[string]time.Time{firstRelease: before}},
	} {
		t.Run(test.name, func(t *testing.T) {
			version, err := tool.mainVersion(ciRun{Number: 7, Created: created, Commit: test.commit}, test.released)
			require.NoError(t, err)
			require.Equal(t, test.want, version)
		})
	}
}

func TestMainVersionsSortBetweenTheReleasesAroundThem(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{
		{"v0.13.1", "v0.13.2-main.7", "v0.13.2-main.12", "v0.13.2"},
		{"v0.13.1", "v0.13.2-main.12", "v0.14.0"},
		{"v0.14.0-rc.1", "v0.14.0-rc.1.main.7", "v0.14.0-rc.1.main.12", "v0.14.0-rc.2", "v0.14.0"},
		{"v0.13.2-main.99", "v0.14.0-rc.1.main.7"},
	} {
		for index := 1; index < len(order); index++ {
			require.Negative(t, semver.Compare(order[index-1], order[index]), "%s < %s", order[index-1], order[index])
		}
	}
}

func TestMainVersionRefusesAnInvalidReleaseTag(t *testing.T) {
	t.Parallel()
	directory, commits := tagRepository(t, []string{"v1.2.3-beta.1"}, "v0.0.0")
	tool := &tool{root: directory, ctx: context.Background()}
	created := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	_, err := tool.mainVersion(
		ciRun{Number: 7, Created: created, Commit: commits["v1.2.3-beta.1"]},
		map[string]time.Time{"v1.2.3-beta.1": created.Add(-time.Minute)},
	)
	require.ErrorContains(t, err, "tag v1.2.3-beta.1")
}

const mainRun = "42"

// mainFixture is a release fixture whose CI run mainRun built the checked-out commit, with no release published.
func mainFixture(t *testing.T) (*tool, *registryFixture) {
	t.Helper()
	tool, fixture := localFixture(t)
	api := filepath.Join(tool.root, "gh", "repos", fixture.registry.repository)
	require.NoError(t, os.MkdirAll(filepath.Join(api, "actions", "runs"), 0o750))
	run := `{"run_number": 7, "created_at": "2026-12-30T12:00:00Z", "head_sha": "` + strings.Repeat("b", 40) + `"}`
	require.NoError(t, os.WriteFile(filepath.Join(api, "actions", "runs", mainRun), []byte(run), 0o600))
	releases := `[{"tag_name": "v0.13.1", "published_at": "2026-12-30T12:01:00Z"}]` + "\n[]\n"
	require.NoError(t, os.WriteFile(filepath.Join(api, "releases?per_page=100"), []byte(releases), 0o600))
	_, err := tool.publishArtifacts(strings.Repeat("b", 40), fixture.registry)
	require.NoError(t, err)
	return tool, fixture
}

func TestMainChartsPublishAtTheRunVersionAndRepeat(t *testing.T) {
	tool, fixture := mainFixture(t)
	const version = "0.0.1-main.7"
	published, err := tool.publishMain(mainRun, fixture.registry)
	require.NoError(t, err)

	verified := 0
	for _, args := range commandCalls(t, tool.root) {
		if args[0] == "gh" && args[1] == "attestation" {
			verified++
		}
	}
	require.Equal(t, len(imageNames), verified)
	for _, name := range charts {
		repository := repositories(fixture.registry.repository)[name]
		body, ok := fixture.manifests[repository+"@"+version]
		require.True(t, ok, name)
		require.Equal(t, fixture.registry.host+"/"+repository+":"+version+"@"+digest(body), published[name])
	}
	require.Contains(t, chartValues(t, fixture, platformrelease.ControlPlane, version), "releaseVersion: "+version)
	require.Contains(t, chartValues(t, fixture, platformrelease.Worker, version), "releaseVersion: "+version)

	writes := fixture.writes
	again, err := tool.publishMain(mainRun, fixture.registry)
	require.NoError(t, err)
	require.Equal(t, published, again)
	require.Equal(t, writes, fixture.writes)
}

func TestMainChartsRefuseACommitWithAMissingImage(t *testing.T) {
	tool, fixture := mainFixture(t)
	delete(fixture.manifests, fixture.registry.repository+"-"+imageAPI+"@sha-"+strings.Repeat("b", 40))
	writes := fixture.writes

	_, err := tool.publishMain(mainRun, fixture.registry)
	require.ErrorContains(t, err, "platform-api/manifests/sha-"+strings.Repeat("b", 40))
	require.Equal(t, writes, fixture.writes)
}
