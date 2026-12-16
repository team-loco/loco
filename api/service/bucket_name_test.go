package service

import (
	"net"
	"regexp"
	"strings"
	"testing"
)

func TestNewBucketNameAvoidsS3ReservedForms(t *testing.T) {
	t.Parallel()
	pattern := regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	for _, slug := range []string{
		"media", "a", "xn--media", "sthree-media", "amzn-s3-demo-media", "media-s3alias", "media--ol-s3",
		strings.Repeat("a", 63), strings.Repeat("a", 54) + "-bbbb",
	} {
		name := newBucketName(slug)
		reserved := strings.HasPrefix(name, "xn--") || strings.HasPrefix(name, "sthree-") ||
			strings.HasPrefix(name, "amzn-s3-demo-") || strings.HasSuffix(name, "-s3alias") ||
			strings.HasSuffix(name, "--ol-s3") || strings.HasSuffix(name, "--x-s3") || net.ParseIP(name) != nil
		if !pattern.MatchString(name) || reserved {
			t.Errorf("newBucketName(%q) = %q, want a valid name in no form S3 reserves", slug, name)
		}
	}
}
