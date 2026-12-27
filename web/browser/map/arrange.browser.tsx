import { Code, ConnectError } from "@connectrpc/connect";
import {
	EnvironmentService,
	ServiceMapIcon,
	type SaveServiceMapBoxesRequest,
} from "@gen/loco/environment/v1/environment_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { desktop, setup } from "../dashboard/dashboard-fixture";
import { asReader, box, chainApi, lines, mapApi, scroller } from "./map-fixture";

type SavedBox = Pick<SaveServiceMapBoxesRequest["boxes"][number], "resourceId" | "icon"> & {
	position?: { x: number; y: number } | undefined;
};

const placed = (slug: string, x: number, y: number, icon = ServiceMapIcon.UNSPECIFIED): SavedBox => ({
	resourceId: `res-${slug}`,
	position: { x, y },
	icon,
});

/** The API over the boxes it holds, which a test can change as another person would. */
function arrangedApi(initial: SavedBox[] = [], api = mapApi()) {
	const store = { boxes: initial };
	api.on(EnvironmentService, {
		listServiceMapBoxes: () => ({ boxes: store.boxes }),
		saveServiceMapBoxes: ({ boxes }) => {
			const kept = store.boxes.filter(({ resourceId }) => !boxes.some((sent) => sent.resourceId === resourceId));
			const saved = boxes.map(({ resourceId, position, icon }) => {
				const before = store.boxes.find((stored) => stored.resourceId === resourceId);
				return { resourceId, position: position ?? before?.position, icon: icon || (before?.icon ?? icon) };
			});
			store.boxes = [...kept, ...saved];
			return {};
		},
		clearServiceMapPositions: () => {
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

/** How far one box's corner is from another's, in map pixels. */
function between(from: string, to: string) {
	const [a, b] = [from, to].map((name) => box(name).element().getBoundingClientRect());
	const zoom = a!.width / 190;
	return { x: Math.round((b!.x - a!.x) / zoom), y: Math.round((b!.y - a!.y) / zoom) };
}

/** Drags a box by its middle to a place in the map's frame. */
const drag = async (name: string, x: number, y: number) => {
	await userEvent.dragAndDrop(box(name), map(), { targetPosition: { x, y } });
};

const drawnLine = () => document.querySelector("[data-line]")!.getAttribute("d");

test("a dragged box is saved on its own and is there after a reload", async () => {
	const { api, store } = arrangedApi();
	const view = await setup("map", desktop, api);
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
	expect(sent[0]!.boxes.map(({ resourceId, icon }) => ({ resourceId, icon }))).toEqual([
		{ resourceId: "res-web", icon: ServiceMapIcon.UNSPECIFIED },
	]);
	await view.unmount();
	await setup("map", desktop, arrangedApi(store.boxes).api);
	await expect.element(box("web")).toBeVisible();
	expect(between("api", "web")).toEqual(moved);
});

test("a box follows the pointer at every zoom", async () => {
	await setup("map", desktop, arrangedApi().api);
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
	await setup("map", desktop, api);
	await expect.element(box("web")).toBeVisible();
	const before = between("api", "web");
	await drag("web", 700, 280);
	await button("Discard").click();
	await expect.poll(() => between("api", "web")).toEqual(before);
	expect(api.requests(EnvironmentService, "saveServiceMapBoxes")).toHaveLength(0);
});

test("a refresh keeps an unsaved move and shows what someone else moved", async () => {
	const { api, store } = arrangedApi([placed("a", 0, 0), placed("b", 300, 0), placed("c", 600, 0)], chainApi());
	const { queryClient } = await setup("map", desktop, api);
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

test("a failed save keeps the moves", async () => {
	const { api } = arrangedApi();
	api.on(EnvironmentService, {
		saveServiceMapBoxes: () => {
			throw new ConnectError("database offline", Code.Internal);
		},
	});
	await setup("map", desktop, api);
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
	await setup("map", desktop, api);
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
	await expect.element(button("web, Web app")).toBeVisible();
});

test("Auto layout asks first, then drops saved and unsaved positions and keeps icons", async () => {
	const { api, store } = arrangedApi([placed("web", 900, 400, ServiceMapIcon.GATEWAY)]);
	await setup("map", desktop, api);
	await expect.element(button("web, Gateway")).toBeVisible();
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
	await expect.element(button("web, Gateway")).toBeVisible();
	expect(store.boxes).toEqual([{ resourceId: "res-web", icon: ServiceMapIcon.GATEWAY }]);
	await expect.element(button("Auto layout")).toBeDisabled();
});

test("a reader sees the arrangement without its controls", async () => {
	const { api } = arrangedApi([placed("web", 0, 0, ServiceMapIcon.WEB), placed("api", 40, 300)]);
	await setup("map", desktop, asReader(api));
	await expect.element(button("web, Web app")).toBeVisible();
	const web = button("web, Web app").element().getBoundingClientRect();
	const target = box("api").element().getBoundingClientRect();
	expect(Math.round((target.y - web.y) / (web.width / 190))).toBe(300);
	await expect.element(button("Auto layout")).not.toBeInTheDocument();
	await button("web, Web app").click();
	const details = page.getByRole("dialog");
	await expect.element(details.getByText("Status", { exact: true })).toBeVisible();
	await expect.element(details.getByRole("group", { name: "Shown as" })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await drag("api", 700, 60);
	await expect.element(button("Save layout")).not.toBeInTheDocument();
});

test("leaving with unsaved moves asks first", async () => {
	await setup("map", desktop, arrangedApi().api);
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
	await setup("map", desktop, api);
	await expect.element(box("api")).toBeVisible();
	const frame = scroller().getBoundingClientRect();
	const at = box("web").element().getBoundingClientRect();
	const pointer = (type: string, x: number, y: number, buttons = 1) =>
		new PointerEvent(type, { pointerType: "mouse", button: 0, buttons, clientX: x, clientY: y, bubbles: true });
	box("web")
		.element()
		.dispatchEvent(pointer("pointerdown", at.x + 20, at.y + 20));
	window.dispatchEvent(pointer("pointermove", frame.left - 60, frame.top - 60));
	await expect.poll(() => between("web", "api").x, { timeout: 5000 }).toBeGreaterThan(1500);
	window.dispatchEvent(pointer("pointerup", frame.left - 60, frame.top - 60, 0));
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
	await setup("map", desktop, arrangedApi().api);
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
	await setup("map", desktop, api);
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
