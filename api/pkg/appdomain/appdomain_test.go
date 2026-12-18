package appdomain

import (
	"crypto/sha256"
	"encoding/hex"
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
	matched, label, err := Match("api.stage.loco.test", appDomains)
	if err != nil || matched != "stage.loco.test" || label != apiLabel {
		t.Fatalf("match = %q %q %v, want api under stage.loco.test", matched, label, err)
	}
	matched, label, err = Match("api.loco.test", appDomains)
	if err != nil || matched != locoTest || label != apiLabel {
		t.Fatalf("match = %q %q %v, want api under loco.test", matched, label, err)
	}
}

func TestMatchReservesTheS3Label(t *testing.T) {
	if _, _, err := Match("s3."+locoTest, []string{locoTest}); !errors.Is(err, ErrReservedLabel) {
		t.Fatalf("Match(s3) err = %v, want ErrReservedLabel", err)
	}
}

func TestMatchRejectsLabelsThatAreNotDNSLabels(t *testing.T) {
	appDomains := []string{locoTest}
	for _, label := range []string{"Store_Front", "Api", "-api", "api-", "a b", strings.Repeat("a", 64)} {
		_, _, err := Match(label+"."+locoTest, appDomains)
		if !errors.Is(err, ErrInvalidLabel) {
			t.Errorf("Match(%q) err = %v, want ErrInvalidLabel", label, err)
		}
	}
	for _, label := range []string{"a", apiLabel, "my-app-2", "1app", strings.Repeat("a", 63)} {
		if _, _, err := Match(label+"."+locoTest, appDomains); err != nil {
			t.Errorf("Match(%q) err = %v, want nil", label, err)
		}
	}
}

func TestMatchReservesPreviewLabels(t *testing.T) {
	for _, label := range []string{"api-pr-1", "api-pr-4021", PreviewLabel(strings.Repeat("a", 63), 7)} {
		if _, _, err := Match(label+"."+locoTest, []string{locoTest}); !errors.Is(err, ErrPreviewLabel) {
			t.Errorf("Match(%q) err = %v, want ErrPreviewLabel", label, err)
		}
	}
	for _, label := range []string{"pr-1", "api-pr", "api-pr-1a", "api-pr1"} {
		if _, _, err := Match(label+"."+locoTest, []string{locoTest}); err != nil {
			t.Errorf("Match(%q) err = %v, want nil", label, err)
		}
	}
}

func TestPreviewLabelFitsADNSLabel(t *testing.T) {
	if got := PreviewLabel(apiLabel, 12); got != "api-pr-12" {
		t.Fatalf("PreviewLabel(api, 12) = %q, want api-pr-12", got)
	}
	long := strings.Repeat("a", 60)
	other := long[:59] + "b"
	got, gotOther := PreviewLabel(long, 2147483647), PreviewLabel(other, 2147483647)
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
	if PreviewLabel(colliding+"0000000168", 7) == PreviewLabel(colliding+"0000000225", 7) {
		t.Errorf("labels whose hashes share 4 hex digits got one preview label")
	}
}

func TestShortenedPreviewLabelsNeverEqualUnshortenedOnes(t *testing.T) {
	// Another service takes the label a shortened one keeps, cut and hash included.
	long := strings.Repeat("a", 60)
	shortened := PreviewLabel(long, 7)
	sum := sha256.Sum256([]byte(long))
	keep := len(shortened) - len("-pr-7") - previewHashLength - 1
	lookalike := long[:keep] + "-" + hex.EncodeToString(sum[:])[:previewHashLength]
	if got := PreviewLabel(lookalike, 7); got == shortened {
		t.Fatalf("PreviewLabel(%q) and PreviewLabel(%q) are both %q", lookalike, long, got)
	}
	if len(shortened) != 63 {
		t.Errorf("shortened label %q has %d characters, want 63", shortened, len(shortened))
	}
	if got := PreviewLabel(strings.Repeat("a", 57), 7); got != strings.Repeat("a", 57)+"-pr-7" {
		t.Errorf("a 62-character label was shortened to %q", got)
	}
}
