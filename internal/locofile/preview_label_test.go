package locofile

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestPreviewLabelFitsADNSLabel(t *testing.T) {
	if got := PreviewLabel("api", "pr-12"); got != "api-pr-12" {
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
}

func TestShortenedPreviewLabelsNeverEqualUnshortenedOnes(t *testing.T) {
	// Another service takes the label a shortened one keeps, cut and hash included.
	long := strings.Repeat("a", 60)
	shortened := PreviewLabel(long, "pr-7")
	sum := sha256.Sum256([]byte(long))
	keep := len(shortened) - len("-pr-7") - previewHashLength - 1
	lookalike := long[:keep] + "-" + hex.EncodeToString(sum[:])[:previewHashLength]
	if got := PreviewLabel(lookalike, "pr-7"); got == shortened {
		t.Fatalf("PreviewLabel(%q) and PreviewLabel(%q) are both %q", lookalike, long, got)
	}
	if len(shortened) != 63 {
		t.Errorf("shortened label %q has %d characters, want 63", shortened, len(shortened))
	}
	if got := PreviewLabel(strings.Repeat("a", 57), "pr-7"); got != strings.Repeat("a", 57)+"-pr-7" {
		t.Errorf("a 62-character label was shortened to %q", got)
	}
}

func TestPreviewDomainRelabelsTheFirstLabel(t *testing.T) {
	if got := PreviewDomain("storefront.example.com", "ref-1a2b3c"); got != "storefront-ref-1a2b3c.example.com" {
		t.Fatalf("PreviewDomain = %q, want storefront-ref-1a2b3c.example.com", got)
	}
}
