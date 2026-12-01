import type { DescService, MessageShape } from "@bufbuild/protobuf";
import { Code, ConnectError, createRouterTransport, type ConnectRouter, type ServiceImpl } from "@connectrpc/connect";
import { TransportProvider } from "@connectrpc/connect-query";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach } from "vitest";
import { render } from "vitest-browser-react";

import "@/index.css";

/** A response the test releases on cue. */
export interface Held<T> {
	response: Promise<T>;
	release: (value: T) => void;
	fail: (error: ConnectError) => void;
}

type Requests<S extends DescService> = {
	[K in keyof S["method"]]: MessageShape<S["method"][K]["input"]>[];
};

/**
 * A typed fake of the API. `on` implements the methods of a service a scenario needs; an unimplemented
 * method answers Unimplemented. Every request is recorded in `requests`, and `hold` keeps a response
 * pending until the test releases it.
 */
export class FakeApi {
	readonly #services: ((router: ConnectRouter) => void)[] = [];
	readonly #pending: ((error: ConnectError) => void)[] = [];
	readonly #recorded = new Map<string, unknown[]>();

	on<S extends DescService>(service: S, implementation: Partial<ServiceImpl<S>>): this {
		const recorded = Object.fromEntries(
			Object.entries(implementation).map(([name, method]) => [
				name,
				(request: unknown, context: unknown) => {
					this.#record(service, name).push(request);
					return (method as (request: unknown, context: unknown) => unknown)(request, context);
				},
			]),
		);
		this.#services.push((router) => {
			router.service(service, recorded as Partial<ServiceImpl<S>>);
		});
		return this;
	}

	/** The requests a method received, in order. */
	requests<S extends DescService, K extends keyof Requests<S> & string>(service: S, method: K): Requests<S>[K] {
		return this.#record(service, method) as Requests<S>[K];
	}

	hold<T>(): Held<T> {
		let release!: (value: T) => void;
		let fail!: (error: ConnectError) => void;
		const response = new Promise<T>((resolve, reject) => {
			release = resolve;
			fail = reject;
		});
		response.catch(() => undefined);
		this.#pending.push(fail);
		return { response, release, fail };
	}

	/** Fails every response still held, so no request outlives its test. */
	releaseAll(): void {
		for (const fail of this.#pending.splice(0)) fail(new ConnectError("test finished", Code.Canceled));
	}

	transport() {
		return createRouterTransport((router) => {
			for (const register of this.#services) register(router);
		});
	}

	#record(service: DescService, method: string): unknown[] {
		const key = `${service.typeName}/${method}`;
		const requests = this.#recorded.get(key) ?? [];
		this.#recorded.set(key, requests);
		return requests;
	}
}

const open: { api: FakeApi; queryClient: QueryClient }[] = [];

afterEach(() => {
	for (const { api, queryClient } of open.splice(0)) {
		api.releaseAll();
		queryClient.clear();
	}
	localStorage.clear();
	sessionStorage.clear();
});

/**
 * Renders the real component under the app's providers: a fresh QueryClient, the Connect transport
 * backed by `api`, and a memory router at `route` for links. vitest-browser-react unmounts after each
 * test; the fixture then clears the cache and storage and fails any response still held.
 */
export async function renderApp(
	ui: ReactNode,
	{ api = new FakeApi(), route = "/" }: { api?: FakeApi; route?: string } = {},
) {
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	open.push({ api, queryClient });
	const router = createMemoryRouter([{ path: "*", element: ui }], { initialEntries: [route] });
	const screen = await render(
		<TransportProvider transport={api.transport()}>
			<QueryClientProvider client={queryClient}>
				<RouterProvider router={router} />
			</QueryClientProvider>
		</TransportProvider>,
	);
	return { ...screen, api, queryClient, router };
}
