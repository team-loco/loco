import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { render } from "vitest-browser-react";

import { PartialError } from "@/components/design/ErrorState";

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
	const button = page.getByRole("button");
	await button.click();
	await expect.element(button).toMatchTextContent("Retrying");
	await expect.element(button).toHaveAttribute("aria-disabled", "true");
	await expect.element(button).toHaveFocus();
	await button.click({ force: true });
	expect(retries).toBe(1);
	load.resolve(undefined);
	await expect.element(button).not.toHaveAttribute("aria-disabled", "true");
	await expect.element(button).toHaveFocus();
});
