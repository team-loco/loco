import { create } from "@bufbuild/protobuf";
import { useState } from "react";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { ResourceOutputsSchema } from "@gen/loco/resource/v1/resource_pb";
import { VariableReferenceInput } from "@/components/VariableReferenceInput";
import { referenceGroups } from "@/pages/resource/variables";

import { renderApp } from "../fixture";

const references = {
	groups: referenceGroups(
		"production",
		["SESSION_KEY"],
		[
			create(ResourceOutputsSchema, {
				resourceId: "res-split",
				resourceSlug: "split",
				outputs: [{ key: "PRIVATE_URL", value: "http://split:8080", builtIn: true }],
			}),
		],
	),
	environment: "production",
	manageHref: "/secrets",
};

function ValueField({ initial }: { initial: string }) {
	const [value, setValue] = useState(initial);
	return <VariableReferenceInput aria-label="Value" value={value} onValue={setValue} references={references} />;
}

async function caretBetweenHyphens() {
	await renderApp(<ValueField initial="prefix--suffix" />);
	const input = page.getByLabelText("Value");
	await userEvent.click(input);
	await userEvent.keyboard("{Home}");
	await userEvent.keyboard("{ArrowRight}".repeat(7));
	return input;
}

test("a reference chosen with the keyboard lands at the caret", async () => {
	const input = await caretBetweenHyphens();
	await userEvent.keyboard("$");
	await expect.element(page.getByRole("option", { name: "SESSION_KEY secret" })).toBeVisible();
	const option = page.getByRole("option", { name: "SESSION_KEY secret" });
	await userEvent.keyboard("{ArrowDown}");
	await expect.element(option).toHaveAttribute("aria-selected", "false");
	await userEvent.keyboard("{ArrowUp}");
	await expect.element(option).toHaveAttribute("aria-selected", "true");
	await userEvent.keyboard("{Enter}");
	await expect.element(input).toHaveValue("prefix-${{ secrets.SESSION_KEY }}-suffix");
	await expect.element(input).toHaveFocus();
});

test("a reference chosen with the mouse lands at the caret", async () => {
	const input = await caretBetweenHyphens();
	await userEvent.keyboard("$");
	await page.getByRole("option", { name: "SESSION_KEY secret" }).click();
	await expect.element(input).toHaveValue("prefix-${{ secrets.SESSION_KEY }}-suffix");
});

test("Escape closes the picker and keeps the typed input and focus", async () => {
	const input = await caretBetweenHyphens();
	await userEvent.keyboard("$");
	await expect.element(page.getByRole("dialog", { name: "Add a reference" })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("dialog", { name: "Add a reference" })).not.toBeInTheDocument();
	await expect.element(input).toHaveValue("prefix-$-suffix");
	await expect.element(input).toHaveFocus();
});

test("a word that is not a reference stays as typed without opening the picker", async () => {
	await renderApp(<ValueField initial="" />);
	const input = page.getByLabelText("Value");
	await userEvent.click(input);
	await userEvent.keyboard("$PATH");
	await expect.element(input).toHaveValue("$PATH");
	await expect.element(page.getByRole("dialog", { name: "Add a reference" })).not.toBeInTheDocument();
});

test("the insert button searches the references and inserts at the caret", async () => {
	await renderApp(<ValueField initial="prefix--suffix" />);
	const input = page.getByLabelText("Value");
	await userEvent.click(input);
	await userEvent.keyboard("{Home}");
	await page.getByRole("button", { name: "Insert reference into Value" }).click();
	const search = page.getByPlaceholder("Search secrets and resources");
	await userEvent.fill(search, "no-match");
	await expect.element(page.getByText("No matches found.")).toBeVisible();
	await userEvent.fill(search, "SESSION_KEY");
	await page.getByRole("option", { name: "SESSION_KEY secret" }).click();
	await expect.element(input).toHaveValue("${{ secrets.SESSION_KEY }}prefix--suffix");
});

test("a variable name suggests secrets and keeps what was typed unless one is chosen", async () => {
	const onReference = vi.fn();
	function NameField() {
		const [name, setName] = useState("");
		return (
			<VariableReferenceInput
				aria-label="Name"
				value={name}
				onValue={setName}
				references={references}
				onReference={onReference}
			/>
		);
	}
	await renderApp(<NameField />);
	const input = page.getByLabelText("Name");
	await userEvent.click(input);
	await userEvent.keyboard("session");
	await expect.element(page.getByRole("dialog", { name: "Add a reference" })).toBeVisible();
	await userEvent.keyboard("{Enter}");
	await expect.element(page.getByRole("dialog", { name: "Add a reference" })).not.toBeInTheDocument();
	await expect.element(input).toHaveValue("session");
	expect(onReference).not.toHaveBeenCalled();
	await userEvent.clear(input);
	await userEvent.keyboard("session{ArrowDown}{Enter}");
	expect(onReference).toHaveBeenCalledExactlyOnceWith("SESSION_KEY", "${{ secrets.SESSION_KEY }}");
});
