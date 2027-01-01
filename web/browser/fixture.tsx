import { followRouter } from "@/lib/lazy-pages";
import { MUTATION_DEFAULTS, shareRecentAnswers } from "@/lib/query-policy";
import { type DescService, type MessageInitShape, type MessageShape } from "@bufbuild/protobuf";
import {
	Code,
	ConnectError,
	createRouterTransport,
	type Interceptor,
	type ServiceImpl,
	type Transport,
} from "@connectrpc/connect";
import { TransportProvider } from "@connectrpc/connect-query";
import { UserService } from "@gen/loco/user/v1/user_pb";
import {
	type AccountPreferencesSchema,
	ColorMode,
	ColorTheme,
	type DashboardWidget,
	type WorkspacePreferences,
} from "@gen/loco/user/v1/preferences_pb";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { NuqsAdapter } from "nuqs/adapters/react-router/v8";
import type { ReactNode } from "react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { beforeEach, onTestFinished, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { cleanup, render } from "vitest-browser-react";

import "@/index.css";
import { AuthProvider } from "@/auth/AuthProvider";
import { ProtectedLayout } from "@/components/layout/ProtectedLayout";
import { Toaster } from "@/components/design/Sonner";
import { AccountPreferencesContext, useLoadAccountPreferences } from "@/lib/preferences";
import { ThemeProvider } from "@/lib/ThemeProvider";
import type { ThemeContextType } from "@/lib/theme-context";

import { defaultLayout, widgetDefaults } from "./widget-defaults";

/** Fixed theme for tests that render outside the authenticated console. */
export const staticTheme: ThemeContextType = {
	theme: "light",
	mode: "light",
	color: "loco",
	setMode: () => undefined,
	setColor: () => undefined,
};

/** Loads and shares the fake API's account preferences for tests that render outside the authenticated console. */
export function SignedInPreferences({ children }: { children: ReactNode }) {
	return <AccountPreferencesContext value={useLoadAccountPreferences(true)}>{children}</AccountPreferencesContext>;
}

/** Holds the page's intervals until the test advances them with vi.advanceTimersByTimeAsync. */
export function holdIntervals() {
	vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
}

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
	readonly #unreachable = new Set<string>();
	readonly #lostReplies = new Map<string, number>();
	/** What the signed-in person saved: UpdatePreferences adds to it and GetPreferences returns it. */
	readonly preferences: {
		account: MessageInitShape<typeof AccountPreferencesSchema>;
		workspaces: Map<string, WorkspacePreferences>;
		/** The layouts saved by environment; an environment without one has the default layout. */
		dashboards: Map<string, DashboardWidget[]>;
		/** Whether organizations share the installation, which decides the widgets it has. */
		multiTenant: boolean;
	} = {
		account: { colorMode: ColorMode.SYSTEM, colorTheme: ColorTheme.LOCO },
		workspaces: new Map(),
		dashboards: new Map(),
		multiTenant: false,
	};

	constructor() {
		this.on(UserService, {
			getPreferences: ({ workspaceId, environmentId }) => ({
				account: this.preferences.account,
				workspace: workspaceId === "" ? undefined : (this.preferences.workspaces.get(workspaceId) ?? {}),
				environment:
					environmentId === ""
						? undefined
						: {
								dashboard: {
									widgets:
										this.preferences.dashboards.get(environmentId) ?? defaultLayout(this.preferences.multiTenant),
								},
							},
				widgetDefaults: environmentId === "" ? [] : widgetDefaults(this.preferences.multiTenant),
			}),
			updatePreferences: ({ account, workspaceId, workspace, environmentId, environment, resetDashboard }) => {
				const layout = environment?.dashboard;
				if (layout !== undefined) this.preferences.dashboards.set(environmentId, layout.widgets);
				if (resetDashboard) this.preferences.dashboards.delete(environmentId);
				this.preferences.account = { ...this.preferences.account, ...account };
				if (workspace !== undefined) {
					this.preferences.workspaces.set(workspaceId, {
						...this.preferences.workspaces.get(workspaceId),
						...workspace,
					});
				}
				return {};
			},
		});
	}

	on<S extends DescService>(service: S, implementation: Partial<ServiceImpl<S>>): this {
		this.#implementations.set(service, { ...this.#implementations.get(service), ...implementation });
		return this;
	}

	/** Makes a method's requests fail the way a dropped connection does: the request is recorded and no answer arrives. */
	unreachable<S extends DescService>(service: S, method: keyof Requests<S> & string): this {
		this.#unreachable.add(`${service.typeName}/${method}`);
		return this;
	}

	/** The next `times` requests of a method run on the server, then fail the way a dropped connection does: the reply is lost. */
	loseReplies<S extends DescService>(service: S, method: keyof Requests<S> & string, times = 1): this {
		this.#lostReplies.set(`${service.typeName}/${method}`, times);
		return this;
	}

	/** The requests a method received, in order. */
	requests<S extends DescService, K extends keyof Requests<S> & string>(service: S, method: K): Requests<S>[K] {
		return this.#calls(service.typeName, method) as Requests<S>[K];
	}

	/** Every observed service/method, including calls without an implementation. */
	allRequests(): ReadonlyMap<string, readonly unknown[]> {
		return this.#recorded;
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
			if (this.#unreachable.has(`${request.service.typeName}/${request.method.localName}`)) {
				throw ConnectError.from(new TypeError("Failed to fetch"));
			}
			const name = `${request.service.typeName}/${request.method.localName}`;
			const response = await next(request);
			const lost = this.#lostReplies.get(name) ?? 0;
			if (lost > 0) {
				this.#lostReplies.set(name, lost - 1);
				throw ConnectError.from(new TypeError("Failed to fetch"));
			}
			return response;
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

beforeEach(() => {
	// Finish callbacks run in reverse order: reset browser state after every consumer has cleaned up.
	onTestFinished(async () => {
		localStorage.clear();
		sessionStorage.clear();
		history.replaceState(null, "", location.pathname);
		// nuqs drops its queued address writes on popstate; one queued by a finished test would reach the next.
		window.dispatchEvent(new PopStateEvent("popstate"));
		// The next test would render under the pointer and open whatever tooltip is there.
		await userEvent.pointer({ coords: { x: 0, y: 0 } });
	});
});

// The app's NuqsAdapter defaults (src/App.tsx).
const NUQS_DEFAULTS = { shallow: false, history: "push" } as const;

/**
 * Renders the real component under the app's providers: a fresh QueryClient, the Connect transport backed
 * by `api`, a memory router at the URL `route` with the component mounted at the route pattern `path`
 * (so `useParams` reads it), and the nuqs adapter. The pathname and query string are mirrored into
 * browser history so URL-aware hooks see the same address as the memory router. When the test ends the component unmounts first, then
 * responses still held fail and the query cache clears.
 */
export async function renderApp(
	ui: ReactNode,
	{
		api = new FakeApi(),
		route = "/",
		path = "*",
	}: { api?: FakeApi; route?: string; path?: string | readonly string[] } = {},
) {
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: MUTATION_DEFAULTS } });
	shareRecentAnswers(queryClient);
	onTestFinished(async () => {
		await cleanup();
		api.releaseAll();
		queryClient.clear();
	});
	const url = new URL(route, location.origin);
	history.replaceState(null, "", `${location.pathname}${url.search}${url.hash}`);
	const router = createMemoryRouter(
		(typeof path === "string" ? [path] : path).map((pattern) => ({
			path: pattern,
			element: <NuqsAdapter defaultOptions={NUQS_DEFAULTS}>{ui}</NuqsAdapter>,
		})),
		{
			initialEntries: [route],
		},
	);
	followRouter(router);
	// A memory router does not write browser history; nuqs reads and observes that URL.
	const unsubscribe = router.subscribe(({ location: next }) => {
		const address = next.pathname + next.search + next.hash;
		if (location.pathname + location.search + location.hash !== address) history.replaceState(null, "", address);
	});
	const onPopState = () => {
		void router.navigate(
			{ pathname: location.pathname, search: location.search, hash: location.hash },
			{ replace: true },
		);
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

/** Opens one group of a resource's settings from the left menu. */
export async function openGroup(name: string) {
	await page
		.getByRole("navigation", { name: "Settings groups", exact: true })
		.getByRole("button", { name: new RegExp(`^${name}`) })
		.click();
}
