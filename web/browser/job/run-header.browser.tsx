import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, onTestFinished, test } from "vitest";
import { page } from "vitest/browser";
import { JobRunSheet } from "@/pages/job/JobRunSheet";
import { FakeApi, renderApp } from "../fixture";

// The header shows the last eight characters; zero is the widest of them.
const RUN_ID = "0198f2c4-7b1e-7c3a-9d52-6a1f00000000";

function overlaps(a: DOMRect, b: DOMRect) {
	return a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom;
}

test.each([
	{ width: 320, rootFont: 16 },
	{ width: 390, rootFont: 16 },
	{ width: 430, rootFont: 16 },
	{ width: 320, rootFont: 20 },
	{ width: 430, rootFont: 20 },
	{ width: 1280, rootFont: 16 },
])("the run's header buttons cover nothing at $width px with a $rootFont px root font", async ({ width, rootFont }) => {
	await page.viewport(width, 800);
	document.documentElement.style.fontSize = `${String(rootFont)}px`;
	onTestFinished(() => {
		document.documentElement.style.fontSize = "";
	});
	const api = new FakeApi().on(ResourceService, {
		getJobRun: () => ({
			run: { id: RUN_ID, jobName: "backup", outcome: JobRunOutcome.SUCCEEDED, attemptCount: 2 },
		}),
	});
	const noop = () => {};
	await renderApp(
		<JobRunSheet
			runId={RUN_ID}
			runIds={[RUN_ID]}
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
	const badge = page.getByText("Succeeded on retry", { exact: true });
	await expect.element(badge).toBeVisible();
	const dialog = page.getByRole("dialog").element().getBoundingClientRect();
	const texts = [page.getByRole("heading", { name: "Run 00000000" }), badge].map((l) =>
		l.element().getBoundingClientRect(),
	);
	for (const name of ["Run again", "Newer run", "Older run", "Close"]) {
		const button = page.getByRole("button", { name, exact: true }).element().getBoundingClientRect();
		expect(button.right, name).toBeLessThanOrEqual(dialog.right);
		for (const text of texts) expect(overlaps(button, text), name).toBe(false);
	}
	// The sheet at its full width holds the longest badge and the buttons on one line.
	if (width === 1280) {
		const again = page.getByRole("button", { name: "Run again", exact: true }).element().getBoundingClientRect();
		expect(again.top).toBeLessThan(texts[0]!.bottom);
		expect(again.bottom).toBeGreaterThan(texts[0]!.top);
	}
});
