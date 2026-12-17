// Package appdomain decides which app domains the clusters serve and which of them a
// service hostname belongs to. Plan, Apply and the domain RPCs share these rules.
package appdomain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Cluster is a cluster, the app domains it serves and whether it runs the object store.
type Cluster struct {
	Name        string
	Region      string
	Domains     []string
	ObjectStore bool
}

// Served returns the sorted, distinct app domains the clusters serve.
func Served(clusters []Cluster) []string {
	var domains []string
	for _, cluster := range clusters {
		domains = append(domains, cluster.Domains...)
	}
	slices.Sort(domains)
	return slices.Compact(domains)
}

// Check matches domain against the app domains clusters serve and requires every target
// cluster to serve the one it matches. It returns the app domain and the label in front of it.
// preview says whether the domain belongs to a preview environment, as Match takes it.
func Check(domain string, clusters, targets []Cluster, preview bool) (string, string, error) {
	matched, label, err := Match(domain, Served(clusters), preview)
	if err != nil {
		return "", "", err
	}
	var missing []string
	for _, cluster := range targets {
		if !slices.Contains(cluster.Domains, matched) {
			missing = append(missing, cluster.Name+" ("+cluster.Region+")")
		}
	}
	if len(missing) > 0 {
		return "", "", fmt.Errorf(
			"%w: %s is under %s, which %s does not serve",
			ErrDomainNotServed, domain, matched, strings.Join(missing, ", "),
		)
	}
	return matched, label, nil
}

// S3Label is the label of each app domain's S3 endpoint, which buckets live under; no service
// takes it.
const S3Label = "s3"

// Match returns the app domain a service domain belongs to and the label in
// front of it. When app domains nest, the longest suffix wins, so with loco.test and
// stage.loco.test served, api.stage.loco.test is the label api under stage.loco.test. The
// domain must be exactly one label under that app domain, other than S3Label. A preview
// environment's domain takes a label PreviewLabel makes, and no other environment's does.
func Match(domain string, appDomains []string, preview bool) (string, string, error) {
	matched := ""
	for _, served := range appDomains {
		if strings.HasSuffix(domain, "."+served) && len(served) > len(matched) {
			matched = served
		}
	}
	if matched == "" {
		return "", "", ErrCustomDomain.Detail("%s", domain)
	}
	label := strings.TrimSuffix(domain, "."+matched)
	if label == "" || strings.Contains(label, ".") {
		return "", "", ErrNotSingleLabel.Detail("%s under %s", domain, matched)
	}
	if len(validation.IsDNS1123Label(label)) > 0 {
		return "", "", ErrInvalidLabel.Detail("%q", label)
	}
	if label == S3Label {
		return "", "", ErrReservedLabel.Detail("%s", domain)
	}
	if previewLabel.MatchString(label) != preview {
		if preview {
			return "", "", ErrNotPreviewLabel.Detail("%s", domain)
		}
		return "", "", ErrPreviewLabel.Detail("%s", domain)
	}
	return matched, label, nil
}

// PreviewSlug is the shape of a preview environment's slug: pr-<number> for a pull
// request's preview, ref-<6 hex digits> for one made from a branch or tag.
const PreviewSlug = `pr-[0-9]+|ref-[0-9a-f]{6}`

// previewLabel matches the labels PreviewLabel makes, which only preview environments take.
var previewLabel = regexp.MustCompile(`-(` + PreviewSlug + `)$`)

// previewHashLength is how many hex digits of the base label's hash a shortened preview
// label keeps, so two long labels that share their first characters still differ. Two labels
// whose hashes still match would give their previews one hostname, which the domain's
// uniqueness refuses for the second.
const previewHashLength = 8

// PreviewLabel returns the label a service whose label is base takes in the preview
// environment whose slug is preview: base-<preview>, such as storefront-pr-12. When that is
// longer than a DNS label allows, base is cut short and followed by a hash of the whole of it.
func PreviewLabel(base, preview string) string {
	suffix := "-" + preview
	if len(base)+len(suffix) <= validation.DNS1123LabelMaxLength {
		return base + suffix
	}
	sum := sha256.Sum256([]byte(base))
	hash := hex.EncodeToString(sum[:])[:previewHashLength]
	keep := validation.DNS1123LabelMaxLength - len(suffix) - len(hash) - 1
	return strings.TrimRight(base[:keep], "-") + "-" + hash + suffix
}
