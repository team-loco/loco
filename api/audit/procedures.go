package audit

import (
	"slices"
	"strings"

	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"
	"github.com/team-loco/loco/gen/go/loco/build/v1/buildv1connect"
	"github.com/team-loco/loco/gen/go/loco/cluster/v1/clusterv1connect"
	"github.com/team-loco/loco/gen/go/loco/database/v1/databasev1connect"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	"github.com/team-loco/loco/gen/go/loco/domain/v1/domainv1connect"
	"github.com/team-loco/loco/gen/go/loco/environment/v1/environmentv1connect"
	"github.com/team-loco/loco/gen/go/loco/github/v1/githubv1connect"
	"github.com/team-loco/loco/gen/go/loco/ingest/v1/ingestv1connect"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	"github.com/team-loco/loco/gen/go/loco/plan/v1/planv1connect"
	"github.com/team-loco/loco/gen/go/loco/preview/v1/previewv1connect"
	"github.com/team-loco/loco/gen/go/loco/registry/v1/registryv1connect"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
	"github.com/team-loco/loco/gen/go/loco/secret/v1/secretv1connect"
	"github.com/team-loco/loco/gen/go/loco/token/v1/tokenv1connect"
	"github.com/team-loco/loco/gen/go/loco/user/v1/userv1connect"
	"github.com/team-loco/loco/gen/go/loco/webhook/v1/webhookv1connect"
	"github.com/team-loco/loco/gen/go/loco/workspace/v1/workspacev1connect"
)

// Declares reports whether the procedure declares the audit action.
func Declares(procedure, action string) bool {
	return slices.Contains(declared[procedure], action)
}

// readVerbs start the names of RPCs that change nothing.
var readVerbs = []string{"Get", "List", "Stream", "Watch", "Query", "Tail", "Check", "WhoAmI", "Resolve", "Plan"}

// readsOnly reports whether the procedure's name starts with a read verb.
func readsOnly(procedure string) bool {
	name := procedure[strings.LastIndex(procedure, "/")+1:]
	return slices.ContainsFunc(readVerbs, func(verb string) bool { return strings.HasPrefix(name, verb) })
}

// deniedActionName is the action a refused call of procedure records: its one declared action,
// or the procedure's own name when it declares several. A read records nothing.
func deniedActionName(procedure string) (string, bool) {
	actions := declared[procedure]
	switch {
	case len(actions) == 0 || readsOnly(procedure):
		return "", false
	case len(actions) == 1:
		return actions[0], true
	default:
		return strings.TrimPrefix(procedure, "/"), true
	}
}

// declared maps each RPC to the audit actions it records. RPCs that record none are not listed.
var declared = map[string][]string{
	adminv1connect.SystemRoleServiceGrantSystemRoleProcedure:      {SystemRoleGranted},
	adminv1connect.SystemRoleServiceRevokeSystemRoleProcedure:     {SystemRoleRevoked},
	adminv1connect.SystemRoleServiceStartSystemElevationProcedure: {SystemElevationStarted},
	adminv1connect.SystemRoleServiceEndSystemElevationProcedure:   {SystemElevationEnded},

	authv1connect.AuthServiceApproveCLILoginProcedure:    {CLILoginApproved},
	authv1connect.AuthServiceApproveDeviceLoginProcedure: {CLILoginApproved},
	authv1connect.AuthServiceExchangeCLICodeProcedure:    {CLILoginCompleted},
	authv1connect.AuthServicePollDeviceLoginProcedure:    {CLILoginCompleted},
	authv1connect.AuthServiceCompleteWebLoginProcedure: {
		UserCreated, UserUpdated, OrgMemberAdded, InvitationClaimed, SystemRoleClaimed,
	},

	buildv1connect.BuildServiceCreateBuildProcedure:       {BuildRequested},
	buildv1connect.BuildServiceCreateGitHubBuildProcedure: {BuildRequested},
	buildv1connect.BuildServiceStartBuildProcedure:        {BuildStartRequested},

	githubv1connect.GitHubServiceCompleteInstallationProcedure:   {OrgUpdated},
	githubv1connect.GitHubServiceDisconnectInstallationProcedure: {OrgUpdated, ResourceUpdated},
	githubv1connect.GitHubServiceSetSourceProcedure:              {ResourceUpdated},
	githubv1connect.GitHubServiceDeleteSourceProcedure:           {ResourceUpdated},
	buildv1connect.BuildServiceCancelBuildProcedure:              {BuildCancelRequested},

	clusterv1connect.ClusterAdminServiceCreateClusterProcedure:  {ClusterCreated, ClusterTokenIssued},
	clusterv1connect.ClusterAdminServiceIssueJoinTokenProcedure: {ClusterTokenIssued},
	clusterv1connect.ClusterAdminServicePauseClusterProcedure:   {ClusterPaused},
	clusterv1connect.ClusterAdminServiceResumeClusterProcedure:  {ClusterResumed},
	clusterv1connect.ClusterAdminServiceRemoveClusterProcedure:  {ClusterRemoved},
	clusterv1connect.ClusterAdminServiceRestoreClusterProcedure: {ClusterRestored},

	deploymentv1connect.DeploymentServiceCreateDeploymentProcedure: {DeploymentRequested, ResourceUpdated},
	deploymentv1connect.DeploymentServiceDeleteDeploymentProcedure: {DeploymentDeleted},
	deploymentv1connect.DeploymentServiceCancelDeploymentProcedure: {DeploymentCancelRequested, DeploymentRequested},

	domainv1connect.DomainServiceCreateResourceDomainProcedure: {DomainCreated},
	domainv1connect.DomainServiceUpdateResourceDomainProcedure: {DomainUpdated},
	domainv1connect.DomainServiceDeleteResourceDomainProcedure: {DomainDeleted},

	environmentv1connect.EnvironmentServiceCreateEnvironmentProcedure: {
		EnvironmentCreated,
		SecretSet,
		DeploymentRequested,
	},
	environmentv1connect.EnvironmentServiceAddResourceProcedure: {
		ResourceUpdated,
		SecretSet,
		DeploymentRequested,
	},
	environmentv1connect.EnvironmentServiceUpdateEnvironmentProcedure: {EnvironmentUpdated},
	environmentv1connect.EnvironmentServiceDeleteEnvironmentProcedure: {EnvironmentDeleted},

	orgv1connect.OrgServiceCreateOrgProcedure:           {OrgCreated},
	orgv1connect.OrgServiceUpdateOrgProcedure:           {OrgUpdated},
	orgv1connect.OrgServiceDeleteOrgProcedure:           {OrgDeleted},
	orgv1connect.OrgServiceSetOrgMemberRoleProcedure:    {OrgMemberRoleChanged},
	orgv1connect.OrgServiceRemoveOrgMemberProcedure:     {OrgMemberRemoved},
	adminv1connect.OrgAdminServiceSuspendOrgProcedure:   {OrgSuspended},
	adminv1connect.OrgAdminServiceResumeOrgProcedure:    {OrgResumed},
	adminv1connect.OrgAdminServiceSetOrgLimitsProcedure: {OrgLimitsChanged},
	orgv1connect.OrgServiceInviteOrgMemberProcedure:     {InvitationCreated, InvitationResent, InvitationRevoked},
	orgv1connect.OrgServiceListUserOrgsProcedure:        {OrgCreated, WorkspaceCreated},
	orgv1connect.OrgServiceRevokeInvitationProcedure:    {InvitationRevoked},
	orgv1connect.OrgServiceResendInvitationProcedure:    {InvitationResent},

	// Applying a file without a volume it had deletes the volume.
	planv1connect.PlanServiceApplyProcedure: append([]string{VolumeDeleteScheduled, VolumeDeleted}, applyActions...),

	// A bucket or volume is placed as it is created.
	resourcev1connect.ResourceServiceCreateResourceProcedure: {ResourceCreated, DeploymentRequested},
	// Changing regions applies the resource's configuration as Apply does.
	resourcev1connect.ResourceServiceUpdateResourceProcedure:      applyActions,
	resourcev1connect.ResourceServiceDeleteResourceProcedure:      {ResourceDeleted},
	resourcev1connect.ResourceServiceScaleResourceProcedure:       {ResourceScaled},
	resourcev1connect.ResourceServiceRestartResourceProcedure:     {ResourceRestarted},
	resourcev1connect.ResourceServiceTransferPartialProcedure:     {ResourceTransferred},
	resourcev1connect.ResourceServiceTriggerJobRunProcedure:       {ResourceRunTriggered},
	resourcev1connect.ResourceServiceCancelJobRunProcedure:        {JobRunCancelRequested},
	resourcev1connect.ResourceServiceSetJobPausedProcedure:        {ResourcePaused, ResourceResumed},
	resourcev1connect.ResourceServiceRotateBucketKeysProcedure:    {ResourceKeysRotated, DeploymentRequested},
	resourcev1connect.ResourceServiceDeleteVolumeProcedure:        {VolumeDeleteScheduled, VolumeDeleted},
	resourcev1connect.ResourceServiceRestoreVolumeProcedure:       {VolumeRestored},
	resourcev1connect.ResourceServiceTriggerVolumeBackupProcedure: {VolumeBackupTriggered},
	resourcev1connect.ResourceServiceRevealBucketKeysProcedure:    {ResourceKeysRevealed},
	resourcev1connect.ResourceServiceGetBucketObjectURLProcedure:  {BucketLinkCreated},
	resourcev1connect.ResourceServiceDeleteBucketObjectProcedure:  {BucketObjectDeleted},

	resourcev1connect.ResourceServiceCompleteBucketUploadProcedure: {BucketObjectUploaded},

	secretv1connect.SecretServiceSetSecretsProcedure:         {SecretSet},
	databasev1connect.DatabaseServiceCreateDatabaseProcedure: {ResourceCreated, SecretSet, DeploymentRequested},
	previewv1connect.PreviewServiceCreatePreviewProcedure: {
		EnvironmentCreated,
		EnvironmentUpdated,
		SecretSet,
	},
	previewv1connect.PreviewServiceExtendPreviewProcedure:           {EnvironmentUpdated},
	secretv1connect.SecretServiceDeleteSecretsProcedure:             {SecretDeleted},
	adminv1connect.SecretAdminServiceRewrapEnvironmentKeysProcedure: {SecretKeyRewrapped},

	tokenv1connect.TokenServiceCreateTokenProcedure: {TokenCreated},
	tokenv1connect.TokenServiceRevokeTokenProcedure: {TokenRevoked},

	userv1connect.UserServiceUpdateUserProcedure:               {UserUpdated},
	userv1connect.UserServiceDeleteUserProcedure:               {UserDeleted},
	userv1connect.UserServiceRevokeSessionProcedure:            {SessionRevoked},
	adminv1connect.UserAdminServiceRevokeUserSessionsProcedure: {UserSessionsRevoked},
	adminv1connect.UserAdminServiceSetUserStatusProcedure:      {UserSuspended, UserReinstated},

	webhookv1connect.WebhookServiceCreateWebhookProcedure:            {WebhookCreated},
	webhookv1connect.WebhookServiceUpdateWebhookProcedure:            {WebhookUpdated},
	webhookv1connect.WebhookServiceDeleteWebhookProcedure:            {WebhookDeleted},
	webhookv1connect.WebhookServiceRotateWebhookSecretProcedure:      {WebhookSecretRotated},
	webhookv1connect.WebhookServiceRedeliverWebhookDeliveryProcedure: {WebhookDeliveryRedelivered},
	webhookv1connect.WebhookServiceSendTestEventProcedure:            {WebhookTest},

	workspacev1connect.WorkspaceServiceCreateWorkspaceProcedure: {WorkspaceCreated},
	workspacev1connect.WorkspaceServiceUpdateWorkspaceProcedure: {WorkspaceUpdated},
	workspacev1connect.WorkspaceServiceDeleteWorkspaceProcedure: {WorkspaceDeleted, ResourceDeleted},
	workspacev1connect.WorkspaceServiceCreateMemberProcedure:    {MemberAdded},
	workspacev1connect.WorkspaceServiceSetMemberScopesProcedure: {MemberAccessChanged},
	workspacev1connect.WorkspaceServiceDeleteMemberProcedure:    {MemberRemoved},
}

// applyActions are what applying a configuration records.
var applyActions = []string{
	ResourceCreated, ResourceUpdated, ResourceDeleted, ResourceTransferred,
	DomainCreated, DomainUpdated, DomainDeleted, DeploymentRequested, DeploymentDeleted,
}

// notAudited are the state-changing RPCs that record no audit action, and why.
var notAudited = map[string]string{
	agentv1connect.AgentServiceRegisterProcedure: "a cluster's agent connecting; " +
		"cluster.registered is recorded with principal system",
	agentv1connect.AgentServiceSyncProcedure:                      "agent reports are operational events",
	authv1connect.AuthServiceStartWebLoginProcedure:               "sign-in step before any principal exists",
	githubv1connect.GitHubServiceAuthorizeInstallationProcedure:   "the completed connection records org.updated",
	githubv1connect.GitHubServiceStartInstallationProcedure:       "the completed connection records org.updated",
	authv1connect.AuthServiceStartDeviceLoginProcedure:            "sign-in step before any principal exists",
	authv1connect.AuthServiceRefreshCLITokenProcedure:             "renews an existing session",
	authv1connect.AuthServiceRefreshWebSessionProcedure:           "renews an existing session",
	authv1connect.AuthServiceSignOutProcedure:                     "ends the caller's own session",
	userv1connect.UserServiceLogoutProcedure:                      "ends the caller's own session",
	userv1connect.UserServiceUpdatePreferencesProcedure:           "how the dashboard looks to the caller alone",
	ingestv1connect.IngestServiceIssueTokenProcedure:              "telemetry credential for a cluster's collectors",
	registryv1connect.RegistryServiceIssuePullCredentialProcedure: "short-lived image pull credential for a workload",

	environmentv1connect.EnvironmentServiceSaveServiceMapBoxesProcedure:      "how the service map looks",
	environmentv1connect.EnvironmentServiceClearServiceMapPositionsProcedure: "how the service map looks",

	resourcev1connect.ResourceServiceCreateBucketUploadProcedure:    "the completed upload records bucket_object.uploaded",
	resourcev1connect.ResourceServiceSignBucketUploadPartsProcedure: "the completed upload records bucket_object.uploaded",
	resourcev1connect.ResourceServiceAbortBucketUploadProcedure:     "an unfinished upload changes no object",
}
