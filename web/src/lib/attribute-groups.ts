const GROUP_TITLES: Record<string, string> = {
	http: "HTTP",
	url: "URL",
	server: "Server",
	client: "Client",
	network: "Network",
	net: "Network",
	rpc: "RPC",
	db: "Database",
	messaging: "Messaging",
	peer: "Peer",
	cache: "Cache",
};

export function attributeGroup(key: string): string {
	return GROUP_TITLES[key.split(".")[0] ?? ""] ?? "Other";
}

/** Groups attributes by their namespace, in the order each group first appears. */
export function attributeGroups(pairs: [string, string][]): [string, [string, string][]][] {
	const groups = new Map<string, [string, string][]>();
	for (const pair of pairs) {
		const title = attributeGroup(pair[0]);
		groups.set(title, [...(groups.get(title) ?? []), pair]);
	}
	return [...groups];
}
