import { keepPreviousData, useQuery } from "@tanstack/react-query";

import { useHeldError } from "@/hooks/useHeldError";

import type { MapSize } from "./geometry";
import { publicIds, type Graph } from "./graph";

/**
 * Where the graph's boxes and lines go. It is worked out again only when the set of boxes or lines changes, and the
 * layout library is loaded with the first one.
 */
export function useMapLayout(graph: Graph | undefined, size: MapSize, environmentId: string) {
	const open = new Set(publicIds(graph?.nodes ?? [], environmentId));
	const boxes = (
		graph?.nodes.map(({ id, resource }) => ({ id, name: resource.name, public: open.has(id) })) ?? []
	).toSorted((a, b) => a.id.localeCompare(b.id));
	const links = (graph?.edges.map(({ from, to }) => ({ from, to })) ?? []).toSorted(
		(a, b) => a.from.localeCompare(b.from) || a.to.localeCompare(b.to),
	);
	const query = useQuery({
		queryKey: ["service-map-layout", size, boxes, links],
		queryFn: async () => {
			const { layoutMap } = await import("./layout");
			return layoutMap(boxes, links, size);
		},
		enabled: graph !== undefined,
		placeholderData: keepPreviousData,
		staleTime: Number.POSITIVE_INFINITY,
		networkMode: "always",
	});
	const error = useHeldError(query.error, query.isFetching);
	return { layout: query.data, error, retry: query.refetch };
}
