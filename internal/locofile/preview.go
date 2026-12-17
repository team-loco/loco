package locofile

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	// maxDomainLabelLength is the longest a DNS label can be.
	maxDomainLabelLength = 63
	// previewHashLength is how many hex digits of the base label's hash a shortened preview
	// label keeps: enough that two long labels sharing their first characters rarely collide.
	previewHashLength = 8
)

// PreviewLabel returns the label a service whose label is base takes in the preview
// environment whose slug is preview: base-<preview>, such as storefront-pr-12, when that has
// at most 62 characters. A longer one is cut to exactly 63: the start of base, a hyphen, a hash
// of the whole of base and the suffix. Unshortened and shortened labels differ in length, so no
// base's label equals another's shortened one.
func PreviewLabel(base, preview string) string {
	suffix := "-" + preview
	if len(base)+len(suffix) < maxDomainLabelLength {
		return base + suffix
	}
	sum := sha256.Sum256([]byte(base))
	hash := hex.EncodeToString(sum[:])[:previewHashLength]
	keep := maxDomainLabelLength - len(suffix) - len(hash) - 1
	return base[:keep] + "-" + hash + suffix
}

// PreviewDomain returns the hostname the preview whose slug is preview serves domain at: its
// first label becomes PreviewLabel's, under the same parent. storefront.example.com becomes
// storefront-pr-12.example.com.
func PreviewDomain(domain, preview string) string {
	label, parent, found := strings.Cut(domain, ".")
	if !found {
		return domain
	}
	return PreviewLabel(label, preview) + "." + parent
}
