import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { base } from "./controls-fixture";
import { renderShell } from "./controls-fixture";

test("settings scope, mode and color theme respond to keyboard selection and the narrow name stays reachable", async () => {
	await renderShell(`${base}/settings?scope=workspace`);
	const group = page.getByRole("group", { name: "Settings for", exact: true });
	const workspace = group.getByRole("button", { name: "Workspace", exact: true });
	const personal = group.getByRole("button", { name: "Personal", exact: true });
	await expect.element(workspace).toHaveAttribute("aria-pressed", "true");
	await personal.click();
	await expect.element(personal).toHaveAttribute("aria-pressed", "true");
	personal.element().focus();
	await userEvent.keyboard("{ArrowLeft}");
	await expect.element(workspace).toHaveFocus();
	await userEvent.keyboard(" ");
	await expect.element(workspace).toHaveAttribute("aria-pressed", "true");
	await personal.click();
	const modes = page.getByRole("radiogroup", { name: "Mode", exact: true });
	await modes.getByRole("radio", { name: "Dark", exact: true }).click();
	await expect.element(document.documentElement).toHaveClass(/\bdark\b/);
	await modes.getByRole("radio", { name: "System", exact: true }).click();
	await expect.element(document.documentElement).not.toHaveClass(/\bdark\b/);
	const themes = page.getByRole("radiogroup", { name: "Color theme", exact: true });
	const loco = themes.getByRole("radio", { name: "Loco", exact: true });
	await expect.element(themes.getByRole("radio", { name: "Solarized", exact: true })).toBeVisible();
	loco.element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.element(themes.getByRole("radio", { name: "Catppuccin", exact: true })).toHaveFocus();
	await expect.element(themes.getByRole("radio", { name: "Catppuccin", exact: true })).toBeChecked();
	await userEvent.keyboard("{ArrowLeft}");
	await expect.element(loco).toBeChecked();
	await page.viewport(390, 844);
	await workspace.click();
	const name = page.getByRole("textbox", { name: "Name", exact: true });
	await expect.element(name).toHaveValue("shared");
	await expect
		.poll(() => {
			window.scrollTo(0, document.documentElement.scrollHeight);
			return scrollY;
		})
		.toBeGreaterThan(0);
	name.element().focus();
	name.element().scrollIntoView({ block: "nearest" });
	await expect
		.poll(() => {
			const box = name.element().getBoundingClientRect();
			return box.top >= 0 && box.bottom <= innerHeight;
		})
		.toBe(true);
});
