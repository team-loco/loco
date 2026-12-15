import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { DeploymentStatus, PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { progressFixture, renderProgress } from "./progress-fixture";

const panel = (name: string) => page.getByRole("region", { name, exact: true });

test("closing and reopening the build log keeps its lines and its stream while lines keep arriving", async () => {
	const f = progressFixture(DeploymentStatus.BUILDING);
	f.current.placements[0]!.status = PlacementStatus.PENDING;
	f.api.on(BuildService, {
		getBuild: () => ({
			build: {
				id: "build-1",
				resourceId: "res-0",
				status: BuildStatus.RUNNING,
				createdAt: timestampFromMs(Date.now()),
			},
		}),
	});
	const lines = f.api.hold<never>();
	let sent = 0;
	const line = (body: string) => ({
		event: { case: "entry" as const, value: { timestamp: timestampFromMs(Date.now()), body } },
	});
	let next = Promise.withResolvers<void>();
	f.api.on(ObservabilityService, {
		async *tailLogs() {
			for (;;) {
				yield line(`line ${(++sent).toString()}`);
				await Promise.race([next.promise, lines.response]);
				next = Promise.withResolvers<void>();
			}
		},
	});
	await renderProgress(f);
	const p = panel("Building");
	const build = p.getByRole("button", { name: /^Build\s*,/ });
	await expect.element(p.getByText("line 1", { exact: true })).toBeVisible();
	const first = p.getByText("line 1", { exact: true }).element();

	await build.click();
	await expect.element(build).toHaveAttribute("aria-expanded", "false");
	next.resolve();
	await build.click();
	await expect.element(build).toHaveAttribute("aria-expanded", "true");
	await expect.element(p.getByText("line 2", { exact: true })).toBeVisible();
	expect(p.getByText("line 1", { exact: true }).element()).toBe(first);
	expect(f.api.requests(ObservabilityService, "tailLogs")).toHaveLength(1);
});
