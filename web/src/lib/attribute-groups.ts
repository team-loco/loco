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
	const namespace = key.split(".")[0] ?? "";
	return Object.hasOwn(GROUP_TITLES, namespace) ? GROUP_TITLES[namespace]! : "Other";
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
