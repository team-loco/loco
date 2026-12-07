import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { controlsApi, renderControls } from "./controls-fixture";

for (const view of ["logs", "metrics", "traces", "activity"] as const)
	for (const fixed of [false, true])
		test(`${view}: Refresh waits for pending reads and ${fixed ? "preserves fixed bounds" : "moves a relative window"}`, async () => {
			const api = controlsApi();
			const held = api.hold<Record<string, never>>();
			let holding = false;
			const ends: unknown[] = [];
			const answer = async (endTime: unknown) => {
				ends.push(endTime);
				if (holding) return await held.response;
				return {};
			};
			if (view === "activity") api.on(EventService, { listEvents: async (req) => await answer(req.endTime) });
			else if (view === "logs")
				api.on(ObservabilityService, { queryLogs: async (req) => await answer(req.params!.endTime) });
			else if (view === "metrics")
				api.on(ObservabilityService, { queryMetrics: async (req) => await answer(req.params!.endTime) });
			else api.on(ObservabilityService, { listTraces: async (req) => await answer(req.params!.endTime) });
			const end = Date.now() - 3_600_000;
			let query = `&view=${view === "activity" ? "metrics" : view}`;
			if (fixed) query += `&from=${end - 3_600_000}&to=${end}`;
			if (view === "activity") query += "&q=@resource:controls-pilot";
			await renderControls(api, query);
			await expect.poll(() => ends.length).toBeGreaterThan(0);
			const first = ends[0];
			const refresh = page.getByRole("button", { name: "Refresh", exact: true });
			await expect.element(refresh).toBeEnabled();
			holding = true;
			const reads = ends.length;
			await refresh.click();
			await expect.poll(() => ends.length).toBeGreaterThan(reads);
			await expect.element(refresh).toBeDisabled();
			holding = false;
			held.release({});
			await expect.element(refresh).toBeEnabled();
			if (fixed) expect(ends.at(-1)).toEqual(first);
			else {
				const ms = (value: unknown) => {
					const timestamp = value as ReturnType<typeof timestampFromMs>;
					return Number(timestamp.seconds) * 1000 + timestamp.nanos / 1_000_000;
				};
				expect(ms(ends.at(-1))).toBeGreaterThan(ms(first));
			}
			await page.elementLocator(document.querySelector("[data-time-range-picker]")!).click();
			if (view === "logs")
				await expect.element(page.getByRole("button", { name: fixed ? "Live" : "Pause", exact: true })).toBeVisible();
			else if (view === "traces")
				await expect.element(page.getByRole("button", { name: "Live", exact: true })).toBeVisible();
			else expect(document.querySelectorAll("[data-live-button]")).toHaveLength(0);
		});
