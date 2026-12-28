import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { JobRunSheet } from "@/pages/job/JobRunSheet";
import { FakeApi, renderApp } from "../fixture";

test("a run's log with more lines than it shows says so", async () => {
	const at = Date.now() - 60_000;
	const attempt = { podName: "backup-abc12", startedAt: timestampFromMs(at), finishedAt: timestampFromMs(at + 1000) };
	const api = new FakeApi()
		.on(ResourceService, {
			getJobRun: () => ({
				run: {
					id: "run-1",
					jobName: "backup",
					outcome: JobRunOutcome.SUCCEEDED,
					scheduledAt: timestampFromMs(at),
					startedAt: attempt.startedAt,
					finishedAt: attempt.finishedAt,
					attemptCount: 1,
					attempts: [attempt],
				},
			}),
		})
		.on(ObservabilityService, {
			queryLogs: () => ({
				entries: ["dump started", "dump finished"].map((body) => ({ timestamp: timestampFromMs(at), body })),
				nextPageToken: "more",
			}),
		});
	const noop = () => {};
	await renderApp(
		<JobRunSheet
			runId="run-1"
			runIds={["run-1"]}
			imageOf={() => ""}
			timeZone="UTC"
			resourceId="res-1"
			workspaceId="ws-1"
			environmentId="env-1"
			nowMs={at + 60_000}
			canWrite
			canceling={false}
			logsHref={() => "/logs"}
			onCancel={noop}
			onOpenRun={noop}
			onRunAgain={noop}
			runBlocked={undefined}
			onClose={noop}
		/>,
		{ api },
	);
	await expect.element(page.getByText("dump finished", { exact: true })).toBeVisible();
	await expect
		.element(page.getByText("Showing the first 2 lines. Open in Logs for the rest.", { exact: true }))
		.toBeVisible();
});
