import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { Notice } from "@/components/design/Notice";
import { volumeWarnings } from "@/lib/volume";

/** The API's warnings about files the volume in an environment does not keep. */
export function VolumeWarnings({ resource, environmentId }: { resource: Resource; environmentId: string }) {
	const warnings = volumeWarnings(resource, environmentId);
	if (warnings.length === 0) return null;
	return (
		<Notice tone="warn">
			{warnings.map((warning) => (
				<p key={warning} className="m-0 break-words">
					{warning}
				</p>
			))}
		</Notice>
	);
}
