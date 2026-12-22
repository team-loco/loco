package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/team-loco/loco/internal/platformrelease"
)

func TestLoadReleaseRequiresPinnedArtifactsAndImages(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		change func(Release)
		want   string
	}{
		"complete":         {func(Release) {}, ""},
		"missing artifact": {func(r Release) { delete(r.Artifacts, "gateway-chart") }, "artifact gateway-chart"},
		"artifact by tag":  {func(r Release) { r.Artifacts["loco-worker"] = "ghcr.io/x/y:1" }, "artifact loco-worker"},
		"image by tag":     {func(r Release) { r.Images["api"] = "ghcr.io/x/api:1" }, "sha256 digest"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			release := publish(t, firstVersion, nil)
			test.change(release)
			data, err := json.Marshal(release)
			require.NoError(t, err)
			file := filepath.Join(t.TempDir(), "release.json")
			require.NoError(t, os.WriteFile(file, data, 0600))
			loaded, err := LoadRelease(t.Context(), "", file)
			if test.want != "" {
				require.ErrorContains(t, err, test.want)
				return
			}
			require.NoError(t, err)
			require.Equal(t, release, loaded)
		})
	}
}

func TestUnpublishedBuildNeedsAReleaseFile(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"(devel)", "v0.0.0-20261222233516-b287f6e3e3c8", "sha-abc"} {
		_, err := LoadRelease(t.Context(), version, "")
		require.ErrorContains(t, err, "pass --release")
	}
}

func TestSupportedPrerequisiteVersions(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		release, version, pinned string
		want                     bool
	}{
		{platformrelease.CertManager, certManagerVersion, certManagerVersion, true},
		{platformrelease.CertManager, "v1.21.0", certManagerVersion, true},
		{platformrelease.CertManager, "v1.30.0", certManagerVersion, true},
		{platformrelease.CertManager, "v1.20.9", certManagerVersion, false},
		{platformrelease.CertManager, "v2.0.0", certManagerVersion, false},
		{platformrelease.CertManager, "", certManagerVersion, false},
		{platformrelease.CloudNativePG, "1.28.1", "v1.28.1", true},
		{platformrelease.CloudNativePG, "1.27.0", "1.28.0", false},
	} {
		require.Equal(t, test.want, supported(test.release, test.version, test.pinned) == nil, "%+v", test)
	}
}
