package service

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

func TestBuildInventoryAfterCreatePreventsResend(t *testing.T) {
	f := newBuildFixture(t)
	id := f.queued(t)
	sent := &sentMessages{}
	session := newSyncSession(f.tokenModeServer(f.queries), f.clusterID, sent.send)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatal(err)
	}
	starts := startedBuilds(sent.take())
	if len(starts) != 1 || starts[0].GetBuildId() != id {
		t.Fatalf("started %v, want %s", starts, id)
	}
	agentDir, err := filepath.Abs("../../agent")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "buildwatch.test")
	build := exec.CommandContext(t.Context(), "go", "test", "-p", "1", "-c", "-o", binary, "./pkg/buildwatch")
	build.Dir = agentDir
	if output, buildErr := build.CombinedOutput(); buildErr != nil {
		t.Fatalf("build fixture: %v\n%s", buildErr, output)
	}
	data, err := json.Marshal(starts[0])
	if err != nil {
		t.Fatal(err)
	}
	input, output := filepath.Join(dir, "start.json"), filepath.Join(dir, "inventory.json")
	if err = os.WriteFile(input, data, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := exec.CommandContext(t.Context(), binary, "-test.run=^TestBuildInventoryAfterCreateFixture$")
	fixture.Env = append(os.Environ(), "LOCO_TEST_BUILD_START="+input, "LOCO_TEST_BUILD_INVENTORY="+output)
	if logs, fixtureErr := fixture.CombinedOutput(); fixtureErr != nil {
		t.Fatalf("inventory fixture: %v\n%s", fixtureErr, logs)
	}
	data, err = os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var inventory []*agentv1.InventoryBuild
	if err = json.Unmarshal(data, &inventory); err != nil {
		t.Fatal(err)
	}
	if err = session.reconcileInventory(f.ctx, &agentv1.Inventory{Builds: inventory}); err != nil {
		t.Fatal(err)
	}
	starts = startedBuilds(sent.take())
	credentials := f.buildCredentialCount(t, id)
	t.Logf(
		"successful create with no watch event: inventory builds=%d, repeated starts=%d, registry credentials=%d",
		len(inventory),
		len(starts),
		credentials,
	)
	if len(starts) != 0 || credentials != 1 {
		t.Fatal("want no repeated start and one registry credential")
	}
	if len(inventory) != 1 || inventory[0].GetBuildId() != id {
		t.Fatalf("inventory = %v, want %s", inventory, id)
	}
}
