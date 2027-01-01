// Package appdomain decides which app domains the clusters serve and which of them a
// service hostname belongs to. Plan, Apply and the domain RPCs share these rules.
package appdomain

import (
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
	// Volumes is whether the cluster has storage for volumes, and VolumeLargestFreeBytes the largest
	// one that fits, nil when unknown.
	Volumes                bool
	VolumeLargestFreeBytes *int64
	// StoreHostnames are the hostnames of every cluster's object store, which no service takes.
	StoreHostnames []string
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
// preview is the slug of the preview environment the domain belongs to, as Match takes it.
func Check(domain string, clusters, targets []Cluster, preview string) (string, string, error) {
	matched, label, err := Match(domain, clusters, preview)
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

// Match returns the app domain of clusters a service domain belongs to and the label in
// front of it. When app domains nest, the longest suffix wins, so with loco.test and
// stage.loco.test served, api.stage.loco.test is the label api under stage.loco.test. The
// domain must be exactly one label under that app domain, other than S3Label, and no object
// store's hostname. preview is the slug of the preview environment the domain belongs to,
// empty for a standard environment. A preview's label ends in a hyphen and its slug, as
// locofile.PreviewLabel makes it, and a standard environment's label ends in no preview slug.
func Match(domain string, clusters []Cluster, preview string) (string, string, error) {
	matched := ""
	for _, served := range Served(clusters) {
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
	if slices.ContainsFunc(clusters, func(c Cluster) bool { return slices.Contains(c.StoreHostnames, domain) }) {
		return "", "", ErrReservedHostname.Detail("%s", domain)
	}
	if preview == "" && previewLabel.MatchString(label) {
		return "", "", ErrPreviewLabel.Detail("%s", domain)
	}
	if preview != "" && !strings.HasSuffix(label, "-"+preview) {
		return "", "", ErrNotPreviewLabel.Detail("%s", domain)
	}
	return matched, label, nil
}

// PreviewSlug is the shape of a preview environment's slug: pr-<number> for a pull
// request's preview, ref-<6 hex digits> for one made from a branch or tag.
const PreviewSlug = `pr-[0-9]+|ref-[0-9a-f]{6}`

// previewLabel matches the labels locofile.PreviewLabel makes, which only preview environments take.
var previewLabel = regexp.MustCompile(`-(` + PreviewSlug + `)$`)
