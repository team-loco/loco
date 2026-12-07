/** The part of a replica's name that tells it apart from its siblings. */
export function shortName(replica: string): string {
	return replica.split("-").at(-1) ?? replica;
}
