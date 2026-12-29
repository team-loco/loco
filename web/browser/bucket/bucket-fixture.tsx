import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DeploymentSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";

import { BUCKET_METRICS } from "@/lib/bucket";

import { renderResource, resourceFixture } from "../resource/resource-fixture";

export const KEY_ID = "LCAKA1B2C3D4E5F60718";
export const REGION = "us-ca-1";
export const NAME = "uploads-3fa1";
export const ADDRESS = `https://${NAME}.s3.${REGION}.apps.example.test`;
export const ENDPOINT = `https://s3.${REGION}.apps.example.test`;

function maybeTimestamp(ms: number | undefined) {
	return ms === undefined ? undefined : timestampFromMs(ms);
}

/** A bucket named Uploads with one expiry rule, and the fake API a bucket page reads and writes. */
export function bucketFixture({
	scope = Scope.ADMIN,
	orgFull = false,
	stored = { sizeBytes: 3 * 2 ** 30, objects: 1200 },
	previousKeysExpireMs,
}: {
	scope?: Scope;
	/** Whether the organization stores its bucket storage limit or more, which pauses every bucket's uploads. */
	orgFull?: boolean;
	/** What its usage gauges read; none means no usage yet. */
	stored?: { sizeBytes: number; objects: number } | null;
	/** When the pair the last rotation replaced stops working; none means no rotation yet. */
	previousKeysExpireMs?: number;
} = {}) {
	const fixture = resourceFixture([REGION]);
	const { api, state } = fixture;
	state.deployments = [
		create(DeploymentSchema, {
			id: "dep-bucket",
			resourceId: "res-1",
			environmentId: "env-1",
			spec: { spec: { case: "bucket", value: { region: REGION } } },
		}),
	];
	state.resource = create(ResourceSchema, {
		id: "res-1",
		workspaceId: "ws-1",
		slug: "uploads",
		name: "Uploads",
		description: "Files people upload",
		type: ResourceType.BUCKET,
		createdAt: timestampFromMs(Date.now() - 20 * 86_400_000),
		domains: [
			{
				id: "dom-1",
				environmentId: "env-1",
				domain: `${NAME}.s3.${REGION}.apps.example.test`,
				bucketAddress: { endpoint: ENDPOINT, url: ADDRESS },
			},
		],
		environments: [
			{
				environmentId: "env-1",
				revision: 3n,
				spec: {
					spec: { case: "bucket", value: { region: REGION, expiryRules: [{ prefix: "tmp/", days: 7 }] } },
				},
			},
		],
		environmentStatuses: [
			{
				environmentId: "env-1",
				environmentSlug: "production",
				status: ResourceStatus.HEALTHY,
				regions: [{ region: REGION, deploymentId: "dep-bucket", servingDeploymentId: "dep-bucket" }],
			},
		],
	});
	const keys = { createdMs: Date.now() - 3 * 86_400_000, previousExpireMs: previousKeysExpireMs };
	// As the API does: the previous pair's expiry only while that pair still works.
	const workingPreviousExpiry = () =>
		keys.previousExpireMs !== undefined && keys.previousExpireMs > Date.now() ? keys.previousExpireMs : undefined;
	const outputs = [
		{ key: "S3_ENDPOINT", value: ENDPOINT, builtIn: true },
		{ key: "S3_REGION", value: REGION, builtIn: true },
		{ key: "S3_BUCKET", value: NAME, builtIn: true },
		{ key: "S3_FORCE_PATH_STYLE", value: "false", builtIn: true },
		{ key: "S3_ACCESS_KEY_ID", value: KEY_ID, builtIn: true },
		{ key: "S3_SECRET_ACCESS_KEY", value: "", builtIn: true, secret: true },
	];
	api.on(ResourceService, {
		getResource: () => ({ resource: state.resource }),
		listWorkspaceResources: () => ({ resources: [state.resource] }),
		// As for a caller with read on the bucket alone: every resource's outputs need read on the workspace.
		listResourceOutputs: (request) => {
			if (request.resourceId !== "res-1")
				throw new ConnectError("read on the workspace required", Code.PermissionDenied);
			return {
				resources: [
					{
						resourceId: "res-1",
						resourceSlug: "uploads",
						outputs,
						keysCreatedAt: timestampFromMs(keys.createdMs),
						previousKeysExpireAt: maybeTimestamp(workingPreviousExpiry()),
					},
				],
			};
		},
		updateResource: (request) => {
			if (request.name !== undefined) state.resource.name = request.name;
			if (request.description !== undefined) state.resource.description = request.description;
			const config = state.resource.environments[0]!;
			if (request.bucketExpiryRules !== undefined || request.bucketCorsRules !== undefined) {
				const current = config.spec!.spec;
				if (current.case !== "bucket") throw new Error("the fixture holds a bucket");
				config.spec = {
					...config.spec!,
					spec: {
						case: "bucket",
						value: {
							...current.value,
							expiryRules: request.bucketExpiryRules?.rules ?? current.value.expiryRules,
							corsRules: request.bucketCorsRules?.rules ?? current.value.corsRules,
						},
					},
				};
				config.revision += 1n;
			}
			return { resourceId: request.resourceId };
		},
		// As the API does: a bucket keeps one previous pair, so a rotation inside its grace must revoke the old keys.
		rotateBucketKeys: (request) => {
			const inGrace = workingPreviousExpiry() !== undefined;
			if (inGrace && !request.revokePrevious)
				throw new ConnectError("the keys the last rotation replaced still work", Code.FailedPrecondition);
			keys.createdMs = Date.now();
			keys.previousExpireMs = request.revokePrevious ? undefined : keys.createdMs + 86_400_000;
			return {};
		},
		revealBucketKeys: () => ({ accessKeyId: KEY_ID, secretAccessKey: "s3cr3t-value" }),
		deleteResource: () => ({}),
	});
	api.on(ConfigService, {
		getConfig: () => ({
			bucketCorsDefaults: {
				methods: ["GET", "HEAD", "PUT", "POST"],
				requestHeaders: ["*"],
				exposedHeaders: ["ETag"],
				maxAgeSeconds: 3600,
			},
		}),
	});
	api.on(ObservabilityService, {
		queryMetrics: (request) => {
			const metric = request.params?.metricName;
			const value = metric === BUCKET_METRICS.objects ? stored?.objects : stored?.sizeBytes;
			return {
				series:
					value === undefined
						? []
						: [{ resourceId: "res-1", points: [{ timestamp: timestampFromMs(Date.now() - 60_000), value }] }],
			};
		},
		queryRequestMetrics: () => ({ buckets: [] }),
	});
	api.on(OrgService, { getOrgLimits: () => ({ limits: { bucketWritesPaused: orgFull } }) });
	if (scope !== Scope.ADMIN)
		api.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope }] }) });
	/** The bucket's key state as the fake API holds it; a test changes it to change what the next call answers. */
	return Object.assign(fixture, { keys });
}

export type BucketFixture = ReturnType<typeof bucketFixture>;

export async function renderBucket(fixture: BucketFixture, query = "") {
	return await renderResource(fixture, query);
}
