import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { configuredBucket } from "@/lib/bucket";
import { configuredVolume } from "@/lib/volume";

/** The region a bucket or volume stores its data in; undefined for other types. */
export function storedRegion(resource: Resource, environmentId: string): string | undefined {
	if (resource.type === ResourceType.BUCKET) return configuredBucket(resource, environmentId)?.region;
	if (resource.type === ResourceType.VOLUME) return configuredVolume(resource, environmentId)?.region;
	return undefined;
}
