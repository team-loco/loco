package audit

// Audited actions.
const (
	UserCreated           = "user.created"
	UserUpdated           = "user.updated"
	UserDeleted           = "user.deleted"
	UserSuspended         = "user.suspended"
	UserReinstated        = "user.reinstated"
	SessionRevoked        = "session.revoked"
	UserSessionsRevoked   = "user_sessions.revoked"
	SystemRoleClaimed     = "system_role.claimed"
	SystemRoleGranted     = "system_role.granted"
	SystemRoleRevoked     = "system_role.revoked"
	CLILoginApproved      = "cli_login.approved"
	CLILoginCompleted     = "cli_login.completed"
	OrgCreated            = "org.created"
	OrgUpdated            = "org.updated"
	OrgDeleted            = "org.deleted"
	OrgSuspended          = "org.suspended"
	OrgResumed            = "org.resumed"
	OrgLimitsChanged      = "org.limits_changed"
	OrgMemberAdded        = "org_member.added"
	OrgMemberRoleChanged  = "org_member.role_changed"
	OrgMemberRemoved      = "org_member.removed"
	InvitationCreated     = "invitation.created"
	InvitationResent      = "invitation.resent"
	InvitationClaimed     = "invitation.claimed"
	InvitationRevoked     = "invitation.revoked"
	WorkspaceCreated      = "workspace.created"
	WorkspaceUpdated      = "workspace.updated"
	WorkspaceDeleted      = "workspace.deleted"
	MemberAdded           = "member.added"
	MemberAccessChanged   = "member.access_changed"
	MemberRemoved         = "member.removed"
	EnvironmentCreated    = "environment.created"
	EnvironmentUpdated    = "environment.updated"
	EnvironmentDeleted    = "environment.deleted"
	ResourceCreated       = "resource.created"
	ResourceUpdated       = "resource.updated"
	ResourceDeleted       = "resource.delete_requested"
	ResourceScaled        = "resource.scaled"
	ResourceRestarted     = "resource.restarted"
	ResourceTransferred   = "resource.transferred"
	ResourceRunTriggered  = "resource.run_triggered"
	ResourcePaused        = "resource.paused"
	ResourceResumed       = "resource.resumed"
	ResourceKeysRotated   = "resource.keys_rotated"
	ResourceKeysRevealed  = "resource.keys_revealed"
	JobRunCancelRequested = "job_run.cancel_requested"
	VolumeDeleteScheduled = "volume.delete_scheduled"
	VolumeRestored        = "volume.restored"
	VolumeDeleted         = "volume.deleted"
	VolumeBackupTriggered = "volume.backup_triggered"
	BucketObjectUploaded  = "bucket_object.uploaded"
	BucketObjectDeleted   = "bucket_object.deleted"
	BucketLinkCreated     = "bucket_object.link_created"
	DomainCreated         = "domain.created"
	DomainUpdated         = "domain.updated"
	DomainDeleted         = "domain.deleted"
	SecretSet             = "secret.set"
	SecretDeleted         = "secret.deleted"
	SecretKeyRewrapped    = "secret_key.rewrapped"
	TokenCreated          = "token.created"
	TokenRevoked          = "token.revoked"
	WebhookCreated        = "webhook.created"
	WebhookUpdated        = "webhook.updated"
	WebhookDeleted        = "webhook.deleted"
	WebhookSecretRotated  = "webhook.secret_rotated"

	// SystemElevationStarted and SystemElevationEnded record a break-glass elevation of an
	// installation role; OrgOperatorAccessed is an elevation's first reach into an organization.
	SystemElevationStarted = "system_elevation.started"
	SystemElevationEnded   = "system_elevation.ended"
	OrgOperatorAccessed    = "org.operator_accessed"

	// WebhookTest is matched by name in the audit_log_enqueue_webhooks trigger
	// (migrations/00004_events.sql); update it too.
	WebhookTest                = "webhook.test"
	WebhookDeliveryRedelivered = "webhook_delivery.redelivered"
	BuildRequested             = "build.requested"
	BuildStartRequested        = "build.start_requested"
	BuildCancelRequested       = "build.cancel_requested"
	DeploymentRequested        = "deployment.requested"
	DeploymentCancelRequested  = "deployment.cancel_requested"
	DeploymentDeleted          = "deployment.deleted"
	ClusterRegistered          = "cluster.registered"
	ClusterCreated             = "cluster.created"
	ClusterTokenIssued         = "cluster.join_token_issued"
	ClusterPaused              = "cluster.paused"
	ClusterResumed             = "cluster.resumed"
	ClusterRemoved             = "cluster.removed"
	ClusterRestored            = "cluster.restored"
)

// Actions Loco takes by itself, recorded with principal system. Superseding a deployment records
// DeploymentCancelRequested, and superseding a build BuildCancelRequested, with principal system.
const (
	BuildImageDeleted       = "build_image.deleted"
	BuildHistoryPruned      = "build_history.pruned"
	DeploymentHistoryPruned = "deployment_history.pruned"
	JobRunHistoryPruned     = "job_run_history.pruned"
)

// Actions lists every audit action name.
var Actions = []string{
	UserCreated,
	UserUpdated,
	UserDeleted,
	UserSuspended,
	UserReinstated,
	SessionRevoked,
	UserSessionsRevoked,
	SystemRoleClaimed,
	SystemRoleGranted,
	SystemRoleRevoked,
	SystemElevationStarted,
	SystemElevationEnded,
	OrgOperatorAccessed,
	CLILoginApproved,
	CLILoginCompleted,
	OrgCreated,
	OrgUpdated,
	OrgDeleted,
	OrgSuspended,
	OrgResumed,
	OrgLimitsChanged,
	OrgMemberAdded,
	OrgMemberRoleChanged,
	OrgMemberRemoved,
	InvitationCreated,
	InvitationResent,
	InvitationClaimed,
	InvitationRevoked,
	WorkspaceCreated,
	WorkspaceUpdated,
	WorkspaceDeleted,
	MemberAdded,
	MemberAccessChanged,
	MemberRemoved,
	EnvironmentCreated,
	EnvironmentUpdated,
	EnvironmentDeleted,
	ResourceCreated,
	ResourceUpdated,
	ResourceDeleted,
	ResourceScaled,
	ResourceRestarted,
	ResourceTransferred,
	ResourceRunTriggered,
	ResourcePaused,
	ResourceResumed,
	ResourceKeysRotated,
	ResourceKeysRevealed,
	JobRunCancelRequested,
	VolumeDeleteScheduled,
	VolumeRestored,
	VolumeDeleted,
	VolumeBackupTriggered,
	BucketObjectUploaded,
	BucketObjectDeleted,
	BucketLinkCreated,
	DomainCreated,
	DomainUpdated,
	DomainDeleted,
	SecretSet,
	SecretDeleted,
	SecretKeyRewrapped,
	TokenCreated,
	TokenRevoked,
	WebhookCreated,
	WebhookUpdated,
	WebhookDeleted,
	WebhookSecretRotated,
	WebhookTest,
	WebhookDeliveryRedelivered,
	BuildRequested,
	BuildStartRequested,
	BuildCancelRequested,
	DeploymentRequested,
	DeploymentCancelRequested,
	DeploymentDeleted,
	ClusterRegistered,
	ClusterCreated,
	ClusterTokenIssued,
	ClusterPaused,
	ClusterResumed,
	ClusterRemoved,
	ClusterRestored,
	BuildImageDeleted,
	BuildHistoryPruned,
	DeploymentHistoryPruned,
	JobRunHistoryPruned,
}
