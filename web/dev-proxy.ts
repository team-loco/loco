interface ProxyConfig {
	upstream: string;
	key: string;
}

export function stagingProxy(config: ProxyConfig) {
	return async (request: Request, server: Bun.Server<undefined>): Promise<Response> => {
		const url = new URL(request.url);
		const origin = request.headers.get("origin");
		const sameOriginFetch = request.headers.get("sec-fetch-site") === "same-origin";
		const allowedOrigin = origin === null ? sameOriginFetch : origin === server.url.origin;
		if (url.origin !== server.url.origin || !allowedOrigin) return new Response("Forbidden origin", { status: 403 });
		const headers = new Headers(request.headers);
		headers.set("authorization", `Bearer ${config.key}`);
		headers.delete("cookie");
		const path = url.pathname.slice("/api".length) + url.search;
		const response = await fetch(`${config.upstream}${path}`, {
			method: request.method,
			headers,
			body: request.body,
			redirect: "manual",
			decompress: false,
			signal: request.signal,
		});
		const proxied = new Response(response.body, response);
		proxied.headers.delete("set-cookie");
		return proxied;
	};
}
