package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testTool(t *testing.T) *tool {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	require.NoError(t, os.Mkdir(bin, 0o750))
	executable, err := os.Executable()
	require.NoError(t, err)
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	for _, name := range []string{"git", "helm", "mise", dockerCommand, "gh"} {
		script := "#!/bin/sh\nexec " + quote(
			executable,
		) + " -test.run=TestReleaseCommandHelper -- " + name + " \"$@\"\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755))
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LOCO_RELEASE_TEST_ROOT", root)
	t.Setenv("LOCO_RELEASE_TEST_HEAD", strings.Repeat("b", 40))
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	write := func(name string, data []byte) {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, data, 0o644))
	}
	for _, name := range charts {
		write(
			"charts/"+name+"/Chart.yaml",
			encoded(
				object{
					fieldName:      name,
					fieldVersion:   fixtureVersion,
					"dependencies": []object{{fieldName: "gateway-helm", fieldVersion: "1.0.0"}},
				},
			),
		)
	}
	write("charts/loco-control-plane/values.yaml", []byte(`# The API.
api:
  image:
    repository: example.invalid/api
    tag: ""
  releaseVersion: ""
  replicaCount: 2 # Kept.
ui:
  image: {repository: "", tag: ""}
obsProxy:
  image: {repository: "", tag: ""}
`))
	write("charts/loco-worker/values.yaml", []byte(`agent:
  image: {repository: "", tag: ""}
  releaseVersion: ""
controller:
  image: {repository: "", tag: "", pullPolicy: Always}
builds:
  builderImage: {repository: "", tag: "", pullPolicy: Always}
gateway-helm:
  enabled: true
`))
	write(crdVersions, encoded(object{gatewayName: fixtureVersion}))
	for _, upstream := range upstreamCharts {
		write(
			upstream.path,
			encoded(
				object{
					"chart":      strings.TrimSuffix(upstream.name, "-chart"),
					"repository": "https://chart.example.invalid",
					fieldVersion: "v1.0.0",
				},
			),
		)
	}
	write(
		"charts/loco-worker/charts/gateway-helm-1.0.0.tgz",
		mustArchive(t, map[string][]byte{"gateway/crds/crds/gateway.yaml": []byte("kind: CustomResourceDefinition")}),
	)
	write("chart.tgz", mustArchive(t, map[string][]byte{"Chart.yaml": []byte("name: fixture\nversion: 0.1.0")}))
	return &tool{root: root, ctx: context.Background()}
}

func TestReleaseCommandHelper(_ *testing.T) {
	root := os.Getenv("LOCO_RELEASE_TEST_ROOT")
	if root == "" {
		return
	}
	separator := 0
	for index, arg := range os.Args {
		if arg == "--" {
			separator = index
			break
		}
	}
	args := os.Args[separator+1:]
	if checkErr := releaseCommandHelper(root, args); checkErr != nil {
		fmt.Fprintln(os.Stderr, checkErr)
		os.Exit(1)
	}
	os.Exit(0)
}

func releaseCommandHelper(root string, args []string) error {
	log, err := os.OpenFile(filepath.Join(root, "calls.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = log.Write(append(encoded(args), '\n'))
	closeErr := log.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	fixture := commandFixture{root: root, args: args}
	switch args[0] {
	case "git":
		return fixture.git()
	case "helm":
		return fixture.helm()
	case dockerCommand:
		return fixture.docker()
	case "gh":
		return fixture.gh()
	case "mise":
		return nil
	default:
		return fmt.Errorf("unexpected fixture command %s", args[0])
	}
}

type commandFixture struct {
	root string
	args []string
}

func (fixture commandFixture) read(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(fixture.root, name))
}
func (commandFixture) write(name string, data []byte) error {
	return os.WriteFile(name, data, 0o600)
}
func (fixture commandFixture) argument(flag string) string {
	for index, value := range fixture.args {
		if value == flag && index+1 < len(fixture.args) {
			return fixture.args[index+1]
		}
	}
	return ""
}

func (fixture commandFixture) git() error {
	if fixture.args[1] == "rev-parse" {
		fmt.Print(os.Getenv("LOCO_RELEASE_TEST_HEAD"))
	}

	return nil
}

// gh prints the file under gh/ named by an API call's endpoint, and nothing for other calls.
func (fixture commandFixture) gh() error {
	if fixture.args[1] != "api" {
		return nil
	}
	data, err := fixture.read(filepath.Join("gh", fixture.args[len(fixture.args)-1]))
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(data)
	return err
}

func (fixture commandFixture) helm() error {
	name := filepath.Base(fixture.args[2]) + "-" + fixture.argument("--version")
	data, err := fixture.read("chart.tgz")
	if fixture.args[1] == "package" {
		var values []byte
		if values, err = os.ReadFile(filepath.Join(fixture.args[2], "values.yaml")); err == nil {
			data, err = stampedPackage(values)
		}
	}
	if err != nil {
		return err
	}
	return fixture.write(filepath.Join(fixture.argument("--destination"), name+".tgz"), data)
}

// stampedPackage packages values with the current time as its modification time, as helm package does.
func stampedPackage(values []byte) ([]byte, error) {
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	err := tw.WriteHeader(&tar.Header{
		Name: "values.yaml", Mode: 0o644, Size: int64(len(values)), ModTime: time.Now(), Format: tar.FormatPAX,
	})
	if err != nil {
		return nil, err
	}
	if _, err = tw.Write(values); err != nil {
		return nil, err
	}
	if err = errors.Join(tw.Close(), gz.Close()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (fixture commandFixture) docker() error {
	if len(fixture.args) > 2 && fixture.args[1] == "context" {
		fmt.Print("unix:///fixture.sock")
		return nil
	}
	operation := buildOperation
	tag := fixture.argument("-t")
	if tag == "" {
		operation = pushOperation
		tag = fixture.args[len(fixture.args)-1]
	}
	if fixture.args[1] == tagOperation {
		operation = tagOperation
		tag = fixture.args[len(fixture.args)-1]
	}
	name := ""
	for _, candidate := range imageNames {
		if strings.Contains(tag, "-"+candidate+":") {
			name = candidate
			break
		}
	}
	if operation == pushOperation {
		directory := fixture.argument("--config")
		info, err := os.Stat(filepath.Join(directory, "config.json"))
		if err != nil {
			return err
		}
		if info.Mode().Perm() != 0o600 {
			return errors.New("push credential mode is not 0600")
		}
	}
	failure, readErr := fixture.read("failure")
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}
	if string(failure) == operation+"-"+name {
		return fmt.Errorf("requested %s failure", operation)
	}
	if checkErr := fixture.write(filepath.Join(fixture.root, operation+"-"+name), nil); checkErr != nil {
		return checkErr
	}
	if _, checkErr := os.Stat(filepath.Join(fixture.root, "overlap")); checkErr == nil && operation != tagOperation {
		deadline := time.Now().Add(5 * time.Second)
		for {
			matches, checkErr := filepath.Glob(filepath.Join(fixture.root, operation+"-*"))
			if checkErr != nil {
				return checkErr
			}
			if len(matches) == len(imageNames) {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%s operations did not overlap", operation)
			}
			time.Sleep(time.Millisecond)
		}
	}
	return nil
}

func commandCalls(t *testing.T, root string) [][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "calls.jsonl"))
	require.NoError(t, err)
	calls := make([][]string, 0, strings.Count(string(data), "\n"))
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var args []string
		require.NoError(t, json.Unmarshal([]byte(line), &args))
		calls = append(calls, args)
	}
	return calls
}

const (
	fixtureVersion = "0.1.0"
	fixtureBearer  = "Bearer"
	fixtureAddress = "registry.localhost:15000"
)
