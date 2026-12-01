import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ClusterAdminService } from "@gen/loco/cluster/v1/cluster_pb";
import type { FakeApi } from "../fixture";

const top = [1200, 800, 600, 500, 400, 300, 250, 200, 150, 100, 75, 50];
const stamp = () => timestampFromMs(Date.now());
export const capacityNode = (name: string) => ({
	name,
	ready: true,
	cpuMillicoresAllocatable: 8000n,
	memoryBytesAllocatable: 16n * 1024n ** 3n,
	cpuMillicoresRequested: 7000n,
	memoryBytesRequested: 14n * 1024n ** 3n,
	capacityReportedAt: stamp(),
	resourceCount: 100000,
});
export function capacityApi(api: FakeApi) {
	const consumer = (i: number, workspace = "") => ({
		id: workspace ? `res-${i}` : `ws-${i}`,
		name: workspace ? `Resource ${i}` : `Workspace ${String(i).padStart(4, "0")}`,
		kind: workspace ? "resource" : "workspace",
		orgId: "org-1",
		orgName: "Synthetic organization",
		orgLinkAvailable: true,
		workspaceId: "wks-1",
		resourceLinkAvailable: workspace !== "" && i === 0,
		cpuMillicores: BigInt(top[i] ?? 1),
		memoryBytes: BigInt(top[i] ?? 1) * 2n * 1024n ** 2n,
		resourceCount: 100,
	});
	api.on(ClusterAdminService, {
		listClusterNodes: (request) => {
			let names = Array.from({ length: 1000 }, (_, i) => `node-${String(i).padStart(4, "0")}`);
			if (request.query) names = names.filter((name) => name.includes(request.query));
			return {
				nodes: names.slice(request.page * 10, request.page * 10 + 10).map(capacityNode),
				totalCount: names.length,
				sample: { id: `sample:${request.clusterId}`, stale: request.clusterId === "cluster-1" },
			};
		},
		getNodeAllocations: (request) => {
			let indices = Array.from({ length: request.workspaceId ? 100 : 1000 }, (_, i) => i);
			if (request.remainderOnly) indices = indices.slice(12);
			if (request.query)
				indices = indices.filter((i) =>
					consumer(i, request.workspaceId).name.toLowerCase().includes(request.query.toLowerCase()),
				);
			return {
				node: capacityNode(request.node),
				sample: { id: request.sampleId, reportedAt: stamp(), stale: request.clusterId === "cluster-1" },
				top: top.map((_, i) => consumer(i, request.workspaceId)),
				remainder: { id: "other", name: "Other", kind: "other", cpuMillicores: 988n, memoryBytes: 1976n * 1024n ** 2n },
				system: request.workspaceId ? undefined : { id: "system", name: "System", kind: "system", cpuMillicores: 500n },
				consumers: indices
					.slice(request.page * 10, request.page * 10 + 10)
					.map((i) => consumer(i, request.workspaceId)),
				totalCount: indices.length,
				memory: request.memory,
				remainderOnly: request.remainderOnly,
				workspaceId: request.workspaceId,
				workspaceName: request.workspaceId,
			};
		},
	});
	return api;
}
