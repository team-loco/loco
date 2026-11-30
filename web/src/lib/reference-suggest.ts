function normalize(text: string): string {
	return text.toLowerCase().replace(/[^a-z0-9]/g, "");
}

/** The groups narrowed to the items whose name or variable key contains query, ignoring case and punctuation. */
export function matchingGroups<T extends { name: string; key: string }>(
	groups: { title: string; items: T[] }[],
	query: string,
): { title: string; items: T[] }[] {
	const wanted = normalize(query);
	return groups
		.map((group) => ({
			...group,
			items: group.items.filter(
				(item) => normalize(item.name).includes(wanted) || normalize(item.key).includes(wanted),
			),
		}))
		.filter((group) => group.items.length > 0);
}

export interface TypedQuery {
	/** Where the typed word starts; a pick replaces the value from here to the cursor. */
	start: number;
	query: string;
	/** Whether the word starts a reference with `$`, which lists every option. */
	explicit: boolean;
}

/** The word typed before the cursor in a value, read as a search for a reference. */
export function valueQuery(value: string, cursor: number): TypedQuery {
	const before = value.slice(0, cursor);
	const open = /\$(\{\{?\s*[-a-zA-Z0-9_.]*)?$/.exec(before);
	if (open !== null) return { start: open.index, query: open[1]?.replace(/^\{\{?\s*/, "") ?? "", explicit: true };
	const start = Math.max(...[" ", "\t", "=", "}"].map((c) => before.lastIndexOf(c) + 1));
	return { start, query: before.slice(start), explicit: false };
}

/**
 * Whether typing opens the reference list: a started reference always does, a plain word does once it
 * has minLength letters or digits and something matches it.
 */
export function shouldSuggest(
	typed: TypedQuery,
	groups: { title: string; items: { name: string; key: string }[] }[],
	minLength: number,
): boolean {
	if (typed.explicit) return true;
	const longEnough = normalize(typed.query).length >= minLength;
	return longEnough && matchingGroups(groups, typed.query).length > 0;
}
