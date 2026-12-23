// Package skew says whether an API and an agent may run at different versions.
package skew

import (
	"fmt"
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
	if !released(a) || !released(b) {
		return false
	}
	return semver.MajorMinor(a) == semver.MajorMinor(b)
}

// NewMajor reports whether going from one release to another changes the major version.
func NewMajor(from, to string) bool {
	from, to = canonical(from), canonical(to)
	if !released(from) || !released(to) {
		return false
	}
	return semver.Major(from) != semver.Major(to)
}

// NextMinor returns the minor version after a release's, such as 1.3 for 1.2.3.
func NextMinor(version string) string {
	version = canonical(version)
	return fmt.Sprintf("%s.%d", strings.TrimPrefix(semver.Major(version), "v"), minor(version)+1)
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
