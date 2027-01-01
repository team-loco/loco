package labels

const (
	LabelApp            = "app"
	ControllerManagedBy = "loco-controller"
	// the collectors tag pods with it as the loco.build.id telemetry attribute (charts/loco-worker/values.yaml)
	LabelBuildID        = "loco.io/build-id"
	LabelManagedBy      = "app.kubernetes.io/managed-by"
	LabelOrganizationID = "loco.io/organization-id"
	LabelWorkspaceID    = "loco.io/workspace-id"
	LabelResourceID     = "loco.io/resource-id"
	LabelEnvironmentID  = "loco.io/environment-id"
	// LabelVolumeID names the volume a replica mounts. The node collector stores the disk's usage under it
	// (charts/loco-worker/templates/_collector-config.tpl).
	LabelVolumeID = "loco.io/volume-id"
	// keep in sync with the namespace selectors in charts/loco-worker/templates
	LabelLocoApp                = "loco.io/app"
	AnnotationEnvSecretChecksum = "loco.io/env-secret-checksum" //nolint:gosec
	AnnotationRestartedAt       = "loco.io/restarted-at"
)

// EnvironmentNamespaceLabels identifies and restricts a workload namespace.
func EnvironmentNamespaceLabels(organizationID, workspaceID, environmentID string) map[string]string {
	const (
		level   = "restricted"
		version = "latest"
	)
	return map[string]string{
		LabelLocoApp:                                 "true",
		LabelManagedBy:                               ControllerManagedBy,
		LabelOrganizationID:                          organizationID,
		LabelWorkspaceID:                             workspaceID,
		LabelEnvironmentID:                           environmentID,
		"pod-security.kubernetes.io/enforce":         level,
		"pod-security.kubernetes.io/enforce-version": version,
		"pod-security.kubernetes.io/audit":           level,
		"pod-security.kubernetes.io/audit-version":   version,
		"pod-security.kubernetes.io/warn":            level,
		"pod-security.kubernetes.io/warn-version":    version,
	}
}
