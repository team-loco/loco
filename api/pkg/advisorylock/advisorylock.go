package advisorylock

// InstallWebhookSync serializes the replicas syncing the install webhooks at startup.
const InstallWebhookSync int64 = 0x6c6f636f0003

// BuildDigests is the lock class that orders a build's success against the image sweeper deleting its digests.
const BuildDigests int32 = 0x6c6f0001

// DeniedAudit is the lock class that orders denied audit records of one principal, action and target.
const DeniedAudit int32 = 0x6c6f0002

// ClusterCapacity is the lock class that orders the deploys admitting replicas to one cluster's free room.
const ClusterCapacity int32 = 0x6c6f0003
