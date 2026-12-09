import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";

import { renderResource, resourceFixture } from "../resource/resource-fixture";

export const KEY_ID = "LCAKA1B2C3D4E5F60718";
export const REGION = "us-ca-1";
export const ENDPOINT = "https://uploads.apps.example.test";

/** A bucket named Uploads with one expiry rule, and the fake API a bucket page reads and writes. */
export function bucketFixture({ scope = Scope.ADMIN }: { scope?: Scope } = {}) {
	const fixture = resourceFixture([REGION]);
	const { api, state } = fixture;
	state.deployments = [];
	state.resource = create(ResourceSchema, {
		id: "res-1",
		workspaceId: "ws-1",
		slug: "uploads",
		name: "Uploads",
		description: "Files people upload",
		type: ResourceType.BUCKET,
		createdAt: timestampFromMs(Date.now() - 20 * 86_400_000),
		domains: [{ id: "dom-1", environmentId: "env-1", domain: "uploads.apps.example.test" }],
		environments: [
			{
				environmentId: "env-1",
				revision: 3n,
				spec: { spec: { case: "bucket", value: { region: REGION, expiryRules: [{ prefix: "tmp/", days: 7 }] } } },
			},
		],
		environmentStatuses: [{ environmentId: "env-1", environmentSlug: "production", status: ResourceStatus.HEALTHY }],
	});
	const outputs = [
		{ key: "S3_ENDPOINT", value: ENDPOINT, builtIn: true },
		{ key: "S3_REGION", value: REGION, builtIn: true },
		{ key: "S3_BUCKET", value: "uploads", builtIn: true },
		{ key: "S3_ACCESS_KEY_ID", value: KEY_ID, builtIn: true },
		{ key: "S3_SECRET_ACCESS_KEY", value: "", builtIn: true, secret: true },
	];
	api.on(ResourceService, {
		getResource: () => ({ resource: state.resource }),
		listWorkspaceResources: () => ({ resources: [state.resource] }),
		listResourceOutputs: () => ({
			resources: [
				{
					resourceId: "res-1",
					resourceSlug: "uploads",
					outputs,
					keysCreatedAt: timestampFromMs(Date.now() - 3 * 86_400_000),
				},
			],
		}),
		updateResource: (request) => {
			if (request.name !== undefined) state.resource.name = request.name;
			if (request.description !== undefined) state.resource.description = request.description;
			const config = state.resource.environments[0]!;
			if (request.bucketExpiryRules !== undefined) {
				const current = config.spec!.spec;
				if (current.case !== "bucket") throw new Error("the fixture holds a bucket");
				config.spec = {
					...config.spec!,
					spec: { case: "bucket", value: { ...current.value, expiryRules: request.bucketExpiryRules.rules } },
				};
				config.revision += 1n;
			}
			return { resourceId: request.resourceId };
		},
		rotateBucketKeys: () => ({}),
		revealBucketKeys: () => ({ accessKeyId: KEY_ID, secretAccessKey: "s3cr3t-value" }),
		deleteResource: () => ({}),
	});
	if (scope !== Scope.ADMIN)
		api.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope }] }) });
	return fixture;
}

export type BucketFixture = ReturnType<typeof bucketFixture>;

export async function renderBucket(fixture: BucketFixture, query = "") {
	return await renderResource(fixture, query);
}
