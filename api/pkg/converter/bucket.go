package converter

import (
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// ProtoToBucketExpiryRules converts a bucket's expiry rules to the controller's.
func ProtoToBucketExpiryRules(rules []*deploymentv1.BucketExpiryRule) []locoControllerV1.BucketExpiryRule {
	converted := make([]locoControllerV1.BucketExpiryRule, 0, len(rules))
	for _, rule := range rules {
		converted = append(converted, locoControllerV1.BucketExpiryRule{Prefix: rule.GetPrefix(), Days: rule.GetDays()})
	}
	return converted
}
