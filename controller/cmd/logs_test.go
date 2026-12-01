package main

import (
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"testing"

	ctrl "sigs.k8s.io/controller-runtime"
)

func TestConfiguredFrameworkLoggerWritesItsDiagnostic(t *testing.T) {
	if os.Getenv("LOCO_TEST_FRAMEWORK_LOG") == "1" {
		logger := ctrl.Log.WithName("application")
		configureLogging(os.Stdout, slog.LevelInfo)
		logger.Info("manager ready", "controller", "application")
		os.Exit(0)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), "LOCO_TEST_FRAMEWORK_LOG=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("framework logging process: %v\n%s", err, output)
	}
	var record map[string]any
	if err := json.Unmarshal(output, &record); err != nil {
		t.Fatal(err)
	}
	if record["msg"] != "manager ready" || record["controller"] != "application" {
		t.Fatalf("framework diagnostic missing from stdout: %s", output)
	}
}
