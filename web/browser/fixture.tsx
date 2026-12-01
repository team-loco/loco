import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { getScopes } from "@gen/loco/token/v1/token-TokenService_connectquery";
import { listEnvironments } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { SHARED_STALE_MS } from "@/lib/query-policy";
import type { DescService, MessageShape } from "@bufbuild/protobuf";
import {
	Code,
	ConnectError,
	createRouterTransport,
	type Interceptor,
	type ServiceImpl,
	type Transport,
} from "@connectrpc/connect";
import { createConnectQueryKey, TransportProvider } from "@connectrpc/connect-query";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { NuqsAdapter } from "nuqs/adapters/react-router/v8";
import type { ReactNode } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, onTestFinished } from "vitest";
import { cleanup, render } from "vitest-browser-react";

import "@/index.css";
import { AuthProvider } from "@/auth/AuthProvider";
import { ProtectedLayout } from "@/components/layout/ProtectedLayout";
import { Toaster } from "@/components/design/Sonner";
import { ThemeProvider } from "@/lib/ThemeProvider";
import type { ThemeContextType } from "@/lib/theme-context";

/** Fixed theme for tests that render outside the authenticated console. */
export const staticTheme: ThemeContextType = {
	theme: "light",
	mode: "light",
	color: "loco",
	setMode: () => undefined,
	setColor: () => undefined,
};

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
 * A typed fake of the API. `on` implements the methods of a service a scenario needs; calling `on` for the
 * same service again adds to it. A method nobody implemented answers Unimplemented. Call `on` before
 * `renderApp`: the transport is built from what is implemented then. `requests` lists every call a method
 * received, implemented or not, and `hold` keeps a response pending until the test releases it.
 */
export class FakeApi {
	readonly #implementations = new Map<DescService, Partial<ServiceImpl<DescService>>>();
	readonly #pending: ((error: ConnectError) => void)[] = [];
	readonly #recorded = new Map<string, unknown[]>();

	on<S extends DescService>(service: S, implementation: Partial<ServiceImpl<S>>): this {
		this.#implementations.set(service, { ...this.#implementations.get(service), ...implementation });
		return this;
	}

	/** The requests a method received, in order. */
	requests<S extends DescService, K extends keyof Requests<S> & string>(service: S, method: K): Requests<S>[K] {
		return this.#calls(service.typeName, method) as Requests<S>[K];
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

	transport(): Transport {
		const record: Interceptor = (next) => async (request) => {
			const calls = this.#calls(request.service.typeName, request.method.localName);
			if (request.stream) {
				const messages = request.message;
				request = {
					...request,
					message: (async function* () {
						for await (const message of messages) {
							calls.push(message);
							yield message;
						}
					})(),
				};
			} else calls.push(request.message);
			return await next(request);
		};
		return createRouterTransport(
			(router) => {
				for (const [service, implementation] of this.#implementations) router.service(service, implementation);
			},
			{ transport: { interceptors: [record] } },
		);
	}

	#calls(service: string, method: string): unknown[] {
		const key = `${service}/${method}`;
		const calls = this.#recorded.get(key) ?? [];
		this.#recorded.set(key, calls);
		return calls;
	}
}

afterEach(() => {
	localStorage.clear();
	sessionStorage.clear();
	history.replaceState(null, "", location.pathname);
});

// The app's NuqsAdapter defaults (src/App.tsx).
const NUQS_DEFAULTS = { shallow: false, history: "push" } as const;

/**
 * Renders the real component under the app's providers: a fresh QueryClient, the Connect transport backed
 * by `api`, a memory router at the URL `route` with the component mounted at the route pattern `path`
 * (so `useParams` reads it), and the nuqs adapter. nuqs reads the browser's own URL, so the query string of
 * `route` is also set on it. When the test ends the component unmounts first, then
 * responses still held fail and the query cache clears.
 */
export async function renderApp(
	ui: ReactNode,
	{ api = new FakeApi(), route = "/", path = "*" }: { api?: FakeApi; route?: string; path?: string } = {},
) {
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	// Match App.tsx: consumers mounting as a page loads share these recent answers.
	const sharedKeys = [
		createConnectQueryKey({ schema: getConfig, cardinality: undefined }),
		createConnectQueryKey({ schema: getScopes, cardinality: undefined }),
		createConnectQueryKey({ schema: listEnvironments, cardinality: undefined }),
	];
	for (const key of sharedKeys) queryClient.setQueryDefaults(key, { staleTime: SHARED_STALE_MS });
	onTestFinished(async () => {
		await cleanup();
		api.releaseAll();
		queryClient.clear();
	});
	const url = new URL(route, location.origin);
	history.replaceState(null, "", `${location.pathname}${url.search}${url.hash}`);
	const router = createMemoryRouter(
		[{ path, element: <NuqsAdapter defaultOptions={NUQS_DEFAULTS}>{ui}</NuqsAdapter> }],
		{
			initialEntries: [route],
		},
	);
	// A memory router does not write browser history; nuqs reads and observes that URL.
	const unsubscribe = router.subscribe(({ location: next }) => {
		if (location.search !== next.search) history.replaceState(null, "", `${location.pathname}${next.search}`);
	});
	const onPopState = () => {
		void router.navigate({ search: location.search }, { replace: true });
	};
	window.addEventListener("popstate", onPopState);
	onTestFinished(() => {
		unsubscribe();
		window.removeEventListener("popstate", onPopState);
	});
	const screen = await render(
		<TransportProvider transport={api.transport()}>
			<QueryClientProvider client={queryClient}>
				<RouterProvider router={router} />
			</QueryClientProvider>
		</TransportProvider>,
	);
	return { ...screen, api, queryClient, router };
}

/** The authenticated console shell, including its production access checks and page commands. */
export async function renderConsole(ui: ReactNode, options: Parameters<typeof renderApp>[1] = {}) {
	return await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<Toaster />
				<ProtectedLayout>{ui}</ProtectedLayout>
			</ThemeProvider>
		</AuthProvider>,
		options,
	);
}
