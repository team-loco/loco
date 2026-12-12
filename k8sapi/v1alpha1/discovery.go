package v1alpha1

import (
	"regexp"

	"k8s.io/apimachinery/pkg/util/validation"
)

var internalServiceNamePattern = regexp.MustCompile(
	`^` + regexp.QuoteMeta(workloadNamePrefix) + `[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`,
)

// PrivateServiceName returns name when it can be a private service alias, and "" otherwise.
// Cases: testdata/private-service-names.json.
func PrivateServiceName(name string) string {
	if len(validation.IsDNS1035Label(name)) != 0 || name == "localhost" ||
		internalServiceNamePattern.MatchString(name) {
		return ""
	}
	return name
}
