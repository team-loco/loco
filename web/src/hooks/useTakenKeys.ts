import { useQuery } from "@tanstack/react-query";
import { useTransport } from "@connectrpc/connect-query";

import { resourcesBySlugOptions } from "@/hooks/workspace-resources";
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
 * resource `except`, plus the names and slugs of `drafts`. A candidate costs one lookup of the
 * resource holding its slug, so the check does not depend on how many resources the workspace has;
 * the first candidate is looked up alone and the rest only when it is taken.
 */
export function useTakenKeys(
	workspaceId: string,
	candidates: readonly string[],
	drafts: readonly Draft[] = [],
	except?: string,
): TakenKeys {
	const transport = useTransport();
	const draftSlugs = new Set(drafts.map((d) => d.slug));
	const slugs = [...new Set(candidates.map(slug).filter((s) => s !== "" && !draftSlugs.has(s)))];
	const lookup = useQuery(resourcesBySlugOptions(transport, workspaceId, slugs, TAKEN_DEBOUNCE_MS));
	const resources = (lookup.data ?? []).filter((r) => r.id !== except);
	const failed = lookup.isError;
	const checked = slugs.length === 0 || !lookup.isPending;
	return {
		ready: !failed && checked,
		problem: failed ? "Couldn't check whether this name is taken" : null,
		names: new Set([...resources.map((r) => r.name), ...drafts.map((d) => d.name)]),
		slugs: new Set([...resources.map((r) => r.slug), ...drafts.map((d) => d.slug)]),
		holder: (draft) =>
			resources.find((r) => r.slug === draft.slug || r.name.toLowerCase() === draft.name.toLowerCase())?.name ?? null,
	};
}
