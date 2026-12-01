import { useState } from "react";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { CommandFields, type CommandValue } from "@/components/design/CommandFields";
import { renderApp } from "../fixture";

const imageDefaults = { entrypoint: ["/image/start"], cmd: ["serve", "hello world"] };

function Commands({ defaults = imageDefaults }) {
	const [value, setValue] = useState<CommandValue>({ command: "", args: "" });
	return (
		<CommandFields
			value={value}
			defaults={defaults}
			onChange={(patch) => {
				setValue((current) => ({ ...current, ...patch }));
			}}
		/>
	);
}

test("image defaults are placeholders and CMD applies only with an empty command", async () => {
	await renderApp(<Commands />);
	const command = page.getByRole("textbox", { name: "Command", exact: true });
	const args = page.getByRole("textbox", { name: "Arguments", exact: true });
	await expect.element(command).toHaveValue("");
	await expect.element(args).toHaveValue("");
	await expect.element(command).toHaveAttribute("placeholder", "/image/start");
	await expect.element(args).toHaveAttribute("placeholder", "serve\nhello world");
	await command.fill("/custom/start");
	await expect.element(args).toHaveAttribute("placeholder", "No arguments");
	await expect
		.element(page.getByText("One entry per line. Passed to the command; empty passes no arguments."))
		.toBeVisible();
	await args.fill("--custom");
	await expect.element(args).toHaveValue("--custom");
	await command.fill("\n \n");
	await expect.element(args).toHaveAttribute("placeholder", "serve\nhello world");
	await args.fill("");
	await expect.element(args).toHaveValue("");
});

test("missing defaults retain the image hints", async () => {
	await renderApp(<Commands defaults={{ entrypoint: [], cmd: [] }} />);
	await expect
		.element(page.getByRole("textbox", { name: "Command", exact: true }))
		.toHaveAttribute("placeholder", "Uses the image's ENTRYPOINT");
	await expect
		.element(page.getByRole("textbox", { name: "Arguments", exact: true }))
		.toHaveAttribute("placeholder", "Uses the image's CMD");
});
