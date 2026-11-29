package advisorylock

const (
	SourceSweep          int64 = 0x6c6f636f0001
	ImageSweep           int64 = 0x6c6f636f0002
	InstallWebhookSync   int64 = 0x6c6f636f0003
	RegistrySweep        int64 = 0x6c6f636f0004
	PlacementWindowSweep int64 = 0x6c6f636f0005
)

// BuildDigests is the lock class that orders a build's success against the image sweeper deleting its digests.
const BuildDigests int32 = 0x6c6f0001

// DeniedAudit is the lock class that orders denied audit records of one principal, action and target.
const DeniedAudit int32 = 0x6c6f0002

// ClusterCapacity is the lock class that orders the deploys admitting replicas to one cluster's free room.
const ClusterCapacity int32 = 0x6c6f0003
