import { useQueries } from "@tanstack/react-query";
import { useTransport } from "@connectrpc/connect-query";

import { useDebounced } from "@/hooks/useDebounced";
import { resourceBySlugOptions } from "@/hooks/workspace-resources";
import type { Draft } from "@/lib/drafts";
import { slug } from "@/lib/slug";

const TAKEN_DEBOUNCE_MS = 300;

export interface TakenKeys {
	/** True once every candidate has been checked, with no check failed. */
	ready: boolean;
	/** Set when a check failed, so a clash can't be ruled out. */
	problem: string | null;
	names: ReadonlySet<string>;
	slugs: ReadonlySet<string>;
	/** The name of the resource that holds a draft's name or slug, ignoring case in names. */
	holder: (draft: Draft) => string | null;
}

/**
 * The names and slugs of the workspace's resources that clash with `candidates`, leaving out
 * resource `except`, plus the names and slugs of `drafts`. Each candidate costs one lookup of the
 * resource holding its slug, so the check does not depend on how many resources the workspace has.
 */
export function useTakenKeys(
	workspaceId: string,
	candidates: readonly string[],
	drafts: readonly Draft[] = [],
	except?: string,
): TakenKeys {
	const transport = useTransport();
	const wanted = [...new Set(candidates.map(slug).filter((s) => s !== ""))].join("\n");
	const settled = useDebounced(wanted, TAKEN_DEBOUNCE_MS);
	const slugs = settled === "" ? [] : settled.split("\n");
	const lookups = useQueries({ queries: slugs.map((s) => resourceBySlugOptions(transport, workspaceId, s)) });
	const resources = lookups.flatMap((q) => (q.data == null || q.data.id === except ? [] : [q.data]));
	const failed = lookups.some((q) => q.isError);
	return {
		ready: settled === wanted && !failed && lookups.every((q) => !q.isPending),
		problem: failed ? "Couldn't check whether this name is taken" : null,
		names: new Set([...resources.map((r) => r.name), ...drafts.map((d) => d.name)]),
		slugs: new Set([...resources.map((r) => r.slug), ...drafts.map((d) => d.slug)]),
		holder: (draft) =>
			resources.find((r) => r.slug === draft.slug || r.name.toLowerCase() === draft.name.toLowerCase())?.name ?? null,
	};
}
