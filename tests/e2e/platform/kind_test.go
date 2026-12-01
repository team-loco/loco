package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/team-loco/loco/internal/testres"
)

func TestKindUsesLeasePort(t *testing.T) {
	for _, shard := range []string{"controlplane", "apps", "builds", "telemetry"} {
		t.Run(shard, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			registry, err := testres.Open(filepath.Join(dir, "leases"))
			if err != nil {
				t.Fatal(err)
			}
			cluster := NewCluster(shard)
			cluster.lease, err = registry.Claim(t.Context(), cluster.run, testres.Owner{Path: dir})
			if err != nil {
				t.Fatal(err)
			}
			if shard != "controlplane" {
				if _, err = cluster.lease.Ports(t.Context(), portCount+1); err != nil {
					t.Fatal(err)
				}
			}
			script := `#!/bin/sh
case "$*" in
    "get clusters") exit 0 ;;
esac
while [ "$#" -gt 0 ]; do
    if [ "$1" = "--config" ]; then
        shift
        if [ "$1" = "-" ]; then cat > "$KIND_CONFIG"; else cat "$1" > "$KIND_CONFIG"; fi
        exit 42
    fi
    shift
done
exit 43
`
			if err = os.WriteFile(filepath.Join(dir, "kind"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(dir, "kind.yaml")
			cluster.env = append(cluster.env, "KIND_CONFIG="+configPath)
			if err = cluster.setupKind(t.Context()); err == nil || !strings.Contains(err.Error(), "exit status 42") {
				t.Fatalf("kind config capture: %v", err)
			}
			var config struct {
				Networking struct {
					APIServerPort int `json:"apiServerPort"`
				} `json:"networking"`
			}
			if err = ReadYAML(configPath, &config); err != nil {
				t.Fatal(err)
			}
			reserved, err := cluster.lease.Ports(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if config.Networking.APIServerPort != reserved[0] {
				t.Fatalf("kind API port = %d, want lease port %d", config.Networking.APIServerPort, reserved[0])
			}
		})
	}
}
