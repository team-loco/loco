import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { JobRunOutcome, JobRunSchema } from "@gen/loco/deployment/v1/job_pb";
import { ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { JobRegions } from "@/pages/job/JobRegions";
import { base, eventsApi } from "../activity/activity-fixture";
import { renderConsole } from "../fixture";

test("a job's region shows when its last run ended and how long it took as two values", async () => {
	const nowMs = Date.now();
	const endMs = nowMs - 8 * 3_600_000;
	const last = create(JobRunSchema, {
		id: "run-1",
		outcome: JobRunOutcome.SUCCEEDED,
		attemptCount: 1,
		startedAt: timestampFromMs(endMs - 312_000),
		finishedAt: timestampFromMs(endMs),
	});
	const regions = ["us-ca-1", "us-va-1"].map((region) => ({
		region,
		status: ResourceStatus.HEALTHY,
		active: undefined,
		last,
		nextMs: nowMs + 3_600_000,
	}));
	await page.viewport(1280, 900);
	await renderConsole(<JobRegions regions={regions} paused={false} nowMs={nowMs} onOpenRun={() => undefined} />, {
		api: eventsApi(),
		route: `${base}?env=production`,
		path: "/org/:orgId/wks/:workspaceId/*",
	});
	const row = page.getByRole("listitem").filter({ hasText: "us-ca-1" });
	await expect.element(row.getByText("8h ago", { exact: true })).toBeVisible();
	await expect.element(row.getByText("took 5m 12s", { exact: true })).toBeVisible();
});
