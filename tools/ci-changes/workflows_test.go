package main

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

const (
	workflowsDir = "../../.github/workflows"
	gateJob      = "gate"
)

type ciJob struct {
	Name    string            `yaml:"name"`
	Uses    string            `yaml:"uses"`
	If      string            `yaml:"if"`
	Needs   []string          `yaml:"needs"`
	Outputs map[string]string `yaml:"outputs"`
}

func readYAML(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(data, into), path)
}

func ciJobs(t *testing.T) map[string]ciJob {
	t.Helper()
	var ci struct {
		Jobs map[string]ciJob `yaml:"jobs"`
	}
	readYAML(t, filepath.Join(workflowsDir, ciWorkflowFile), &ci)
	return ci.Jobs
}

// calledWorkflows maps each ci.yml job that calls a workflow in this
// repository to that workflow's file name.
func calledWorkflows(jobs map[string]ciJob) map[string]string {
	called := map[string]string{}
	for id, job := range jobs {
		if file, ok := strings.CutPrefix(job.Uses, "./.github/workflows/"); ok {
			called[id] = file
		}
	}
	return called
}

// TestEveryCalledWorkflowHasAFilter covers the checks the gate waits for, not
// the jobs after it.
func TestEveryCalledWorkflowHasAFilter(t *testing.T) {
	filters, err := loadFilters("../../.github/ci-paths.yml")
	require.NoError(t, err)
	jobs := ciJobs(t)
	called := calledWorkflows(jobs)
	maps.DeleteFunc(called, func(id, _ string) bool { return !slices.Contains(jobs[gateJob].Needs, id) })

	assert.ElementsMatch(t, slices.Collect(maps.Keys(filters)), slices.Collect(maps.Keys(called)))
	for id, file := range called {
		assert.Equal(t, id+".yml", file, "job %s calls the workflow its filter is named after", id)
		assert.Equal(t, "needs.changes.outputs."+id+" == 'true'", jobs[id].If, "job %s", id)
		assert.Equal(t, "${{ steps.select.outputs."+id+" }}", jobs["changes"].Outputs[id], "changes job output %s", id)
	}
}

func TestGateNeedsEveryJob(t *testing.T) {
	jobs := ciJobs(t)
	gate := jobs[gateJob]
	require.Equal(t, "CI Gate", gate.Name, "branch protection requires the check by this name")
	assert.Equal(t, "always()", gate.If)
	var before []string
	for id, job := range jobs {
		if !slices.Contains(job.Needs, gateJob) {
			before = append(before, id)
		}
	}
	assert.ElementsMatch(t, before, append(gate.Needs, gateJob), "every job but those after the gate")
}

// TestCICallsEveryReusableWorkflow keeps a reusable workflow from running
// outside ci.yml.
func TestCICallsEveryReusableWorkflow(t *testing.T) {
	entries, err := os.ReadDir(workflowsDir)
	require.NoError(t, err)
	called := calledWorkflows(ciJobs(t))
	var reusable []string
	for _, entry := range entries {
		var workflow struct {
			On map[string]any `yaml:"on"`
		}
		readYAML(t, filepath.Join(workflowsDir, entry.Name()), &workflow)
		if entry.Name() == ciWorkflowFile {
			continue
		}
		assert.NotContains(t, workflow.On, "pull_request",
			"%s: only ci.yml runs for pull requests, so the gate covers every check", entry.Name())
		_, isReusable := workflow.On["workflow_call"]
		if !isReusable {
			continue
		}
		reusable = append(reusable, entry.Name())
		assert.NotContains(t, workflow.On, "push", "%s: ci.yml runs it on push", entry.Name())
	}
	assert.ElementsMatch(t, reusable, slices.Collect(maps.Values(called)))
}

func TestGitOpsChangesRunDeliveryValidation(t *testing.T) {
	t.Parallel()
	workflows, _ := repository(t)
	for _, event := range []string{"pull_request", "push"} {
		for _, path := range []string{"examples/gitops/clusters/control-plane/loco.yaml", "tools/gitops-check/main.go"} {
			assert.True(t, selectOwn(workflows, event, []string{path})["platform-release"], "%s %s", event, path)
		}
	}
}

func TestUIImageChangesRunTheControlPlaneE2E(t *testing.T) {
	t.Parallel()
	workflows, _ := repository(t)
	for _, event := range []string{"pull_request", "push"} {
		for _, path := range []string{"web/Dockerfile", "web/Dockerfile.dockerignore", "web/sws.toml", "docs/build.ts"} {
			assert.True(t, selectOwn(workflows, event, []string{path})["charts"], "%s %s", event, path)
		}
	}
}

func TestDuplicatePRRun(t *testing.T) {
	const (
		created     = "2026-11-17T19:02:01Z"
		head        = "head"
		mergeCommit = "merge"
		mergeRef    = "refs/pull/7/merge"
		repository  = "org/repo"
		success     = "success"
	)
	for _, tc := range []struct {
		name, result, merge, ref, repo, head, created string
		attempt                                       int
		want                                          string
	}{
		{"same merge", success, mergeCommit, mergeRef, repository, head, created, 1, "11"},
		{"different base", success, "old", mergeRef, repository, head, created, 1, ""},
		{"different PR", success, mergeCommit, "refs/pull/8/merge", repository, head, created, 1, ""},
		{"fork", success, mergeCommit, mergeRef, "fork/repo", head, created, 1, ""},
		{"failed", "failure", mergeCommit, mergeRef, repository, head, created, 1, ""},
		{"rerun", success, mergeCommit, mergeRef, repository, head, created, 2, ""},
		{"older", success, mergeCommit, mergeRef, repository, head, "2026-11-17T18:55:01Z", 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := []map[string]any{
				{"id": 12, "head_sha": head, "created_at": created},
				{
					"id":              11,
					"head_sha":        tc.head,
					"created_at":      tc.created,
					"conclusion":      tc.result,
					"run_attempt":     tc.attempt,
					"head_repository": map[string]string{"full_name": tc.repo},
					"referenced_workflows": []map[string]string{
						{"ref": tc.ref, "path": "org/repo/.github/workflows/web.yml@" + tc.merge, "sha": tc.merge},
					},
				},
			}
			data, err := json.Marshal(map[string]any{"workflow_runs": runs})
			require.NoError(t, err)
			cmd := exec.CommandContext(t.Context(), "jq", "-r", "--argjson", "current", "12", "--argjson", "pr", "7",
				"--arg", "repo", repository, "--arg", "merge", mergeCommit, "-f", "../../.github/ci-duplicate.jq")
			cmd.Stdin = strings.NewReader(string(data))
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
			assert.Equal(t, tc.want, strings.TrimSpace(string(out)))
		})
	}
}

func TestPRBaseAfterRestack(t *testing.T) {
	t.Parallel()
	var action struct {
		Runs struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"runs"`
	}
	readYAML(t, "../../.github/actions/pr-base/action.yml", &action)
	require.Len(t, action.Runs.Steps, 1)

	remote := newRepo(t)
	root := remote.git("rev-parse", "HEAD")
	remote.git("checkout", "-q", "-b", "stack/topic")
	remote.write("api/base.go", "old base")
	remote.git("reset", "--hard", root)
	base := remote.write("api/base.go", "restacked base")
	remote.git("checkout", "-q", "-b", "feature")
	head := remote.write("api/feature.go", "PR change")
	remote.git("checkout", "stack/topic")
	remote.write("api/base-only.go", "base advanced after the PR head")
	remote.git("reflog", "expire", "--expire=now", "--all")
	remote.git("gc", "--prune=now")

	checkout := filepath.Join(t.TempDir(), "checkout")
	remote.git("clone", "--no-local", remote.dir, checkout)

	output := filepath.Join(t.TempDir(), "output")
	cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", action.Runs.Steps[0].Run)
	cmd.Dir = checkout
	cmd.Env = append(os.Environ(), "BASE_REF=stack/topic", "HEAD_SHA="+head, "GITHUB_OUTPUT="+output)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	data, err := os.ReadFile(output)
	require.NoError(t, err)
	require.Equal(t, "sha="+base+"\n", string(data))

	files, err := changedFiles(t.Context(), checkout, pullRequestEvent, "origin/stack/topic", head)
	require.NoError(t, err)
	assert.Equal(t, []string{"api/feature.go"}, files)
}
