import { Code, ConnectError } from "@connectrpc/connect";
import {
	EnvironmentService,
	ServiceMapIcon,
	type SaveServiceMapBoxesRequest,
} from "@gen/loco/environment/v1/environment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { desktop, setup } from "../dashboard/dashboard-fixture";
import {
	API,
	TRAFFIC,
	VARIABLES,
	asReader,
	box,
	chainApi,
	internet,
	lines,
	mapApi,
	publicService,
	scroller,
	service,
	touchScreen,
} from "./map-fixture";

type Place = { x: number; y: number };

type SavedBox = Pick<SaveServiceMapBoxesRequest["boxes"][number], "resourceId" | "icon"> & {
	position?: Place | undefined;
};

const placed = (slug: string, x: number, y: number, icon = ServiceMapIcon.UNSPECIFIED): SavedBox => ({
	resourceId: `res-${slug}`,
	position: { x, y },
	icon,
});

/** The API over the boxes it holds, which a test can change as another person would. */
function arrangedApi(initial: SavedBox[] = [], api = mapApi(), place?: Place) {
	const store = { boxes: initial, internet: place };
	api.on(EnvironmentService, {
		listServiceMapBoxes: () => ({ boxes: store.boxes, internet: store.internet }),
		saveServiceMapBoxes: ({ boxes, unplacedIds, internet: sentPlace, internetUnplaced }) => {
			const kept = store.boxes.filter(({ resourceId }) => !boxes.some((sent) => sent.resourceId === resourceId));
			const saved = boxes.map(({ resourceId, position, icon }) => {
				const before = store.boxes.find((stored) => stored.resourceId === resourceId);
				const filled = unplacedIds.includes(resourceId) ? before?.position : undefined;
				return { resourceId, position: filled ?? position ?? before?.position, icon: icon || (before?.icon ?? icon) };
			});
			store.boxes = [...kept, ...saved];
			store.internet = internetUnplaced ? (store.internet ?? sentPlace) : (sentPlace ?? store.internet);
			return {};
		},
		clearServiceMapPositions: () => {
			store.internet = undefined;
			store.boxes = store.boxes
				.filter(({ icon }) => icon !== ServiceMapIcon.UNSPECIFIED)
				.map(({ resourceId, icon }) => ({ resourceId, icon }));
			return {};
		},
	});
	return { api, store };
}

const map = () => page.getByRole("region", { name: "Map" });
const button = (name: string) => page.getByRole("button", { name, exact: true });

const anyBox = (name: string) => (name === "Internet" ? internet() : box(name));

/** How far one box's corner is from another's, in map pixels. */
function between(from: string, to: string) {
	const [a, b] = [from, to].map((name) => anyBox(name).element().getBoundingClientRect());
	const zoom = a!.width / 190;
	return { x: Math.round((b!.x - a!.x) / zoom), y: Math.round((b!.y - a!.y) / zoom) };
}

/** Drags a box by its middle to a place in the map's frame. */
const drag = async (name: string, x: number, y: number) => {
	await userEvent.dragAndDrop(anyBox(name), map(), { targetPosition: { x, y } });
};

/** A mouse event for the presses and moves a whole drag cannot show. */
const mouse = (type: string, x: number, y: number, buttons = 1) =>
	new PointerEvent(type, { pointerType: "mouse", button: 0, buttons, clientX: x, clientY: y, bubbles: true });

/** Presses a box and drags it by an offset without letting go. */
async function pull(name: string, dx: number, dy: number) {
	const before = between("api", "web");
	const at = box(name).element().getBoundingClientRect();
	box(name)
		.element()
		.dispatchEvent(mouse("pointerdown", at.x + 20, at.y + 20));
	window.dispatchEvent(mouse("pointermove", at.x + 20 + dx, at.y + 20 + dy));
	await expect.poll(() => between("api", "web")).not.toEqual(before);
}

const drawnLine = () => document.querySelector("[data-line]")!.getAttribute("d");

test("a dragged box is saved and is there after a reload", async () => {
	const { api, store } = arrangedApi();
	const view = await setup("map", desktop, api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	await expect.poll(() => lines("reference")).toBe(1);
	const [before, line] = [between("api", "web"), drawnLine()];
	await drag("web", 700, 280);
	await expect.poll(() => between("api", "web")).not.toEqual(before);
	expect(drawnLine()).not.toBe(line);
	expect(page.getByRole("dialog").elements()).toHaveLength(0);
	const moved = between("api", "web");
	await expect.element(page.getByText("1 unsaved change")).toBeVisible();
	await button("Save layout").click();
	await expect.element(button("Save layout")).not.toBeInTheDocument();
	const sent = api.requests(EnvironmentService, "saveServiceMapBoxes");
	expect(sent).toHaveLength(1);
	expect(sent[0]!.boxes.map(({ resourceId }) => resourceId).toSorted()).toEqual(["res-api", "res-web"]);
	expect(sent[0]!.unplacedIds).toEqual(["res-api"]);
	await view.unmount();
	await setup("map", desktop, arrangedApi(store.boxes).api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	expect(between("api", "web")).toEqual(moved);
});

test("a box follows the pointer at every zoom", async () => {
	await setup("map", desktop, arrangedApi().api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	for (const zoom of ["Zoom in", "Zoom out", "Zoom out", "Zoom out", "Zoom out"]) {
		await button(zoom).click();
		const at = box("web").element().getBoundingClientRect();
		const frame = scroller().getBoundingClientRect();
		const target = { x: 500, y: at.y + at.height / 2 - frame.y < 180 ? 280 : 60 };
		await drag("web", target.x, target.y);
		await expect
			.poll(() => {
				const now = box("web").element().getBoundingClientRect();
				const off = [now.x + now.width / 2 - frame.x - target.x, now.y + now.height / 2 - frame.y - target.y];
				return Math.max(...off.map(Math.abs));
			})
			.toBeLessThan(10);
	}
});

test("discarding puts the boxes back", async () => {
	const { api } = arrangedApi();
	await setup("map", desktop, api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	const before = between("api", "web");
	await drag("web", 700, 280);
	await button("Discard").click();
	await expect.poll(() => between("api", "web")).toEqual(before);
	expect(api.requests(EnvironmentService, "saveServiceMapBoxes")).toHaveLength(0);
});

test("a refresh keeps an unsaved move and shows what someone else moved", async () => {
	const { api, store } = arrangedApi([placed("a", 0, 0), placed("b", 300, 0), placed("c", 600, 0)], chainApi());
	const { queryClient } = await setup("map", desktop, api, VARIABLES);
	await expect.element(box("b")).toBeVisible();
	await drag("b", 500, 300);
	await expect.element(page.getByText("1 unsaved change")).toBeVisible();
	const mine = between("a", "b");
	store.boxes = [placed("a", 0, 0), placed("b", 300, 500), placed("c", 600, 200)];
	await queryClient.refetchQueries();
	await expect.poll(() => between("a", "c")).toEqual({ x: 600, y: 200 });
	expect(between("a", "b")).toEqual(mine);
	await button("Save layout").click();
	await expect.element(button("Save layout")).not.toBeInTheDocument();
	expect(store.boxes.find(({ resourceId }) => resourceId === "res-c")?.position).toEqual({ x: 600, y: 200 });
	expect(between("a", "b")).toEqual(mine);
});

test("a later save sends only what moved", async () => {
	const { api } = arrangedApi([placed("web", 0, 0), placed("api", 300, 0)]);
	await setup("map", desktop, api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	await drag("web", 700, 280);
	await button("Save layout").click();
	await expect.element(button("Save layout")).not.toBeInTheDocument();
	const [sent] = api.requests(EnvironmentService, "saveServiceMapBoxes");
	expect(sent!.boxes.map(({ resourceId }) => resourceId)).toEqual(["res-web"]);
	expect(sent!.unplacedIds).toEqual([]);
});

test("a resource added after a save moves none of the others", async () => {
	const chained = ["a", "b", "c", "d"].map((slug) => service(slug, ["us-ca-1"]));
	let resources = chained.slice(0, 3);
	const base = chainApi().on(ResourceService, { listWorkspaceResources: () => ({ resources }) });
	const { queryClient } = await setup("map", desktop, arrangedApi([], base).api, VARIABLES);
	await expect.element(box("c")).toBeVisible();
	await drag("a", 500, 300);
	await button("Save layout").click();
	await expect.element(button("Save layout")).not.toBeInTheDocument();
	const before = [between("a", "b"), between("a", "c")];
	resources = chained;
	await queryClient.refetchQueries();
	await expect.element(box("d")).toBeInTheDocument();
	expect([between("a", "b"), between("a", "c")]).toEqual(before);
});

test("two people who arrange a new map at once both keep their move", async () => {
	const { api, store } = arrangedApi([], chainApi());
	await setup("map", desktop, api, VARIABLES);
	await expect.element(box("b")).toBeVisible();
	await drag("b", 500, 300);
	// Someone else moves c and saves, which this page has not read yet.
	store.boxes = [placed("a", 0, 0), placed("b", 300, 0), placed("c", 900, 700), placed("d", 1200, 0)];
	await button("Save layout").click();
	await expect.element(button("Save layout")).not.toBeInTheDocument();
	const position = (slug: string) => store.boxes.find(({ resourceId }) => resourceId === `res-${slug}`)?.position;
	expect(position("c")).toEqual({ x: 900, y: 700 });
	expect(position("b")).not.toEqual({ x: 300, y: 0 });
	await expect.poll(() => between("a", "c")).toEqual({ x: 900, y: 700 });
});

test("a failed save keeps the moves", async () => {
	const { api } = arrangedApi();
	api.on(EnvironmentService, {
		saveServiceMapBoxes: () => {
			throw new ConnectError("database offline", Code.Internal);
		},
	});
	await setup("map", desktop, api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	await drag("web", 700, 280);
	const moved = between("api", "web");
	await button("Save layout").click();
	await expect.element(page.getByText("database offline", { exact: false })).toBeVisible();
	await expect.element(button("Save layout")).toBeEnabled();
	expect(between("api", "web")).toEqual(moved);
});

test("a picked icon is shown, found by the filter and saved without a position", async () => {
	const { api } = arrangedApi();
	await setup("map", desktop, api, VARIABLES);
	await box("web").click();
	await button("Web app").click();
	await userEvent.keyboard("{Escape}");
	await expect.element(button("web, Web app")).toBeVisible();
	await page.getByRole("textbox", { name: "Filter resources" }).fill("web app");
	await expect.element(page.getByText("1 of 2", { exact: true })).toBeVisible();
	await button("Save layout").click();
	await expect.element(button("Save layout")).not.toBeInTheDocument();
	const [sent] = api.requests(EnvironmentService, "saveServiceMapBoxes");
	expect(sent!.boxes).toHaveLength(1);
	expect(sent!.boxes[0]).toMatchObject({ resourceId: "res-web", icon: ServiceMapIcon.WEB });
	expect(sent!.boxes[0]!.position).toBeUndefined();
	expect(sent!.unplacedIds).toEqual([]);
	await expect.element(button("web, Web app")).toBeVisible();
});

test("Auto layout asks first, then drops saved and unsaved positions and keeps icons", async () => {
	const { api, store } = arrangedApi([placed("web", 900, 400, ServiceMapIcon.DATABASE)]);
	await setup("map", desktop, api, VARIABLES);
	await expect.element(button("web, Database")).toBeVisible();
	await drag("api", 300, 300);
	await expect.element(page.getByText("1 unsaved change")).toBeVisible();
	await button("Auto layout").click();
	const dialog = page.getByRole("alertdialog");
	await dialog.getByRole("button", { name: "Cancel" }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(api.requests(EnvironmentService, "clearServiceMapPositions")).toHaveLength(0);
	await button("Auto layout").click();
	await dialog.getByRole("button", { name: "Auto layout" }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	await expect.element(page.getByText("1 unsaved change")).not.toBeInTheDocument();
	await expect.element(button("web, Database")).toBeVisible();
	expect(store.boxes).toEqual([{ resourceId: "res-web", icon: ServiceMapIcon.DATABASE }]);
	await expect.element(button("Auto layout")).toBeDisabled();
});

test("a reader sees the arrangement without its controls", async () => {
	const { api } = arrangedApi([placed("web", 0, 0, ServiceMapIcon.WEB), placed("api", 40, 300)]);
	await setup("map", desktop, asReader(api), VARIABLES);
	await expect.element(button("web, Web app")).toBeVisible();
	const web = button("web, Web app").element().getBoundingClientRect();
	const target = box("api").element().getBoundingClientRect();
	expect(Math.round((target.y - web.y) / (web.width / 190))).toBe(300);
	await expect.element(button("Auto layout")).not.toBeInTheDocument();
	await button("web, Web app").click();
	const details = page.getByRole("dialog");
	await expect.element(details.getByRole("link", { name: "Open web" })).toBeVisible();
	await expect.element(details.getByRole("group", { name: "Icon" })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await drag("api", 700, 60);
	await expect.element(button("Save layout")).not.toBeInTheDocument();
});

test("leaving with unsaved moves asks first", async () => {
	await setup("map", desktop, arrangedApi().api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	await drag("web", 700, 280);
	await box("web").click();
	await page.getByRole("dialog").getByRole("link", { name: "Logs" }).click();
	const dialog = page.getByRole("alertdialog", { name: "Discard unsaved changes?" });
	await dialog.getByRole("button", { name: "Keep editing" }).click();
	await expect.element(button("Save layout")).toBeVisible();
});

test("a box dragged past the map's edge scrolls it, and Fit shows all of it again", async () => {
	const { api } = arrangedApi([placed("web", 0, 0), placed("api", 300, 0)]);
	await setup("map", desktop, api, VARIABLES);
	await expect.element(box("api")).toBeVisible();
	const frame = scroller().getBoundingClientRect();
	const at = box("web").element().getBoundingClientRect();
	box("web")
		.element()
		.dispatchEvent(mouse("pointerdown", at.x + 20, at.y + 20));
	window.dispatchEvent(mouse("pointermove", frame.left - 60, frame.top - 60));
	await expect.poll(() => between("web", "api").x, { timeout: 5000 }).toBeGreaterThan(1500);
	window.dispatchEvent(mouse("pointerup", frame.left - 60, frame.top - 60, 0));
	const apart = between("web", "api");
	expect(apart.y).toBeGreaterThan(100);
	await button("Fit to view").click();
	await expect
		.poll(() => {
			const now = scroller().getBoundingClientRect();
			return ["web", "api"].every((name) => {
				const rect = box(name).element().getBoundingClientRect();
				return rect.left >= now.left && rect.right <= now.right && rect.top >= now.top && rect.bottom <= now.bottom;
			});
		})
		.toBe(true);
	await button("Save layout").click();
	await expect.element(button("Save layout")).not.toBeInTheDocument();
	const [sent] = api.requests(EnvironmentService, "saveServiceMapBoxes");
	expect(sent!.boxes[0]!.position!.x).toBeLessThan(0);
	expect(sent!.boxes[0]!.position!.y).toBeLessThan(0);
});

test("the other boxes stay where they are on screen while one is dragged and dropped", async () => {
	await setup("map", desktop, arrangedApi().api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	const where = () => box("api").element().getBoundingClientRect();
	const before = where();
	await drag("web", 100, 40);
	await expect.element(button("Save layout")).toBeVisible();
	expect(Math.abs(where().x - before.x)).toBeLessThan(2);
	expect(Math.abs(where().y - before.y)).toBeLessThan(2);
});

test("a failed read of the saved layout draws the automatic one and can be retried", async () => {
	let fail = true;
	const { api, store } = arrangedApi([placed("web", 0, 0), placed("api", 0, 300)]);
	api.on(EnvironmentService, {
		listServiceMapBoxes: () => {
			if (fail) throw new ConnectError("database offline", Code.Internal);
			return { boxes: store.boxes };
		},
	});
	await setup("map", desktop, api, VARIABLES);
	await expect.element(page.getByText("Couldn’t load the saved layout")).toBeVisible();
	await expect.element(box("web")).toBeVisible();
	await expect.element(button("Auto layout")).not.toBeInTheDocument();
	fail = false;
	await button("Retry").click();
	await expect.poll(() => between("web", "api")).toEqual({ x: 0, y: 300 });
	await expect.element(button("Auto layout")).toBeEnabled();
});

test("the dashboard widget draws the saved arrangement", async () => {
	const { api } = arrangedApi([placed("web", 0, 0, ServiceMapIcon.WEB), placed("api", 0, 152)]);
	await setup("dashboard", desktop, api);
	await expect.element(button("web, Web app")).toBeVisible();
	const web = button("web, Web app").element().getBoundingClientRect();
	const target = box("api").element().getBoundingClientRect();
	expect(Math.abs(target.x - web.x)).toBeLessThan(1);
	expect(target.y).toBeGreaterThan(web.bottom);
	await expect.poll(() => lines("reference")).toBe(1);
});

test("a move back while a save is on its way is still unsaved after it", async () => {
	const { api, store } = arrangedApi([placed("web", 0, 0), placed("api", 300, 0)]);
	const reply = Promise.withResolvers<void>();
	api.on(EnvironmentService, {
		saveServiceMapBoxes: async ({ boxes }) => {
			await reply.promise;
			store.boxes = [placed("api", 300, 0), ...boxes];
			return {};
		},
	});
	await setup("map", desktop, api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	await pull("web", 200, 100);
	window.dispatchEvent(mouse("pointerup", 0, 0, 0));
	await button("Save layout").click();
	await expect.element(button("Saving…")).toBeVisible();
	await pull("web", -200, -100);
	window.dispatchEvent(mouse("pointerup", 0, 0, 0));
	await expect.poll(() => between("web", "api")).toEqual({ x: 300, y: 0 });
	reply.resolve();
	await expect.element(page.getByText("1 unsaved change")).toBeVisible();
	await expect.element(button("Save layout")).toBeEnabled();
	expect(between("web", "api")).toEqual({ x: 300, y: 0 });
});

test("an icon picked back while a save is on its way is still unsaved after it", async () => {
	const { api, store } = arrangedApi();
	const reply = Promise.withResolvers<void>();
	api.on(EnvironmentService, {
		saveServiceMapBoxes: async ({ boxes }) => {
			await reply.promise;
			store.boxes = boxes;
			return {};
		},
	});
	await setup("map", desktop, api, VARIABLES);
	await box("web").click();
	await button("Web app").click();
	await userEvent.keyboard("{Escape}");
	await button("Save layout").click();
	await button("web, Web app").click();
	await page.getByRole("group", { name: "Icon" }).getByRole("button", { name: "Service", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	reply.resolve();
	await expect.element(page.getByText("1 unsaved change")).toBeVisible();
	await expect.element(box("web")).toBeVisible();
});

test("a map with boxes left of and above the origin scrolls no further than it draws", async () => {
	const { api } = arrangedApi([placed("web", -1200, -900), placed("api", 0, 0)]);
	await setup("map", [390, 844], api, VARIABLES);
	await expect.element(box("api")).toBeInTheDocument();
	scroller().scrollTo(10_000, 10_000);
	const [frame, last] = [scroller(), box("api").element()].map((element) => element.getBoundingClientRect());
	const margin = (44 * last!.width) / 190;
	expect(Math.abs(frame!.right - last!.right - margin)).toBeLessThan(3);
	expect(Math.abs(frame!.bottom - last!.bottom - margin)).toBeLessThan(3);
});

test("a widget that shows its whole map points at nothing more, wherever the boxes are", async () => {
	const { api } = arrangedApi([placed("web", -900, -700), placed("api", -600, -700)]);
	await setup("dashboard", desktop, api);
	await expect.element(box("web")).toBeVisible();
	await expect.element(page.getByRole("img", { name: /^More of the map/ })).not.toBeInTheDocument();
	expect(scroller().scrollWidth).toBe(scroller().clientWidth);
	expect(scroller().scrollHeight).toBe(scroller().clientHeight);
	const [frame, left, right] = [scroller(), box("web").element(), box("api").element()].map((element) =>
		element.getBoundingClientRect(),
	);
	expect(Math.abs(left!.left - frame!.left - (frame!.right - right!.right))).toBeLessThan(3);
	expect(Math.abs(left!.top - frame!.top - (frame!.bottom - left!.bottom))).toBeLessThan(3);
});

test("discarding closes the room a drag opened", async () => {
	await setup("map", desktop, arrangedApi([placed("web", 0, 0), placed("api", 300, 0)]).api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	const frame = scroller().getBoundingClientRect();
	await pull("web", 40, 40);
	window.dispatchEvent(mouse("pointermove", frame.right + 200, frame.top + 100));
	await expect.poll(() => scroller().scrollWidth).toBeGreaterThan(scroller().clientWidth + 200);
	window.dispatchEvent(mouse("pointerup", frame.right + 200, frame.top + 100, 0));
	await button("Discard").click();
	await expect.poll(() => scroller().scrollWidth).toBe(scroller().clientWidth);
});

test("a drag the browser takes away puts the box back", async () => {
	await setup("map", desktop, arrangedApi().api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	const before = between("api", "web");
	await pull("web", 200, 100);
	window.dispatchEvent(mouse("pointercancel", 0, 0, 0));
	await expect.poll(() => between("api", "web")).toEqual(before);
	await expect.element(button("Save layout")).not.toBeInTheDocument();
});

test("a press during a drag ends it where it is, and the map still answers", async () => {
	await setup("map", desktop, arrangedApi().api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	await pull("web", 200, 100);
	const at = scroller().getBoundingClientRect();
	scroller().dispatchEvent(mouse("pointerdown", at.x + 5, at.y + 5));
	window.dispatchEvent(mouse("pointerup", at.x + 5, at.y + 5, 0));
	await expect.element(page.getByText("1 unsaved change")).toBeVisible();
	const dropped = between("api", "web");
	await button("Discard").click();
	await expect.poll(() => between("api", "web")).not.toEqual(dropped);
});

test("a saved position of a resource that is not on the map leaves it automatic", async () => {
	await setup("map", desktop, arrangedApi([placed("elsewhere", 0, 0)]).api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	await expect.element(button("Auto layout")).toBeDisabled();
});

test("the hint says how a mouse or a finger moves a box", async () => {
	const hint = page.getByText("Drag a box to move it.");
	const held = page.getByText("Press and hold a box to move it.");
	const view = await setup("map", desktop, arrangedApi().api, VARIABLES);
	await expect.element(hint).toBeVisible();
	await expect.element(held).not.toBeVisible();
	await view.unmount();
	await touchScreen();
	await setup("map", [390, 844], arrangedApi().api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	await expect.element(hint).not.toBeVisible();
	await expect.element(held).toBeVisible();
});

/** The API with `web` public, which puts the Internet on the traffic map. */
const publicApi = (initial: SavedBox[] = [], place?: Place) =>
	arrangedApi(initial, mapApi("PUBLIC_URL", [publicService("web"), API]), place);
const internetLine = () =>
	page.getByRole("button", { name: "Internet calls web", exact: true }).element().getAttribute("d");

test("the Internet is dragged, saved with every other place and there after a reload", async () => {
	const { api, store } = publicApi();
	const view = await setup("map", desktop, api, TRAFFIC);
	await expect.element(page.getByRole("button", { name: "Internet calls web", exact: true })).toBeInTheDocument();
	const [before, others, line] = [between("web", "Internet"), between("web", "api"), internetLine()];
	await drag("Internet", 700, 280);
	await expect.poll(() => between("web", "Internet")).not.toEqual(before);
	expect(between("web", "api")).toEqual(others);
	expect(internetLine()).not.toBe(line);
	await expect.element(page.getByText("1 unsaved change")).toBeVisible();
	const moved = between("web", "Internet");
	await button("Save layout").click();
	await expect.element(button("Save layout")).not.toBeInTheDocument();
	const [sent] = api.requests(EnvironmentService, "saveServiceMapBoxes");
	expect(sent!.boxes.map(({ resourceId }) => resourceId).toSorted()).toEqual(["res-api", "res-web"]);
	expect(sent!.unplacedIds.toSorted()).toEqual(["res-api", "res-web"]);
	expect(sent!.internet).toBeDefined();
	expect(sent!.internetUnplaced).toBe(false);
	await view.unmount();
	await setup("map", desktop, publicApi(store.boxes, store.internet).api, TRAFFIC);
	await expect.element(internet()).toBeVisible();
	expect(between("web", "Internet")).toEqual(moved);
});

test("the unsaved changes name the Internet, and discarding puts it back", async () => {
	const { api } = publicApi();
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(internet()).toBeVisible();
	const before = between("web", "Internet");
	await drag("Internet", 700, 280);
	await expect.element(page.getByText("1 unsaved change")).toBeVisible();
	expect(page.getByText("Internet", { exact: true }).elements().length).toBeGreaterThan(1);
	await button("Discard").click();
	await expect.poll(() => between("web", "Internet")).toEqual(before);
	expect(api.requests(EnvironmentService, "saveServiceMapBoxes")).toHaveLength(0);
});

test("the first save of another box stores the Internet's place unless someone moved it meanwhile", async () => {
	const { api, store } = publicApi();
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(internet()).toBeVisible();
	await drag("api", 700, 280);
	store.internet = { x: -900, y: -500 };
	await button("Save layout").click();
	await expect.element(button("Save layout")).not.toBeInTheDocument();
	const [sent] = api.requests(EnvironmentService, "saveServiceMapBoxes");
	expect(sent!.internet).toBeDefined();
	expect(sent!.internetUnplaced).toBe(true);
	const web = store.boxes.find(({ resourceId }) => resourceId === "res-web")!.position!;
	await expect.poll(() => between("web", "Internet")).toEqual({ x: -900 - web.x, y: -500 - web.y });
});

test("Auto layout puts back a map where only the Internet was moved", async () => {
	const { api, store } = publicApi();
	const view = await setup("map", desktop, api, TRAFFIC);
	await expect.element(internet()).toBeVisible();
	const automatic = between("web", "Internet");
	await view.unmount();
	store.internet = { x: 900, y: 500 };
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(internet()).toBeInTheDocument();
	expect(between("web", "Internet")).not.toEqual(automatic);
	await button("Auto layout").click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Auto layout" }).click();
	await expect.poll(() => between("web", "Internet")).toEqual(automatic);
	expect(store.internet).toBeUndefined();
	await expect.element(button("Auto layout")).toBeDisabled();
});

test("a click on the Internet opens and changes nothing", async () => {
	await setup("map", desktop, publicApi().api, TRAFFIC);
	await internet().click();
	expect(page.getByRole("dialog").elements()).toHaveLength(0);
	await expect.element(button("Save layout")).not.toBeInTheDocument();
});

test("a reader sees the Internet where it was placed and can't move it", async () => {
	const { api } = publicApi([placed("web", 0, 0), placed("api", 300, 0)], { x: 40, y: 250 });
	await setup("map", desktop, asReader(api), TRAFFIC);
	await expect.element(internet()).toBeVisible();
	expect(between("web", "Internet")).toEqual({ x: 40, y: 250 });
	await drag("Internet", 700, 60);
	expect(between("web", "Internet")).toEqual({ x: 40, y: 250 });
	await expect.element(button("Save layout")).not.toBeInTheDocument();
});

test("the Internet keeps its place while no service is public, and has no box", async () => {
	const { api } = arrangedApi([], mapApi(), { x: 40, y: 250 });
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(box("web")).toBeVisible();
	await expect.element(internet()).not.toBeInTheDocument();
	await expect.element(button("Auto layout")).toBeDisabled();
});

test("the dashboard widget draws the Internet where it was placed", async () => {
	const { api } = publicApi([placed("web", 0, 0), placed("api", 300, 0)], { x: 0, y: 152 });
	await setup("dashboard", desktop, api);
	await page.getByRole("group", { name: "Lines" }).getByRole("button", { name: "Traffic", exact: true }).click();
	await expect.element(internet()).toBeVisible();
	const web = box("web").element().getBoundingClientRect();
	const target = internet().element().getBoundingClientRect();
	expect(Math.abs(target.x - web.x)).toBeLessThan(1);
	expect(target.y).toBeGreaterThan(web.bottom);
});
