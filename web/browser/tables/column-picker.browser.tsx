import { useState } from "react";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { render } from "vitest-browser-react";

import { ColumnPicker } from "@/components/design/ColumnPicker";

const OPTIONS = [{ key: "level", label: "Level" }];

function Harness({ loading }: { loading: boolean }) {
	const [columns, setColumns] = useState<string[]>([]);
	const [added, setAdded] = useState<string[]>([]);
	return (
		<>
			<ColumnPicker
				columns={columns}
				options={OPTIONS}
				onColumns={setColumns}
				loading={loading}
				onAddColumn={(key) => {
					setAdded((current) => [...current, key]);
				}}
			/>
			<output aria-label="Added">{added.join(",")}</output>
		</>
	);
}

async function search(text: string) {
	await page.getByRole("button", { name: "Add a column", exact: true }).click();
	const input = page.getByRole("combobox", { name: "Search columns", exact: true });
	await input.fill(text);
	return input;
}

test("while columns load, an unmatched key shows a status, offers no Add and ignores Enter", async () => {
	await render(<Harness loading />);
	await search("not.loaded");
	await expect.element(page.getByText("Loading columns…")).toBeVisible();
	await expect.element(page.getByRole("option", { name: /^Add attribute/ })).not.toBeInTheDocument();
	await userEvent.keyboard("{Enter}");
	await expect.element(page.getByLabelText("Added")).toHaveTextContent("");
});

test("once columns have loaded, Enter adds an unmatched key", async () => {
	await render(<Harness loading={false} />);
	await search("not.loaded");
	await expect.element(page.getByText("Loading columns…")).not.toBeInTheDocument();
	await expect.element(page.getByRole("option", { name: "Add attribute “not.loaded”", exact: true })).toBeVisible();
	await userEvent.keyboard("{Enter}");
	await expect.element(page.getByLabelText("Added")).toHaveTextContent("not.loaded");
});
