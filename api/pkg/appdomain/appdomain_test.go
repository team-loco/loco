package appdomain

import (
	"errors"
	"strings"
	"testing"
)

const (
	locoTest = "loco.test"
	apiLabel = "api"
)

func TestMatchPicksTheLongestSuffix(t *testing.T) {
	appDomains := []string{locoTest, "stage.loco.test"}
	matched, label, err := Match("api.stage.loco.test", appDomains, false)
	if err != nil || matched != "stage.loco.test" || label != apiLabel {
		t.Fatalf("match = %q %q %v, want api under stage.loco.test", matched, label, err)
	}
	matched, label, err = Match("api.loco.test", appDomains, false)
	if err != nil || matched != locoTest || label != apiLabel {
		t.Fatalf("match = %q %q %v, want api under loco.test", matched, label, err)
	}
}

func TestMatchReservesTheS3Label(t *testing.T) {
	if _, _, err := Match("s3."+locoTest, []string{locoTest}, false); !errors.Is(err, ErrReservedLabel) {
		t.Fatalf("Match(s3) err = %v, want ErrReservedLabel", err)
	}
}

func TestMatchRejectsLabelsThatAreNotDNSLabels(t *testing.T) {
	appDomains := []string{locoTest}
	for _, label := range []string{"Store_Front", "Api", "-api", "api-", "a b", strings.Repeat("a", 64)} {
		_, _, err := Match(label+"."+locoTest, appDomains, false)
		if !errors.Is(err, ErrInvalidLabel) {
			t.Errorf("Match(%q) err = %v, want ErrInvalidLabel", label, err)
		}
	}
	for _, label := range []string{"a", apiLabel, "my-app-2", "1app", strings.Repeat("a", 63)} {
		if _, _, err := Match(label+"."+locoTest, appDomains, false); err != nil {
			t.Errorf("Match(%q) err = %v, want nil", label, err)
		}
	}
}

func TestMatchReservesPreviewLabels(t *testing.T) {
	appDomains := []string{locoTest}
	previews := []string{"api-pr-1", "api-pr-4021", "api-ref-0a1b2c", PreviewLabel(strings.Repeat("a", 63), "pr-7")}
	for _, label := range previews {
		if _, _, err := Match(label+"."+locoTest, appDomains, false); !errors.Is(err, ErrPreviewLabel) {
			t.Errorf("Match(%q) err = %v, want ErrPreviewLabel", label, err)
		}
		if _, _, err := Match(label+"."+locoTest, appDomains, true); err != nil {
			t.Errorf("Match(%q) in a preview err = %v, want nil", label, err)
		}
	}
	for _, label := range []string{"pr-1", "api-pr", "api-pr-1a", "api-pr1", "api-ref-main", "api-ref-0a1b2"} {
		if _, _, err := Match(label+"."+locoTest, appDomains, false); err != nil {
			t.Errorf("Match(%q) err = %v, want nil", label, err)
		}
		if _, _, err := Match(label+"."+locoTest, appDomains, true); !errors.Is(err, ErrNotPreviewLabel) {
			t.Errorf("Match(%q) in a preview err = %v, want ErrNotPreviewLabel", label, err)
		}
	}
}

func TestPreviewLabelFitsADNSLabel(t *testing.T) {
	if got := PreviewLabel(apiLabel, "pr-12"); got != "api-pr-12" {
		t.Fatalf("PreviewLabel(api, pr-12) = %q, want api-pr-12", got)
	}
	long := strings.Repeat("a", 60)
	other := long[:59] + "b"
	got, gotOther := PreviewLabel(long, "pr-2147483647"), PreviewLabel(other, "pr-2147483647")
	for _, label := range []string{got, gotOther} {
		if len(label) > 63 || !strings.HasSuffix(label, "-pr-2147483647") {
			t.Errorf("PreviewLabel = %q, want at most 63 characters ending -pr-2147483647", label)
		}
	}
	if got == gotOther {
		t.Errorf("labels that differ past the cut both became %q", got)
	}
	// These two collide on 4 hex digits of their hash; 8 tell them apart.
	colliding := strings.Repeat("a", 53)
	if PreviewLabel(colliding+"0000000168", "pr-7") == PreviewLabel(colliding+"0000000225", "pr-7") {
		t.Errorf("labels whose hashes share 4 hex digits got one preview label")
	}
	if cut := PreviewLabel(strings.Repeat("a", 52)+"-"+strings.Repeat("b", 10), "pr-1"); strings.Contains(cut, "--") {
		t.Errorf("PreviewLabel left a hyphen before the hash: %q", cut)
	}
}
