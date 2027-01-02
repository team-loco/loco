package advisorylock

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

// OrgVolumes is the lock class that orders the transactions creating or growing one organization's volumes.
const OrgVolumes int32 = 0x6c6f0007

// ClusterVolumes is the lock class that orders the transactions creating or growing volumes on one cluster.
const ClusterVolumes int32 = 0x6c6f0008
