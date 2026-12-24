import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import {
	type ListBucketObjectsRequest,
	ResourceSchema,
	ResourceService,
	ResourceType,
} from "@gen/loco/resource/v1/resource_pb";

import { Toaster } from "@/components/design/Sonner";
import { BUCKET_METRICS } from "@/lib/bucket";
import { ThemeContext } from "@/lib/theme-context";
import { ObjectsSection } from "@/pages/bucket/ObjectsSection";
import { UsageSection } from "@/pages/bucket/UsageSection";

import { FakeApi, renderApp, staticTheme } from "../fixture";

export const bucket = create(ResourceSchema, {
	id: "res-bucket",
	workspaceId: "ws-1",
	name: "uploads",
	slug: "uploads",
	type: ResourceType.BUCKET,
});

export interface StoredObject {
	key: string;
	size: number;
	modifiedMs: number;
}

const DEFAULT_PAGE = 50;

/** One page of a folder as S3 lists it: the prefix is the folder plus the start of a name, and keys past the next slash fold into one subfolder. */
function listPage(stored: readonly StoredObject[], request: ListBucketObjectsRequest) {
	const { prefix } = request;
	const seen = new Set<string>();
	const entries: ({ folder: string } | { object: StoredObject })[] = [];
	for (const object of stored.toSorted((a, b) => a.key.localeCompare(b.key))) {
		if (!object.key.startsWith(prefix)) continue;
		const rest = object.key.slice(prefix.length);
		const slash = rest.indexOf("/");
		if (slash === -1) {
			entries.push({ object });
			continue;
		}
		const folder = prefix + rest.slice(0, slash + 1);
		if (!seen.has(folder)) entries.push({ folder });
		seen.add(folder);
	}
	const start = Number(request.pageToken === "" ? "0" : request.pageToken);
	const end = start + (request.pageSize === 0 ? DEFAULT_PAGE : request.pageSize);
	const page = entries.slice(start, end);
	return {
		folders: page.flatMap((entry) => ("folder" in entry ? [entry.folder] : [])),
		objects: page.flatMap((entry) =>
			"object" in entry
				? [
						{
							key: entry.object.key,
							sizeBytes: BigInt(entry.object.size),
							lastModified: timestampFromMs(entry.object.modifiedMs),
						},
					]
				: [],
		),
		nextPageToken: end < entries.length ? String(end) : "",
	};
}

/** A bucket with the given objects: listing, links, deletion and the usage gauges of its gate. */
export function bucketApi(stored: StoredObject[], gauges?: { objects: number; sizeBytes: number }) {
	const api = new FakeApi();
	api.on(ConfigService, { getConfig: () => ({ bucketLinkLifetime: { seconds: 3600n } }) });
	api.on(ResourceService, {
		listBucketObjects: (request) => listPage(stored, request),
		getBucketObjectURL: (request) => ({
			url: `https://s3.test/${request.key}?signature=abc`,
			expiresAt: timestampFromMs(Date.now() + 3_600_000),
		}),
		deleteBucketObject: (request) => {
			const at = stored.findIndex((object) => object.key === request.key);
			if (at !== -1) stored.splice(at, 1);
			return {};
		},
	});
	api.on(ObservabilityService, {
		queryMetrics: (request) => {
			const metric = request.params?.metricName;
			const value = metric === BUCKET_METRICS.objects ? gauges?.objects : gauges?.sizeBytes;
			const isGauge = metric === BUCKET_METRICS.objects || metric === BUCKET_METRICS.sizeBytes;
			return {
				series:
					!isGauge || value === undefined
						? []
						: [{ resourceId: bucket.id, points: [{ timestamp: timestampFromMs(Date.now() - 60_000), value }] }],
			};
		},
		queryRequestMetrics: () => ({ buckets: [] }),
	});
	return api;
}

export const object = (key: string, size = 1000, modifiedMs = Date.now() - 3 * 3_600_000): StoredObject => ({
	key,
	size,
	modifiedMs,
});

function Sections({ canWrite }: { canWrite: boolean }) {
	const props = { resource: bucket, environmentId: "env-1", canWrite };
	return (
		<ThemeContext value={staticTheme}>
			<Toaster />
			<div style={{ width: 900 }}>
				<ObjectsSection {...props} />
				<UsageSection resource={bucket} environmentId="env-1" />
			</div>
		</ThemeContext>
	);
}

export async function renderSections(
	api: FakeApi,
	{ canWrite = true, query = "" }: { canWrite?: boolean; query?: string } = {},
) {
	return await renderApp(<Sections canWrite={canWrite} />, { api, route: `/bucket${query}` });
}
