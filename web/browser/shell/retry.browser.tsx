import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { render } from "vitest-browser-react";

import { queryJobActivity } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { ErrorState, PartialError } from "@/components/design/ErrorState";
import { base, eventsApi } from "../activity/activity-fixture";
import { renderConsole } from "../fixture";

test("Retry is busy and keeps focus until the load ends", async () => {
	const load = Promise.withResolvers<undefined>();
	let retries = 0;
	await render(
		<PartialError
			title="Couldn’t load problems"
			detail="Some activity is missing or out of date."
			error={new Error("boom")}
			onRetry={async () => {
				retries += 1;
				await load.promise;
			}}
		/>,
	);
	const button = page.getByRole("button", { name: /Retry/ });
	await button.click();
	await expect.element(button).toHaveAttribute("aria-busy", "true");
	await expect.element(button).toHaveAttribute("aria-disabled", "true");
	await expect.element(button).toHaveFocus();
	await button.click({ force: true });
	expect(retries).toBe(1);
	load.resolve(undefined);
	await expect.element(button).not.toHaveAttribute("aria-disabled", "true");
	await expect.element(button).toHaveFocus();
});

test.each([
	["outline", PartialError],
	["solid", ErrorState],
] as const)("a busy %s Retry looks disabled under the pointer", async (_, Shown) => {
	const load = Promise.withResolvers<undefined>();
	await renderConsole(
		<Shown
			title="Couldn’t load problems"
			detail="Some activity is missing or out of date."
			what="problems"
			rpc={queryJobActivity}
			error={new Error("boom")}
			onRetry={async () => {
				await load.promise;
			}}
		/>,
		{ api: eventsApi(), route: `${base}?env=production`, path: "/org/:orgId/wks/:workspaceId/*" },
	);
	const button = page.getByRole("button", { name: /Retry/ });
	const settled = async () =>
		await Promise.all(
			button
				.element()
				.getAnimations()
				.map(async (a) => await a.finished),
		);
	await button.unhover();
	await settled();
	const style = getComputedStyle(button.element());
	const border = style.borderColor;
	await button.click();
	await expect.element(button).toHaveAttribute("aria-busy", "true");
	await settled();
	expect(button.element().matches(":hover")).toBe(true);
	expect(style.opacity).toBe("0.45");
	expect(style.borderColor).toBe(border);
	load.resolve(undefined);
});
