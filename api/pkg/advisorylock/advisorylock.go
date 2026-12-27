package advisorylock

// BuildDigests is the lock class that orders a build's success against the image sweeper deleting its digests.
const BuildDigests int32 = 0x6c6f0001

// DeniedAudit is the lock class that orders denied audit records of one principal, action and target.
const DeniedAudit int32 = 0x6c6f0002

// ClusterCapacity is the lock class that orders the deploys admitting replicas to one cluster's free room.
const ClusterCapacity int32 = 0x6c6f0003

// DeploymentKey is the lock class that orders the CreateDeployment requests carrying one idempotency key.
const DeploymentKey int32 = 0x6c6f0004

// PullRequestPreview is the lock class that orders the updates of one organization's previews of a pull request.
const PullRequestPreview int32 = 0x6c6f0005

// OrgBuilds is the lock class that orders the transactions starting one organization's builds.
const OrgBuilds int32 = 0x6c6f0006
