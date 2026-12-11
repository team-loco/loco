import { useQuery } from "@connectrpc/connect-query";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceOrder, type Resource } from "@gen/loco/resource/v1/resource_pb";

const MENU_SIZE = 200;
const EMPTY: Resource[] = [];

/**
 * The resources the open activity drawer names: the first page of the workspace's resources for the
 * resource filter, those of the listed deployments, and the one whose slug the address carries.
 */
export function useActivityResources({
	workspaceId,
	deploymentResourceIds,
	slug,
	enabled,
}: {
	workspaceId: string;
	deploymentResourceIds: readonly string[];
	slug: string;
	enabled: boolean;
}) {
	const on = enabled && workspaceId !== "";
	const menu = useQuery(
		listWorkspaceResources,
		{ workspaceId, pageSize: MENU_SIZE, orderBy: ResourceOrder.NAME },
		{ enabled: on },
	);
	const deployed = useQuery(
		listWorkspaceResources,
		{ workspaceId, resourceIds: [...deploymentResourceIds], pageSize: MENU_SIZE },
		{ enabled: on && deploymentResourceIds.length > 0 },
	);
	const named = useQuery(
		listWorkspaceResources,
		{ workspaceId, query: slug, pageSize: MENU_SIZE },
		{ enabled: on && slug !== "" },
	);
	const resources = new Map<string, Resource>();
	for (const list of [menu, deployed, named]) {
		for (const r of list.data?.resources ?? EMPTY) resources.set(r.id, r);
	}
	return {
		resources: [...resources.values()],
		menu: menu.data?.resources ?? EMPTY,
	};
}
