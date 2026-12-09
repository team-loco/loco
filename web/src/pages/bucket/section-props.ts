import type { Resource } from "@gen/loco/resource/v1/resource_pb";

/** What the bucket page hands each of its sections. */
export interface BucketSectionProps {
	resource: Resource;
	environmentId: string;
	canWrite: boolean;
	canDelete: boolean;
}
