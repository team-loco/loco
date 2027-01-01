import { Code, ConnectError } from "@connectrpc/connect";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { EventSchema, EventService } from "@gen/loco/event/v1/event_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { WebhookService } from "@gen/loco/webhook/v1/webhook_pb";
import { Route, Routes } from "react-router";
import { onlineManager } from "@tanstack/react-query";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { Observability } from "@/pages/Observability";
import { useEnvironmentInUrl } from "@/hooks/useEnvironment";
import { Webhooks } from "@/pages/Webhooks";
import { NEW_ROWS_CHECK_MS } from "@/hooks/useNewRows";
import { holdIntervals, renderConsole } from "../fixture";
import { base, events, eventsApi, message } from "./activity-fixture";

function RoutedPages() {
	useEnvironmentInUrl();
	return (
		<Routes>
			<Route path="observability" element={<Observability />} />
			<Route path="webhooks" element={<Webhooks />} />
		</Routes>
	);
}

async function setup(api = eventsApi(), query = "&live=0") {
	await page.viewport(1280, 900);
	return await renderConsole(<RoutedPages />, {
		api,
		route: `${base}/observability?env=production&view=events${query}`,
		path: "/org/:orgId/wks/:workspaceId/*",
	});
}
const viewChecks = (api: ReturnType<typeof eventsApi>) =>
	api.requests(EventService, "listEvents").filter((r) => r.followCursor !== "" && r.types.length === 0);
const pageReads = (api: ReturnType<typeof eventsApi>) =>
	api.requests(EventService, "listEvents").filter((r) => r.followCursor === "" && r.pageSize === 25);
const region = () => page.getByRole("region", { name: "Events", exact: true });
const degraded = () => region().getByRole("row", { name: "Degraded in us-ca-1", exact: true });
const drawer = () => page.getByRole("dialog", { name: "Degraded in us-ca-1", exact: true });

test("events stay ungrouped, expose messages and link deployment attributes to the right environment", async () => {
	await setup();
	await expect.element(degraded()).toHaveLength(2);
	await expect.element(region().getByRole("columnheader", { name: "Time", exact: true })).toBeVisible();
	await expect.element(region().getByRole("columnheader", { name: "Count", exact: true })).not.toBeInTheDocument();
	await expect.element(region().getByText("deployment 8d7c6b5a", { exact: true })).toHaveLength(2);
	for (const name of ["Deploy ready in us-ca-1", "Deploy failed in us-ca-1"])
		await expect.element(region().getByRole("row", { name, exact: true })).toBeVisible();
	await expect
		.element(
			region()
				.getByText("The service ran out of memory. Increase its memory limit or reduce memory usage.", { exact: true })
				.first(),
		)
		.toBeVisible();
	await region().getByRole("row", { name: "Deploy ready in us-ca-1", exact: true }).click();
	const ready = page.getByRole("dialog", { name: "Deploy ready in us-ca-1", exact: true });
	await expect
		.element(ready.getByRole("region", { name: "Attributes" }).getByRole("link", { name: "8d7c6b5a", exact: true }))
		.toHaveAttribute("href", `${base}/resource/res-1?env=production`);
	await ready.getByRole("button", { name: "Close event", exact: true }).click();
	await expect.element(ready).not.toBeInTheDocument();
});

test("lists the deploy cancel and job run events recorded with the environment", async () => {
	const titles = {
		"deployment.canceled": "Deploy canceled",
		"job.run.failed": "Job run failed in us-ca-1",
		"job.run.missed": "Job run missed in us-ca-1",
	};
	const recorded = Object.entries(titles).map(([type, title], i) =>
		create(EventSchema, {
			id: `recorded-${i}`,
			seq: BigInt(20 - i),
			type,
			title,
			orgId: "org-1",
			workspaceId: "wks-1",
			resourceId: "res-1",
			resourceSlug: "web",
			environmentId: "env-1",
			producer: { type: "agent" },
			occurredAt: timestampFromMs(Date.now() - (i + 1) * 60000),
			severity: "normal",
		}),
	);
	const api = eventsApi().on(EventService, {
		listEvents: ({ types }) => {
			const listed = recorded.filter((event) => types.length === 0 || types.includes(event.type));
			return { events: listed, totalCount: listed.length, followCursor: "cursor-1" };
		},
	});
	await setup(api, "");
	for (const name of Object.values(titles))
		await expect.element(region().getByRole("row", { name, exact: true })).toBeVisible();
	const lists = api.requests(EventService, "listEvents").filter((request) => request.followCursor === "");
	expect(lists.map((request) => request.types)).toEqual(lists.map(() => []));
	// The shell's deploy toasts check their own types beside the view's check.
	await expect
		.poll(() => api.requests(EventService, "listEvents").some((r) => r.followCursor !== "" && r.types.length === 0))
		.toBe(true);
});

test("warning filters send their filter and drawer keys select adjacent events", async () => {
	const { api, router } = await setup();
	await region()
		.getByRole("button", { name: /^Warnings/ })
		.click();
	await expect
		.poll(() => api.requests(EventService, "listEvents").some((r) => r.filter?.severities.join() === "warning"))
		.toBe(true);
	await expect.element(degraded()).toHaveLength(2);
	expect(api.requests(EventService, "listEvents").at(-1)).toMatchObject({
		resourceIds: [],
		filter: { severities: ["warning"] },
	});
	await expect
		.element(region().getByRole("row", { name: "Deploy failed in us-ca-1", exact: true }))
		.not.toBeInTheDocument();
	await degraded().first().click();
	const attributes = drawer().getByRole("region", { name: "Attributes" });
	for (const text of ["production", "Cluster agent", "restarting"])
		await expect.element(attributes).toMatchTextContent(text);
	await expect.element(attributes.getByRole("link")).toHaveLength(1);
	for (const key of ["environmentId", "environment_id"])
		await expect.element(attributes.getByText(key, { exact: true })).not.toBeInTheDocument();
	for (const name of ["Only events with producer agent", "Only events with reason restarting"])
		await expect.element(drawer().getByRole("button", { name, exact: true })).toBeVisible();
	const first = new URLSearchParams(router.state.location.search).get("event");
	await userEvent.keyboard("{ArrowDown}");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("event")).not.toBe(first);
	await userEvent.keyboard("{ArrowUp}");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("event")).toBe(first);
	await expect.element(drawer().getByRole("button", { name: "Newer event", exact: true })).toBeDisabled();
});

test("long diagnostics wrap, raw events scroll, clipboard actions preserve data and Escape closes menu first", async () => {
	await setup();
	await degraded().first().click();
	const raw = drawer().getByRole("region", { name: "Raw event" });
	await expect.element(raw).toMatchTextContent('"producer"');
	await expect.element(raw).toMatchTextContent('"type": "agent"');
	expect(raw.element().querySelector("pre")!.scrollWidth).toBeGreaterThan(
		raw.element().querySelector("pre")!.clientWidth,
	);
	await expect.element(raw.getByRole("button", { name: "Wrap lines" })).not.toBeInTheDocument();
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	await drawer().getByRole("button", { name: "Copy message", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(message);
	await expect.element(drawer().getByRole("button", { name: "Copied", exact: true })).toBeVisible();
	const diagnostic = drawer().element().querySelector("[data-slot=code-block] pre")!;
	expect(diagnostic.scrollWidth).toBeLessThanOrEqual(diagnostic.clientWidth);
	const subscribe = drawer().getByRole("link", { name: "Subscribe", exact: true });
	const href = new URL(subscribe.element().getAttribute("href")!, location.origin);
	expect(href.pathname).toBe(`${base}/webhooks`);
	expect(Object.fromEntries(href.searchParams)).toEqual({ new: "1", types: "resource.degraded" });
	await drawer().getByRole("button", { name: "Event actions", exact: true }).click();
	for (const name of ["Logs around this event", "Metrics around this event"])
		await expect.element(page.getByRole("menuitem", { name, exact: true })).toBeVisible();
	await expect
		.element(page.getByRole("menuitem", { name: "Open resource", exact: true }))
		.toHaveAttribute("href", `${base}/resource/res-1`);
	const audit = new URL(
		page.getByRole("menuitem", { name: "Open in audit log", exact: true }).element().getAttribute("href")!,
		location.origin,
	);
	expect(audit.searchParams.get("request")).toBe("req-events-ui");
	await page.getByRole("menuitem", { name: "Copy as JSON", exact: true }).click();
	expect(copy.mock.lastCall![0]).toContain('"request_id": "req-events-ui"');
	await expect.element(page.getByRole("menu")).not.toBeInTheDocument();
	await drawer().getByRole("button", { name: "Event actions", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("menu")).not.toBeInTheDocument();
	await expect.element(drawer()).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(drawer()).not.toBeInTheDocument();
	copy.mockRestore();
});

test("attribute filtering closes the drawer, lists the value as a filter and clears it", async () => {
	const { api } = await setup();
	await degraded().first().click();
	await drawer().getByRole("button", { name: "Only events with region us-ca-1", exact: true }).click();
	await expect.element(drawer()).not.toBeInTheDocument();
	await expect
		.poll(() => api.requests(EventService, "listEvents").some((r) => r.filter?.regions.join() === "us-ca-1"))
		.toBe(true);
	await page.getByRole("button", { name: "Clear region filter", exact: true }).click();
	await expect.poll(() => api.requests(EventService, "listEvents").at(-1)?.filter?.regions.length).toBe(0);
});

test("choosing facet values filters by any of them and keeps other keys", async () => {
	const { api } = await setup();
	const lastFilter = () => api.requests(EventService, "listEvents").findLast((r) => r.filter !== undefined)?.filter;
	await page.getByRole("button", { name: "Region", exact: true }).click();
	await page.getByRole("option", { name: /^us-ca-1/ }).click();
	await page.getByRole("option", { name: /^us-va-1/ }).click();
	await userEvent.keyboard("{Escape}");
	await page.getByRole("button", { name: "Reason", exact: true }).click();
	await page.getByRole("option", { name: /^restarting/ }).click();
	await userEvent.keyboard("{Escape}");
	await expect
		.poll(() => [lastFilter()?.regions, lastFilter()?.reasons])
		.toEqual([["us-ca-1", "us-va-1"], ["restarting"]]);
	await page.getByRole("button", { name: /^us-ca-1 \+1/ }).click();
	await page.getByRole("option", { name: /^us-ca-1/ }).click();
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => [lastFilter()?.regions, lastFilter()?.reasons]).toEqual([["us-va-1"], ["restarting"]]);
});

test("a filter that matches nothing shows the empty state", async () => {
	await setup(eventsApi(), "&live=0&q=region%3Aus-nowhere");
	await expect.element(page.getByText("No events match.", { exact: true })).toBeVisible();
});

test("empty historical ranges offer widening while empty workspaces offer a new resource", async () => {
	const api = eventsApi().on(EventService, { listEvents: () => ({ events: [] }) });
	const result = await setup(api, `&live=0&from=${Date.now() - 10800000}&to=${Date.now() - 7200000}`);
	await expect.element(page.getByText("No events in this range", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: /^Show the past/ })).toBeVisible();
	await expect.element(page.getByRole("combobox", { name: "Search and filter" })).not.toBeInTheDocument();
	await expect.element(page.getByRole("link", { name: "New resource", exact: true })).not.toBeInTheDocument();
	await result.unmount();
	api.on(ResourceService, { listWorkspaceResources: () => ({ resources: [] }) });
	await setup(api);
	await expect.element(page.getByRole("heading", { name: "No events", exact: true })).toBeVisible();
	await expect.element(page.getByRole("link", { name: "New resource", exact: true })).toBeVisible();
});

test("a failed history read stays visible through retry and the display clock does not refetch", async () => {
	vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
	try {
		const api = eventsApi();
		const held = api.hold<{}>();
		let retry = false;
		api.on(EventService, {
			listEvents: async () => {
				if (retry) return await held.response;
				throw new ConnectError("boom", Code.Internal);
			},
		});
		await setup(api);
		const error = page.getByRole("alert").filter({ hasText: "Couldn’t load events" });
		await expect.element(error).toBeVisible();
		const count = pageReads(api).length;
		await vi.advanceTimersByTimeAsync(31000);
		expect(pageReads(api)).toHaveLength(count);
		retry = true;
		await error.getByRole("button", { name: "Retry", exact: true }).click();
		await expect.poll(() => pageReads(api).length).toBeGreaterThan(count);
		await expect.element(error).toBeVisible();
		held.release({ events });
		await expect.element(degraded()).toHaveLength(2);
	} finally {
		vi.useRealTimers();
	}
});

test("Subscribe opens the real webhook form and canceling does not reopen it on Back", async () => {
	const api = eventsApi().on(WebhookService, { listWebhooks: () => ({ webhooks: [] }) });
	const { router } = await setup(api);
	await degraded().first().click();
	const eventUrl = router.state.location.pathname + router.state.location.search;
	await drawer().getByRole("link", { name: "Subscribe", exact: true }).click();
	const form = page.getByRole("dialog", { name: /^New webhook/ });
	await expect.element(form).toBeVisible();
	await form.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(form).not.toBeInTheDocument();
	await expect.poll(() => router.state.location.search).toBe("?env=production");
	await router.navigate(-1);
	await expect.poll(() => router.state.location.pathname + router.state.location.search).toBe(eventUrl);
	await expect.element(form).not.toBeInTheDocument();
	await expect.element(drawer()).toBeVisible();
});

const nextCheck = async () => await vi.advanceTimersByTimeAsync(NEW_ROWS_CHECK_MS);
const disconnected = () => page.getByRole("status").filter({ hasText: "Live updates disconnected" });

test("a refused check keeps the history, waits for the next check and Reconnect checks at once", async () => {
	holdIntervals();
	const api = eventsApi();
	let refused = true;
	api.on(EventService, {
		listEvents: ({ followCursor }) => {
			if (followCursor === "") return { events, totalCount: 5, followCursor: "event-cursor" };
			if (refused) throw new ConnectError("HTTP 403: Event check refused", Code.PermissionDenied);
			return { followCursor: "event-cursor" };
		},
	});
	await setup(api, "");
	await expect.element(disconnected()).toMatchTextContent("HTTP 403");
	await expect.element(region().getByRole("row", { name: "Deploy ready in us-ca-1", exact: true })).toBeVisible();
	await vi.advanceTimersByTimeAsync(NEW_ROWS_CHECK_MS - 100);
	expect(viewChecks(api)).toHaveLength(1);
	await vi.advanceTimersByTimeAsync(100);
	await expect.poll(() => viewChecks(api).length).toBe(2);
	await expect.element(disconnected()).toBeVisible();
	refused = false;
	await disconnected().getByRole("button", { name: "Reconnect", exact: true }).click();
	await expect.element(disconnected()).not.toBeInTheDocument();
	expect(viewChecks(api)).toHaveLength(3);
});

test("a failed check runs again when the browser comes back online", async () => {
	const api = eventsApi();
	let refused = true;
	api.on(EventService, {
		listEvents: ({ followCursor }) => {
			if (followCursor === "") return { events, totalCount: 5, followCursor: "event-cursor" };
			if (refused) throw new ConnectError("Failed to fetch", Code.Unavailable);
			return { followCursor: "event-cursor" };
		},
	});
	await setup(api, "");
	await expect.element(disconnected()).toBeVisible();
	refused = false;
	onlineManager.setOnline(false);
	onTestFinished(() => {
		onlineManager.setOnline(true);
	});
	onlineManager.setOnline(true);
	await expect.element(disconnected()).not.toBeInTheDocument();
});

test("the first page lists again only when a check finds an event", async () => {
	holdIntervals();
	let saved: typeof events = [];
	const api = eventsApi().on(EventService, {
		listEvents: ({ followCursor }) =>
			followCursor === ""
				? { events: [...saved, ...events], totalCount: 5, followCursor: "cursor-1" }
				: { events: saved, followCursor: "cursor-2" },
	});
	await setup(api, "");
	await expect.poll(() => viewChecks(api).length).toBe(1);
	const reads = pageReads(api).length;
	await nextCheck();
	await expect.poll(() => viewChecks(api).length).toBe(2);
	expect(viewChecks(api).map((r) => r.followCursor)).toEqual(["cursor-1", "cursor-2"]);
	expect(pageReads(api)).toHaveLength(reads);
	saved = [{ ...events[2]!, id: "event-new", title: "Deploy ready in us-va-1" }];
	await nextCheck();
	await expect.element(region().getByRole("row", { name: "Deploy ready in us-va-1", exact: true })).toBeVisible();
});

test("an event saved while paused shows once the page is live again", async () => {
	holdIntervals();
	let saved: typeof events = [];
	const api = eventsApi().on(EventService, {
		listEvents: ({ followCursor }) =>
			followCursor === ""
				? { events: [...saved, ...events], totalCount: 5, followCursor: "cursor-1" }
				: { events: saved, followCursor: "cursor-2" },
	});
	await setup(api, "");
	await expect.poll(() => viewChecks(api).length).toBe(1);
	await page.getByRole("button", { name: "Pause", exact: true }).click();
	saved = [{ ...events[2]!, id: "event-new", title: "Deploy ready in us-va-1" }];
	await vi.advanceTimersByTimeAsync(3 * NEW_ROWS_CHECK_MS);
	expect(viewChecks(api)).toHaveLength(1);
	const arrived = region().getByRole("row", { name: "Deploy ready in us-va-1", exact: true });
	await expect.element(arrived).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Live", exact: true }).click();
	await expect.element(arrived).toBeVisible();
	expect(viewChecks(api)[1]!.followCursor).toBe("cursor-2");
});

test("an event found by a check that Pause overtakes still shows", async () => {
	holdIntervals();
	const api = eventsApi();
	const held = api.hold<{ events: typeof events; followCursor: string }>();
	const found = [{ ...events[2]!, id: "event-new", title: "Deploy ready in us-va-1" }];
	let arrived: typeof events = [];
	api.on(EventService, {
		listEvents: async ({ followCursor, types }) => {
			if (followCursor === "") return { events: [...arrived, ...events], totalCount: 5, followCursor: "cursor-1" };
			return types.length > 0 ? { followCursor } : await held.response;
		},
	});
	await setup(api, "");
	await expect.poll(() => viewChecks(api).length).toBe(1);
	await page.getByRole("button", { name: "Pause", exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Live", exact: true })).toBeVisible();
	arrived = found;
	held.release({ events: found, followCursor: "cursor-2" });
	await expect.element(region().getByRole("row", { name: "Deploy ready in us-va-1", exact: true })).toBeVisible();
});

test("a check reads on at once while more rows wait, up to ten reads", async () => {
	holdIntervals();
	let waiting = 12;
	const api = eventsApi().on(EventService, {
		listEvents: ({ followCursor, types }) => {
			if (followCursor === "") return { events, totalCount: 5, followCursor: "cursor" };
			if (types.length > 0) return { followCursor };
			waiting -= 1;
			return { followCursor: `cursor-${waiting}`, more: waiting > 0 };
		},
	});
	await setup(api, "");
	await expect.poll(() => viewChecks(api).length).toBe(10);
	await vi.advanceTimersByTimeAsync(NEW_ROWS_CHECK_MS - 100);
	expect(viewChecks(api)).toHaveLength(10);
	await vi.advanceTimersByTimeAsync(100);
	await expect.poll(() => viewChecks(api).length).toBe(12);
	expect(viewChecks(api).at(-1)!.followCursor).toBe("cursor-1");
});

test("the first page lists again when the API asks for a reload", async () => {
	holdIntervals();
	const api = eventsApi().on(EventService, {
		listEvents: ({ followCursor }) =>
			followCursor === "before-failover"
				? { reload: true, followCursor: "after-failover" }
				: { events, totalCount: 5, followCursor: "before-failover" },
	});
	await setup(api, "");
	await expect.poll(() => pageReads(api).length).toBe(2);
	await nextCheck();
	await expect.poll(() => viewChecks(api).at(-1)?.followCursor).toBe("after-failover");
});

test("an older page lists its rows again when the API asks for a reload", async () => {
	holdIntervals();
	const api = eventsApi().on(EventService, {
		listEvents: ({ followCursor }) => {
			if (followCursor === "") return { events, totalCount: 50, nextPageToken: "older", followCursor: "cursor-1" };
			return followCursor === "cursor-1" ? { reload: true, followCursor: "cursor-2" } : { followCursor };
		},
	});
	await setup(api, "&live=0");
	await region().getByRole("button", { name: "Next page", exact: true }).click();
	await expect.element(region().getByText("Page 2", { exact: true })).toBeVisible();
	const older = () => pageReads(api).filter((r) => r.pageToken === "older").length;
	await expect.poll(older).toBe(1);
	await page.getByRole("button", { name: "Live", exact: true }).click();
	await expect.poll(older).toBe(2);
});

test("an older page counts new events under its filter, refreshes its totals and keeps its rows", async () => {
	holdIntervals();
	let arrived = 0;
	const api = eventsApi().on(EventService, {
		listEvents: ({ followCursor, includeTotalCount }) => {
			if (followCursor === "")
				return { events, totalCount: 50 + arrived, nextPageToken: "older", followCursor: "cursor-1" };
			if (includeTotalCount) return { totalCount: arrived, followCursor: "cursor-2" };
			return { events: events.slice(0, arrived), followCursor: "cursor-2" };
		},
	});
	await setup(api, "&q=region%3Aus-ca-1");
	await region().getByRole("button", { name: "Next page", exact: true }).click();
	await expect.element(region().getByText("Page 2", { exact: true })).toBeVisible();
	await expect.poll(() => viewChecks(api).some((r) => r.includeTotalCount)).toBe(true);
	const reads = pageReads(api).length;
	arrived = 2;
	await nextCheck();
	await expect.element(region().getByRole("button", { name: "2 new events" })).toBeVisible();
	await expect.element(region().getByRole("button", { name: /^All/ })).toHaveTextContent("All52");
	expect(pageReads(api)).toHaveLength(reads);
	expect(viewChecks(api).findLast((r) => r.includeTotalCount)).toMatchObject({
		followCursor: "cursor-1",
		filter: { regions: ["us-ca-1"] },
	});
});

test("a hidden tab checks for nothing", async () => {
	holdIntervals();
	const api = eventsApi().on(EventService, {
		listEvents: () => ({ events: [], followCursor: "cursor-1" }),
	});
	await setup(api, "");
	await expect.poll(() => viewChecks(api).length).toBe(1);
	await nextCheck();
	await expect.poll(() => viewChecks(api).length).toBe(2);
	const spies = [
		vi.spyOn(document, "hidden", "get").mockReturnValue(true),
		vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden"),
	];
	onTestFinished(() => {
		for (const spy of spies) spy.mockRestore();
	});
	window.dispatchEvent(new Event("visibilitychange"));
	document.dispatchEvent(new Event("visibilitychange"));
	const before = api.requests(EventService, "listEvents").length;
	await vi.advanceTimersByTimeAsync(3 * NEW_ROWS_CHECK_MS);
	expect(api.requests(EventService, "listEvents")).toHaveLength(before);
});

test("a bookmarked free-text or negated query does not apply", async () => {
	const { api } = await setup(eventsApi(), "&live=0&q=region%3Aus-ca-1%20-reason%3Arestarting%20checkout");
	await expect
		.poll(() => api.requests(EventService, "listEvents").some((r) => r.filter?.regions.join() === "us-ca-1"))
		.toBe(true);
	expect(api.requests(EventService, "listEvents").every((r) => (r.filter?.reasons.length ?? 0) === 0)).toBe(true);
	await expect.element(page.getByRole("button", { name: "Reason", exact: true })).toBeVisible();
});

test("an event row shows its region, exit code and restarts as labelled chips", async () => {
	await setup();
	const row = degraded().first();
	for (const text of [/Region\s*us-ca-1/, /Exit code\s*2/, /Restarts\s*0/, /Restart limit\s*2/])
		await expect.element(row).toMatchTextContent(text);
});
