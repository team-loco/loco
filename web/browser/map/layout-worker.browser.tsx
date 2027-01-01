import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";

import { setup } from "../dashboard/dashboard-fixture";
import { VARIABLES, box, chainApi } from "./map-fixture";

// A file of its own: the map starts its worker once for each page.
test("a layout worker that fails to load can be started again", async () => {
	const RealWorker = window.Worker;
	vi.stubGlobal(
		"Worker",
		class extends RealWorker {
			constructor() {
				super("/missing-layout-worker.js");
			}
		},
	);
	await setup("map", [1280, 800], chainApi(), VARIABLES);
	await expect.element(page.getByText("Couldn’t draw the map")).toBeVisible();
	vi.unstubAllGlobals();
	await page.getByRole("button", { name: "Retry" }).click();
	await expect.element(box("b")).toBeVisible();
});
