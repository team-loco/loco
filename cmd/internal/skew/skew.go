// Package skew says whether an API and an agent may run at different versions.
package skew

import (
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
)

type Skew string

const (
	Supported   Skew = "supported"
	Unsupported Skew = "unsupported"
	Ahead       Skew = "ahead"
	Unknown     Skew = "unknown"
)

var releasePattern = regexp.MustCompile(
	`^v(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})(-rc\.(0|[1-9]\d{0,8}))?$`,
)

// Between compares an agent with its API: an agent supports its API's minor version and the one before.
// Equal versions are supported; any other pair needs two releases, because builds have no order.
func Between(api, agent string) Skew {
	api, agent = canonical(api), canonical(agent)
	if api == agent && api != "v" {
		return Supported
	}
	if !released(api) || !released(agent) {
		return Unknown
	}
	if semver.Compare(agent, api) > 0 {
		return Ahead
	}
	if semver.Major(api) != semver.Major(agent) || minor(api)-minor(agent) > 1 {
		return Unsupported
	}
	return Supported
}

// SameMinor reports whether two releases share their major and minor version.
func SameMinor(a, b string) bool {
	a, b = canonical(a), canonical(b)
	return released(a) && released(b) && semver.MajorMinor(a) == semver.MajorMinor(b)
}

func canonical(version string) string {
	return "v" + strings.TrimPrefix(version, "v")
}

// released reports whether version is vX.Y.Z or its release candidate vX.Y.Z-rc.N.
func released(version string) bool {
	return releasePattern.MatchString(version)
}

func minor(version string) int {
	_, digits, _ := strings.Cut(semver.MajorMinor(version), ".")
	number, err := strconv.Atoi(digits)
	if err != nil {
		panic(err)
	}
	return number
}
