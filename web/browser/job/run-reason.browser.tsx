import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { JobRunSheet } from "@/pages/job/JobRunSheet";

import { FakeApi, renderApp } from "../fixture";

test("a failed run's panel says why it failed", async () => {
	const message = "Job has reached the specified backoff limit";
	const api = new FakeApi().on(ResourceService, {
		getJobRun: () => ({ run: { id: "run-1", outcome: JobRunOutcome.FAILED, message } }),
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
			nowMs={Date.now()}
			canWrite
			canceling={false}
			logsHref={() => undefined}
			onCancel={noop}
			onOpenRun={noop}
			onRunAgain={noop}
			runBlocked={undefined}
			onClose={noop}
		/>,
		{ api },
	);
	await expect.element(page.getByRole("dialog").getByText(message, { exact: true })).toBeVisible();
});
