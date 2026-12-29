package appdomain

import (
	"errors"
	"strings"
	"testing"

	"github.com/team-loco/loco/internal/locofile"
)

const (
	locoTest = "loco.test"
	apiLabel = "api"
)

func TestMatchPicksTheLongestSuffix(t *testing.T) {
	clusters := []Cluster{{Domains: []string{locoTest, "stage.loco.test"}}}
	matched, label, err := Match("api.stage.loco.test", clusters, "")
	if err != nil || matched != "stage.loco.test" || label != apiLabel {
		t.Fatalf("match = %q %q %v, want api under stage.loco.test", matched, label, err)
	}
	matched, label, err = Match("api.loco.test", clusters, "")
	if err != nil || matched != locoTest || label != apiLabel {
		t.Fatalf("match = %q %q %v, want api under loco.test", matched, label, err)
	}
}

func TestMatchReservesTheS3Label(t *testing.T) {
	clusters := []Cluster{{Domains: []string{locoTest}}}
	if _, _, err := Match("s3."+locoTest, clusters, ""); !errors.Is(err, ErrReservedLabel) {
		t.Fatalf("Match(s3) err = %v, want ErrReservedLabel", err)
	}
}

func TestMatchReservesEveryStoreHostname(t *testing.T) {
	clusters := []Cluster{
		{Domains: []string{locoTest}, StoreHostnames: []string{"s3-us-ny-1.loco.test", "files.loco.test"}},
	}
	for _, domain := range clusters[0].StoreHostnames {
		if _, _, err := Match(domain, clusters, ""); !errors.Is(err, ErrReservedHostname) {
			t.Errorf("Match(%s) err = %v, want ErrReservedHostname", domain, err)
		}
	}
	if _, _, err := Match("s3-us-ca-1.loco.test", clusters, ""); err != nil {
		t.Errorf("Match of a name no store has: %v", err)
	}
}

func TestMatchRejectsLabelsThatAreNotDNSLabels(t *testing.T) {
	clusters := []Cluster{{Domains: []string{locoTest}}}
	for _, label := range []string{"Store_Front", "Api", "-api", "api-", "a b", strings.Repeat("a", 64)} {
		_, _, err := Match(label+"."+locoTest, clusters, "")
		if !errors.Is(err, ErrInvalidLabel) {
			t.Errorf("Match(%q) err = %v, want ErrInvalidLabel", label, err)
		}
	}
	for _, label := range []string{"a", apiLabel, "my-app-2", "1app", strings.Repeat("a", 63)} {
		if _, _, err := Match(label+"."+locoTest, clusters, ""); err != nil {
			t.Errorf("Match(%q) err = %v, want nil", label, err)
		}
	}
}

func TestMatchReservesPreviewLabels(t *testing.T) {
	clusters := []Cluster{{Domains: []string{locoTest}}}
	long := locofile.PreviewLabel(strings.Repeat("a", 63), "pr-7")
	previews := map[string]string{
		"api-pr-1":       "pr-1",
		"api-pr-4021":    "pr-4021",
		"api-ref-0a1b2c": "ref-0a1b2c",
		long:             "pr-7",
	}
	for label, slug := range previews {
		if _, _, err := Match(label+"."+locoTest, clusters, ""); !errors.Is(err, ErrPreviewLabel) {
			t.Errorf("Match(%q) err = %v, want ErrPreviewLabel", label, err)
		}
		if _, _, err := Match(label+"."+locoTest, clusters, slug); err != nil {
			t.Errorf("Match(%q) in the preview %s err = %v, want nil", label, slug, err)
		}
	}
	for _, label := range []string{"pr-1", "api-pr", "api-pr-1a", "api-pr1", "api-ref-main", "api-ref-0a1b2"} {
		if _, _, err := Match(label+"."+locoTest, clusters, ""); err != nil {
			t.Errorf("Match(%q) err = %v, want nil", label, err)
		}
		if _, _, err := Match(label+"."+locoTest, clusters, "pr-1"); !errors.Is(err, ErrNotPreviewLabel) {
			t.Errorf("Match(%q) in a preview err = %v, want ErrNotPreviewLabel", label, err)
		}
	}
}

func TestMatchKeepsAPreviewToItsOwnSlug(t *testing.T) {
	clusters := []Cluster{{Domains: []string{locoTest}}}
	for _, label := range []string{"api-pr-6", "api-pr-15", "api-ref-0a1b2c"} {
		if _, _, err := Match(label+"."+locoTest, clusters, "pr-5"); !errors.Is(err, ErrNotPreviewLabel) {
			t.Errorf("Match(%q) in the preview pr-5 err = %v, want ErrNotPreviewLabel", label, err)
		}
	}
}
