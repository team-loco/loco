import { useQueries } from "@tanstack/react-query";
import { useTransport } from "@connectrpc/connect-query";

import { useDebounced } from "@/hooks/useDebounced";
import { workspaceResourcesOptions } from "@/hooks/workspace-resources";
import type { Draft } from "@/lib/drafts";
import { slug } from "@/lib/slug";

const TAKEN_DEBOUNCE_MS = 300;
const MAX_QUERY = 256;

export interface TakenKeys {
	ready: boolean;
	names: ReadonlySet<string>;
	slugs: ReadonlySet<string>;
	/** The name of the resource that holds a draft's name or slug, ignoring case in names. */
	holder: (draft: Draft) => string | null;
}

/**
 * The names and slugs of the workspace's resources and drafts that could clash with `candidates`,
 * leaving out resource `except`. The server finds the resources whose name or slug holds a
 * candidate or its slug, so a clash is found however many resources the workspace has.
 */
export function useTakenKeys(
	workspaceId: string,
	candidates: readonly string[],
	drafts: readonly Draft[] = [],
	except?: string,
): TakenKeys {
	const transport = useTransport();
	const wanted = [
		...new Set(
			candidates.flatMap((c) => [c.trim(), slug(c)]).flatMap((t) => (t === "" ? [] : [t.slice(0, MAX_QUERY)])),
		),
	];
	const settled = useDebounced(wanted.join("\n"), TAKEN_DEBOUNCE_MS);
	const terms = settled === "" ? [] : settled.split("\n");
	const queries = useQueries({
		queries: terms.map((term) => workspaceResourcesOptions(transport, workspaceId, term)),
	});
	const resources = queries
		.flatMap((q) => q.data?.resources ?? [])
		.filter((r, i, all) => r.id !== except && all.findIndex((other) => other.id === r.id) === i);
	return {
		ready: settled === wanted.join("\n") && queries.every((q) => !q.isPending),
		names: new Set([...resources.map((r) => r.name), ...drafts.map((d) => d.name)]),
		slugs: new Set([...resources.map((r) => r.slug), ...drafts.map((d) => d.slug)]),
		holder: (draft) =>
			resources.find((r) => r.slug === draft.slug || r.name.toLowerCase() === draft.name.toLowerCase())?.name ?? null,
	};
}
