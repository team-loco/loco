import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { desktop, setup } from "../dashboard/dashboard-fixture";
import {
	API,
	TRAFFIC,
	VARIABLES,
	WEB,
	asReader,
	box,
	chainApi,
	internet,
	mapApi,
	middleOf,
	publicService,
	scroller,
	service,
	swipe,
	touch,
	touchScreen,
} from "./map-fixture";

const phone = [390, 844] as const;
const placeable = (api = mapApi()) => api.on(EnvironmentService, { listServiceMapBoxes: () => ({ boxes: [] }) });
const unsaved = () => page.getByText("1 unsaved change");
const placeOf = (name: string) => middleOf(box(name).element());
const zoomOf = (name: string) => box(name).element().getBoundingClientRect().width / 190;

/** Turns the wheel over a box. False when the browser is left to scroll. */
function wheel(name: string, deltaY: number, keys: WheelEventInit = {}) {
	const { x, y } = placeOf(name);
	const turned = new WheelEvent("wheel", { clientX: x, clientY: y, deltaY, bubbles: true, cancelable: true, ...keys });
	box(name).element().dispatchEvent(turned);
	return turned.defaultPrevented;
}

/** Holds a finger on a box until the box is picked up, and gives back where the finger is. */
async function hold(name: string) {
	const at = placeOf(name);
	await touch("touchStart", [at]);
	await new Promise((resolve) => setTimeout(resolve, 500));
	return at;
}

const near = (a: { x: number; y: number }, b: { x: number; y: number }) => Math.hypot(a.x - b.x, a.y - b.y);

test.each([{ ctrlKey: true }, { metaKey: true }])("a wheel turned with %o zooms around the pointer", async (keys) => {
	// A box this low makes the frame taller than its smallest height.
	const low = { resourceId: service("d", []).id, position: { x: 780, y: 600 } };
	const api = chainApi().on(EnvironmentService, { listServiceMapBoxes: () => ({ boxes: [low] }) });
	await setup("map", [700, 844], api, VARIABLES);
	await expect.element(box("b")).toBeVisible();
	const [height, zoom, at] = [scroller().getBoundingClientRect().height, zoomOf("b"), placeOf("b")];
	expect(height).toBeGreaterThan(360);
	// One notch of a mouse wheel.
	expect(wheel("b", -120, keys)).toBe(true);
	expect(zoomOf("b") / zoom).toBeGreaterThan(1.05);
	expect(zoomOf("b") / zoom).toBeLessThan(1.15);
	for (let i = 0; i < 10; i++) wheel("b", -120, keys);
	await expect.element(page.getByText("150%", { exact: true })).toBeVisible();
	expect(near(placeOf("b"), at)).toBeLessThan(10);
	expect(scroller().getBoundingClientRect().height).toBe(height);
	for (let i = 0; i < 20; i++) wheel("b", 120, keys);
	await expect.element(page.getByText("30%", { exact: true })).toBeVisible();
	expect(scroller().getBoundingClientRect().height).toBe(height);
});

test("a plain wheel is the browser's to scroll with", async () => {
	await setup("map", phone, chainApi(), VARIABLES);
	await expect.element(box("a")).toBeVisible();
	const zoom = zoomOf("a");
	expect(wheel("a", 120)).toBe(false);
	expect(zoomOf("a")).toBe(zoom);
});

test("the zoom buttons keep the middle of the frame where it is", async () => {
	await setup("map", phone, chainApi(), VARIABLES);
	await expect.element(box("b")).toBeVisible();
	const map = scroller();
	map.scrollTo(placeOf("b").x - middleOf(map).x, 0);
	const before = placeOf("b").x;
	const zoom = zoomOf("b");
	for (let i = 0; i < 3; i++) await page.getByRole("button", { name: "Zoom in" }).click();
	expect(zoomOf("b")).toBeCloseTo(zoom + 0.3);
	expect(Math.abs(placeOf("b").x - before)).toBeLessThan(5);
});

test("two fingers zoom the map between them and move it along", async () => {
	await touchScreen();
	await setup("map", phone, chainApi(), VARIABLES);
	await expect.element(box("b")).toBeVisible();
	scroller().scrollTo(placeOf("b").x - middleOf(scroller()).x, 0);
	const [zoom, at] = [zoomOf("b"), placeOf("b")];
	const height = scroller().getBoundingClientRect().height;
	const fingers = (apart: number, dx: number) => [
		{ x: at.x - apart + dx, y: at.y },
		{ x: at.x + apart + dx, y: at.y },
	];
	await touch("touchStart", fingers(50, 0));
	for (let step = 1; step <= 10; step++) await touch("touchMove", fingers(50 + 2.5 * step, 3 * step));
	await touch("touchEnd");
	await expect.poll(() => zoomOf("b") / zoom).toBeCloseTo(1.5, 1);
	expect(near(placeOf("b"), { x: at.x + 30, y: at.y })).toBeLessThan(10);
	expect(scroller().getBoundingClientRect().height).toBe(height);
	expect(page.getByRole("dialog").elements()).toHaveLength(0);
});

test("a finger beside the map leaves the one on it to scroll", async () => {
	await touchScreen();
	await setup("map", phone, chainApi(), VARIABLES);
	await expect.element(box("a")).toBeVisible();
	const [zoom, at, frame] = [zoomOf("a"), placeOf("a"), scroller().getBoundingClientRect()];
	const beside = { x: frame.x + 40, y: frame.bottom + 60 };
	await touch("touchStart", [beside]);
	await touch("touchStart", [beside, at]);
	for (let step = 1; step <= 10; step++) await touch("touchMove", [beside, { x: at.x, y: at.y - 6 * step }]);
	await touch("touchEnd");
	expect(zoomOf("a")).toBe(zoom);
});

test("two fingers that begin while the map scrolls only scroll it", async () => {
	await touchScreen();
	await setup("map", phone, chainApi(), VARIABLES);
	await expect.element(box("b")).toBeVisible();
	const at = middleOf(scroller());
	await touch("touchStart", [at]);
	for (let step = 1; step <= 5; step++) await touch("touchMove", [{ x: at.x - 8 * step, y: at.y }]);
	await expect.poll(() => scroller().scrollLeft).toBeGreaterThan(0);
	const fingers = (dx: number) => [
		{ x: at.x - 40 - dx, y: at.y },
		{ x: at.x + 40 - dx, y: at.y },
	];
	await touch("touchStart", fingers(0));
	const before = placeOf("b").x;
	for (let step = 1; step <= 10; step++) await touch("touchMove", fingers(6 * step));
	// Moved along by the browser and by the map, it would go about twice as far as the fingers.
	await expect.poll(() => before - placeOf("b").x).toBeGreaterThan(40);
	expect(before - placeOf("b").x).toBeLessThan(75);
	await touch("touchEnd");
});

test("fingers that meet keep the zoom within its limits", async () => {
	await touchScreen();
	await setup("map", phone, chainApi(), VARIABLES);
	await expect.element(box("b")).toBeVisible();
	const at = middleOf(scroller());
	await touch("touchStart", [at, at]);
	await touch("touchMove", [
		{ x: at.x - 60, y: at.y },
		{ x: at.x + 60, y: at.y },
	]);
	await expect.element(page.getByText("150%", { exact: true })).toBeVisible();
	await touch("touchMove", [at, at]);
	await expect.element(page.getByText("30%", { exact: true })).toBeVisible();
	await touch("touchEnd");
});

test("a held box follows the finger and stays where it is let go", async () => {
	await touchScreen();
	await setup("map", desktop, placeable(), VARIABLES);
	await expect.element(box("web")).toBeVisible();
	const before = placeOf("web");
	const at = await hold("web");
	for (let step = 1; step <= 5; step++) await touch("touchMove", [{ x: at.x + 20 * step, y: at.y + 20 * step }]);
	await expect.poll(() => near(placeOf("web"), { x: before.x + 100, y: before.y + 100 })).toBeLessThan(8);
	await touch("touchEnd");
	await expect.element(unsaved()).toBeVisible();
	expect(near(placeOf("web"), { x: before.x + 100, y: before.y + 100 })).toBeLessThan(8);
	expect(page.getByRole("dialog").elements()).toHaveLength(0);
});

test("a held Internet box follows the finger", async () => {
	await touchScreen();
	await setup("map", desktop, placeable(mapApi("PUBLIC_URL", [publicService("web"), API])), TRAFFIC);
	await expect.element(internet()).toBeVisible();
	const at = middleOf(internet().element());
	await touch("touchStart", [at]);
	await new Promise((resolve) => setTimeout(resolve, 500));
	for (let step = 1; step <= 5; step++) await touch("touchMove", [{ x: at.x, y: at.y + 20 * step }]);
	await touch("touchEnd");
	await expect.element(unsaved()).toBeVisible();
	expect(near(middleOf(internet().element()), { x: at.x, y: at.y + 100 })).toBeLessThan(8);
});

test("a swipe that starts on a box scrolls the map", async () => {
	await touchScreen();
	await setup("map", phone, placeable(chainApi()), VARIABLES);
	await expect.element(box("a")).toBeVisible();
	await swipe(box("a").element(), -120, 0);
	await expect.poll(() => scroller().scrollLeft).toBeGreaterThan(0);
	await expect.element(unsaved()).not.toBeInTheDocument();
});

test("a touch the browser takes away puts the held box back", async () => {
	await touchScreen();
	await setup("map", desktop, placeable(), VARIABLES);
	await expect.element(box("web")).toBeVisible();
	const before = placeOf("web");
	const at = await hold("web");
	await touch("touchMove", [{ x: at.x + 100, y: at.y + 100 }]);
	await expect.poll(() => near(placeOf("web"), before)).toBeGreaterThan(100);
	await touch("touchCancel");
	await expect.poll(() => near(placeOf("web"), before)).toBeLessThan(1);
	await expect.element(unsaved()).not.toBeInTheDocument();
});

test("a tap opens a box's details, and a hold without a move changes nothing", async () => {
	await touchScreen();
	await setup("map", desktop, placeable(), VARIABLES);
	await expect.element(box("web")).toBeVisible();
	const before = placeOf("web");
	await hold("web");
	await touch("touchEnd");
	await expect.poll(() => near(placeOf("web"), before)).toBeLessThan(1);
	await expect.element(unsaved()).not.toBeInTheDocument();
	expect(page.getByRole("dialog").elements()).toHaveLength(0);
	// Sent together: a finger slow to lift is a hold.
	await Promise.all([touch("touchStart", [placeOf("web")]), touch("touchEnd")]);
	await expect.element(page.getByRole("dialog")).toBeVisible();
});

test("a reader's held finger picks nothing up", async () => {
	await touchScreen();
	await setup("map", desktop, asReader(placeable()), VARIABLES);
	await expect.element(box("web")).toBeVisible();
	const between = () => placeOf("web").x - placeOf("api").x;
	const before = between();
	const at = await hold("web");
	for (let step = 1; step <= 5; step++) await touch("touchMove", [{ x: at.x + 20 * step, y: at.y }]);
	await touch("touchEnd");
	expect(between()).toBe(before);
	await expect.element(unsaved()).not.toBeInTheDocument();
});

test("a box deleted while it is held leaves the others free to move", async () => {
	await touchScreen();
	let resources = [WEB, API];
	const api = placeable().on(ResourceService, { listWorkspaceResources: () => ({ resources }) });
	const { queryClient } = await setup("map", desktop, api, VARIABLES);
	await expect.element(box("web")).toBeVisible();
	const at = await hold("web");
	await touch("touchMove", [{ x: at.x + 60, y: at.y + 60 }]);
	resources = [API];
	await queryClient.refetchQueries();
	await expect.element(box("web")).not.toBeInTheDocument();
	await touch("touchEnd");
	const zoom = zoomOf("api");
	wheel("api", -120, { ctrlKey: true });
	expect(zoomOf("api")).toBeGreaterThan(zoom);
	const before = placeOf("api");
	const next = await hold("api");
	await touch("touchMove", [{ x: next.x - 80, y: next.y + 80 }]);
	await expect.poll(() => near(placeOf("api"), before)).toBeGreaterThan(80);
	await touch("touchEnd");
	await expect.element(unsaved()).toBeVisible();
});
