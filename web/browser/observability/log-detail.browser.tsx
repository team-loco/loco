import { LogDetailView } from "@gen/loco/user/v1/preferences_pb";
import { create } from "@bufbuild/protobuf";
import { LogEntrySchema, LogLevel } from "@gen/loco/observability/v1/observability_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { pilot, renderControls, stamp, withLogs } from "./controls-fixture";

const detail = () => page.getByRole("dialog");
const jsonView = () => {
	const nodes = detail().element().querySelectorAll("[data-slot=code-block] pre");
	return page.elementLocator(nodes[nodes.length - 1]!);
};

test("log details resize by pointer and keyboard, retain JSON/wrap preferences and copy the complete attributes", async () => {
	const image = `registry.example/app@sha256:${"a".repeat(64)}`;
	const entry = create(LogEntrySchema, {
		timestamp: stamp(5000),
		level: LogLevel.INFO,
		body: "Drawer line",
		resourceId: pilot.id,
		resourceAttributes: {
			"container.image.name": image,
			"k8s.cluster.name": "staging",
			...Object.fromEntries(Array.from({ length: 30 }, (_, i) => [`test.attribute.${i}`, "value"])),
		},
	});
	const api = withLogs([entry]);
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	await renderControls(api);
	const row = page.getByRole("region", { name: "Log lines" }).getByRole("row").filter({ hasText: "Drawer line" });
	await row.click();
	await expect.element(detail().getByRole("heading", { name: "Message", exact: true })).toBeVisible();
	await expect.element(detail().getByText("Drawer line", { exact: true })).toBeVisible();
	await expect.element(detail().getByRole("button", { name: "Copy message", exact: true })).toBeVisible();
	for (const text of ["container.image.name", "k8s.cluster.name"])
		await expect.element(detail().getByText(text, { exact: true })).toBeVisible();
	expect(
		detail()
			.getByRole("button", { name: /^(Only|Hide|Add) / })
			.elements().length,
	).toBeGreaterThanOrEqual(3);
	const width = () => detail().element().getBoundingClientRect().width;
	const before = width();
	const handle = detail().getByRole("separator", { name: "Resize drawer" });
	const box = handle.element().getBoundingClientRect();
	const x = box.x + box.width / 2,
		y = box.y + box.height / 2;
	await userEvent.pointer([
		{ keys: "[MouseLeft>]", coords: { x, y } },
		{ coords: { x: x - 120, y } },
		{ keys: "[/MouseLeft]" },
	]);
	await expect.poll(width).toBeGreaterThan(before + 100);
	const wide = width();
	const view = detail().getByRole("group", { name: "Detail view" });
	await expect
		.element(view.getByRole("button", { name: "Attributes", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	await view.getByRole("button", { name: "JSON", exact: true }).click();
	await expect.element(detail().getByText("k8s.cluster.name", { exact: true })).not.toBeInTheDocument();
	await expect.element(detail().getByRole("textbox", { name: "Filter attributes" })).not.toBeInTheDocument();
	await expect.element(jsonView()).toMatchTextContent(`"${image}"`);
	expect(jsonView().element().scrollHeight).toBeGreaterThan(jsonView().element().clientHeight);
	const wrap = detail().getByRole("button", { name: "Wrap lines", exact: true });
	await expect.element(wrap).toHaveAttribute("aria-pressed", "true");
	expect(jsonView().element().scrollWidth).toBe(jsonView().element().clientWidth);
	wrap.element().focus();
	await userEvent.keyboard(" ");
	await expect.element(wrap).toHaveFocus();
	await expect.element(wrap).toHaveAttribute("aria-pressed", "false");
	await expect.poll(() => jsonView().element().scrollWidth).toBeGreaterThan(jsonView().element().clientWidth);
	detail().getByRole("button", { name: "Copy JSON", exact: true }).element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(detail().getByRole("button", { name: "Copied", exact: true })).toBeVisible();
	expect(JSON.parse(copy.mock.lastCall![0])).toMatchObject({ resource_attributes: { "container.image.name": image } });
	await userEvent.keyboard("{Escape}");
	await expect.element(detail()).not.toBeInTheDocument();
	await row.click();
	await expect.poll(width).toBeCloseTo(wide, 0);
	await expect.element(detail().getByText("k8s.cluster.name", { exact: true })).not.toBeInTheDocument();
	await expect.element(wrap).toHaveAttribute("aria-pressed", "false");
	await wrap.click();
	await expect.element(wrap).toHaveAttribute("aria-pressed", "true");
	await expect.poll(() => jsonView().element().scrollWidth).toBe(jsonView().element().clientWidth);
	await view.getByRole("button", { name: "Attributes", exact: true }).click();
	await expect.element(detail().getByText("k8s.cluster.name", { exact: true })).toBeVisible();
	handle.element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.poll(width).toBeLessThan(wide);
	await handle.dblClick();
	await expect.poll(width).toBeCloseTo(before, 0);
});

for (const body of ['{"msg":"Structured line","status":200,"cached":true}', ""])
	test(`log detail represents ${body === "" ? "an empty" : "a structured"} message`, async () => {
		const api = withLogs([
			create(LogEntrySchema, {
				timestamp: stamp(5000),
				level: LogLevel.INFO,
				body,
				resourceId: pilot.id,
				spanId: "00f067aa0ba902b7",
			}),
		]);
		api.preferences.account.logDetailView = LogDetailView.JSON;
		await renderControls(api);
		await page
			.getByRole("region", { name: "Log lines" })
			.getByRole("row")
			.filter({ has: page.getByRole("button", { name: "Line actions", exact: true }) })
			.click();
		await expect.element(detail()).toBeVisible();
		if (body !== "") {
			await expect.element(detail().getByRole("group", { name: "Detail view" })).not.toBeInTheDocument();
			await expect.element(detail().getByRole("heading", { name: "Attributes", exact: true })).toBeVisible();
			await expect.element(detail().getByRole("textbox", { name: "Filter attributes" })).toBeVisible();
			expect(api.preferences.account.logDetailView).toBe(LogDetailView.JSON);
			await expect.element(detail().getByText("00f067aa0ba902b7", { exact: true })).toBeVisible();
		}
		const message = detail().getByRole("region", { name: "Message", exact: true });
		if (body === "") await expect.element(message).not.toBeInTheDocument();
		else {
			await expect.element(message).toMatchTextContent('"msg": "Structured line"');
			await expect.element(message).toMatchTextContent('"status": 200');
			await expect.element(message).toMatchTextContent('"cached": true');
		}
	});

test("log detail filters by a field of the JSON message with its @path", async () => {
	const body = '{"msg":"Paid","user":{"id":42},"roles":["admin"]}';
	const api = withLogs([
		create(LogEntrySchema, { timestamp: stamp(5000), level: LogLevel.INFO, body, resourceId: pilot.id }),
	]);
	const { router } = await renderControls(api);
	await page.getByRole("region", { name: "Log lines" }).getByRole("row").filter({ hasText: "Paid" }).click();
	for (const key of ["@msg", "@user.id", "@roles[0]"])
		await expect.element(detail().getByText(key, { exact: true })).toBeVisible();
	await detail().getByRole("button", { name: "Add @user.id as a column", exact: true }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("cols")).toContain("attr:@user.id");
	await detail().getByRole("button", { name: "Only @user.id 42", exact: true }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("q")).toBe("@user.id:42");
	const row = page.getByRole("region", { name: "Log lines" }).getByRole("row").filter({ hasText: "Paid" });
	await expect.element(page.getByText("@user.id:", { exact: true })).toBeVisible();
	await row.click();
	await detail().getByRole("button", { name: "Hide @roles[0] admin", exact: true }).click();
	await expect
		.poll(() => new URLSearchParams(router.state.location.search).get("q"))
		.toBe("@user.id:42 -@roles[0]:admin");
	await userEvent.keyboard("{Escape}");
	await expect.element(detail()).not.toBeInTheDocument();
	const lines = page.getByRole("region", { name: "Log lines" });
	await expect.element(lines.getByRole("columnheader", { name: "@user.id", exact: true })).toBeVisible();
	await expect.element(lines.getByRole("cell", { name: "42", exact: true })).toBeVisible();
});

test("log detail keeps Loco attributes in a collapsed section that a search expands", async () => {
	const api = withLogs([
		create(LogEntrySchema, {
			timestamp: stamp(5000),
			level: LogLevel.INFO,
			body: "Grouped line",
			resourceId: pilot.id,
			scopeName: "stdout-collector",
			scopeVersion: "1.4.0",
			resourceAttributes: { "loco.workspace.id": "ws-77", "loco.retention.days": "30" },
			logAttributes: { "log.iostream": "stdout" },
		}),
	]);
	await renderControls(api);
	await page.getByRole("region", { name: "Log lines" }).getByRole("row").filter({ hasText: "Grouped line" }).click();
	await expect.element(detail().getByText("log.iostream", { exact: true })).toBeVisible();
	const loco = detail().getByRole("button", { name: "Loco attributes", exact: true });
	await expect.element(loco).toHaveAttribute("aria-expanded", "false");
	for (const key of ["loco.workspace.id", "loco.retention.days", "source", "source version"])
		await expect.element(detail().getByText(key, { exact: true })).not.toBeInTheDocument();
	await loco.click();
	for (const key of ["loco.workspace.id", "source", "source version"])
		await expect.element(detail().getByText(key, { exact: true })).toBeVisible();
	await expect.element(detail().getByRole("button", { name: "Add loco.workspace.id as a column" })).toBeEnabled();
	await loco.click();
	await expect.element(loco).toHaveAttribute("aria-expanded", "false");
	await userEvent.type(detail().getByRole("textbox", { name: "Filter attributes" }), "ws-77");
	await expect.element(loco).toHaveAttribute("aria-expanded", "true");
	await expect.element(detail().getByText("loco.workspace.id", { exact: true })).toBeVisible();
	await expect.element(detail().getByText("log.iostream", { exact: true })).not.toBeInTheDocument();
	await userEvent.clear(detail().getByRole("textbox", { name: "Filter attributes" }));
	await expect.element(loco).toHaveAttribute("aria-expanded", "false");
});
