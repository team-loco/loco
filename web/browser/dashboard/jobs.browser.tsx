import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { ResourceSchema, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { dashboardApi, desktop, setup } from "./dashboard-fixture";

const job = create(ResourceSchema, {
	id: "res-job",
	workspaceId: "wks-1",
	name: "nightly-recommendations-reindex",
	type: ResourceType.JOB,
	environments: [{ environmentId: "env-1", spec: { spec: { case: "job", value: { schedule: "0 3 * * *" } } } }],
});

test.each([
	{ width: 1280, size: desktop },
	{ width: 390, size: [390, 844] as [number, number] },
])("at $widthpx a scheduled job's next run shows without scrolling", async ({ size }) => {
	const api = dashboardApi().on(ResourceService, {
		listWorkspaceResources: (request) => ({ resources: request.type === ResourceType.JOB ? [job] : [] }),
		queryJobActivity: () => ({
			jobs: [
				{
					resourceId: job.id,
					lastFinishedRun: { id: "run-1", outcome: JobRunOutcome.SUCCEEDED, attemptCount: 1 },
					nextRuns: [timestampFromMs(Date.now() + 5 * 3_600_000)],
				},
			],
		}),
	});
	await setup("dashboard", size, api);
	const table = page.getByRole("table", { name: "Scheduled jobs", exact: true });
	await expect.element(table).toMatchTextContent("Succeeded");
	const scroller = table.element().parentElement!;
	const header = table.getByRole("columnheader", { name: "Next run", exact: true }).element();
	await expect
		.poll(() => header.getBoundingClientRect().right, { message: "Next run is cut off" })
		.toBeLessThanOrEqual(scroller.getBoundingClientRect().right + 1);
	await expect.poll(() => scroller.scrollWidth).toBeLessThanOrEqual(scroller.clientWidth);
});
