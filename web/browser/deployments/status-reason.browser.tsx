import { create } from "@bufbuild/protobuf";
import { BuildStatus } from "@gen/loco/build/v1/build_pb";
import { DeploymentStatus, ProblemSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { historyFixture, renderHistory } from "./history-fixture";

const BUILD_ERROR = "RUN go build ./cmd/api exited with code 1";
const PROBLEM = "The build failed. Check the build logs for details.";

const section = () => page.getByRole("region", { name: "History", exact: true });
const tooltip = () => document.querySelector('[data-slot="tooltip-content"]')?.textContent;
const badge = (label: string) => section().getByText(label, { exact: true }).first();

function failedDeployments() {
	const fixture = historyFixture();
	const [, explained, unexplained] = fixture.deployments;
	explained!.status = DeploymentStatus.FAILED;
	explained!.placements[0]!.problem = create(ProblemSchema, { reason: "build_failed", message: PROBLEM });
	unexplained!.status = DeploymentStatus.CANCELED;
	return fixture;
}

test("a failed deployment's status shows its reason on hover and on keyboard focus", async () => {
	await renderHistory(failedDeployments());
	await expect.element(badge("Failed")).toBeVisible();
	expect(tooltip()).toBeUndefined();
	await badge("Failed").hover();
	await expect.poll(tooltip).toBe(PROBLEM);
	await userEvent.unhover(badge("Failed"));
	await expect.poll(tooltip).toBeUndefined();
	// The copy button of the row's ID is the stop before the status.
	(section().getByRole("button", { name: "Copy deployment ID" }).elements()[1] as HTMLElement).focus();
	await userEvent.tab();
	await expect.element(badge("Failed")).toHaveFocus();
	await expect.poll(tooltip).toBe(PROBLEM);
});

test("a status without a reason has no tooltip and takes no focus", async () => {
	await renderHistory(failedDeployments());
	await expect.element(badge("Canceled")).not.toHaveAttribute("tabindex");
	await badge("Canceled").hover();
	await expect.element(badge("Canceled")).toHaveAttribute("data-trigger-disabled");
	expect(tooltip()).toBeUndefined();
});

test("a failed build's status shows its reason and a click on it still opens the row", async () => {
	await renderHistory();
	await section().getByRole("tab", { name: "Builds", exact: true }).click();
	await badge("Failed").hover();
	await expect.poll(tooltip).toBe(BUILD_ERROR);
	await badge("Failed").click();
	await expect.element(section().getByRole("heading", { name: "Logs", exact: true })).toBeVisible();
});

test("a long build message stays inside the window and scrolls under the pointer", async () => {
	const fixture = historyFixture();
	const failed = fixture.builds.find((build) => build.status === BuildStatus.FAILED)!;
	const lines = Array.from({ length: 30 }, (_, i) => `cmd/api/main.go:${String(i + 1)}: undefined: handler`);
	failed.message = lines.join("\n");
	await renderHistory(fixture);
	await section().getByRole("tab", { name: "Builds", exact: true }).click();
	await badge("Failed").hover();
	await expect.poll(tooltip).toBe(failed.message);
	const popup = document.querySelector<HTMLElement>('[data-slot="tooltip-content"]')!;
	await userEvent.hover(popup);
	popup.scrollTop = popup.scrollHeight;
	expect(popup.scrollTop).toBeGreaterThan(0);
	await expect.poll(() => popup.getBoundingClientRect().top).toBeGreaterThanOrEqual(0);
	expect(popup.getBoundingClientRect().bottom).toBeLessThanOrEqual(window.innerHeight);
	expect(tooltip()).toBe(failed.message);
});
