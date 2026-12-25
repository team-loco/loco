import { ClockFormat, TimeDisplay } from "@gen/loco/user/v1/preferences_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { controlsApi, renderControls } from "./controls-fixture";

const picker = () => page.getByRole("dialog", { name: "Time range", exact: true });
async function openRange() {
	await expect.poll(() => document.querySelector("[data-time-range-picker]")).not.toBeNull();
	await page.elementLocator(document.querySelector("[data-time-range-picker]")!).click();
	await expect.element(picker()).toBeVisible();
}

test("12/24-hour and local/UTC inputs convert the repeated DST hour and retain the exact bounds and preferences", async () => {
	const api = controlsApi();
	api.preferences.account.clockFormat = ClockFormat.CLOCK_FORMAT_12_HOUR;
	const start = Date.UTC(2026, 10, 1, 6, 30, 12, 123);
	const end = Date.UTC(2026, 10, 1, 6, 45, 23, 456);
	const { router } = await renderControls(api, `&view=logs&from=${start}&to=${end}`);
	await expect.element(page.getByRole("button", { name: / (AM|PM).* (EST|EDT)/ })).toBeVisible();
	await openRange();
	const from = picker().getByRole("textbox", { name: "From time", exact: true });
	await expect.poll(() => (from.element() as HTMLInputElement).value).toMatch(/\d+:\d{2} (AM|PM)/);
	await picker()
		.getByRole("button", { name: /^Time display/ })
		.click();
	const zone = picker().getByRole("group", { name: "Time zone", exact: true });
	await zone.getByRole("button", { name: "UTC", exact: true }).click();
	await expect.element(from).toHaveValue("6:30 AM");
	const clock = picker().getByRole("group", { name: "Clock", exact: true });
	await clock.getByRole("button", { name: "24-hour", exact: true }).click();
	await expect.element(from).toHaveValue("06:30");
	await clock.getByRole("button", { name: "12-hour", exact: true }).click();
	await expect.element(from).toHaveValue("6:30 AM");
	await expect.poll(() => api.preferences.account.clockFormat).toBe(ClockFormat.CLOCK_FORMAT_12_HOUR);
	await zone.getByRole("button", { name: /^Local/ }).click();
	await expect.element(from).toHaveValue("1:30 AM");
	await zone.getByRole("button", { name: "UTC", exact: true }).click();
	await picker().getByRole("button", { name: "Apply", exact: true }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("from")).toBe(String(start));
	expect(new URLSearchParams(router.state.location.search).get("to")).toBe(String(end));
	await expect.poll(() => api.preferences.account.timeDisplay).toBe(TimeDisplay.UTC);
});

test("calendar Escape restores the date trigger and keyboard selection changes its day without closing the range dialog", async () => {
	await renderControls();
	await openRange();
	await picker().getByRole("tab", { name: "Custom", exact: true }).click();
	const trigger = picker().getByRole("button", { name: "From date", exact: true });
	trigger.element().focus();
	await userEvent.keyboard(" ");
	const calendar = page.getByRole("dialog", { name: "From calendar", exact: true });
	await expect.element(calendar.getByRole("grid")).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(calendar).not.toBeInTheDocument();
	await expect.element(trigger).toHaveFocus();
	await expect.element(picker()).toBeVisible();
	const before = trigger.element().textContent;
	await trigger.click();
	calendar
		.getByRole("grid")
		.getByRole("button", { name: /selected/i })
		.element()
		.focus();
	await userEvent.keyboard("{ArrowLeft}{Enter}");
	await expect.element(calendar).not.toBeInTheDocument();
	await expect.element(picker()).toBeVisible();
	await expect.poll(() => trigger.element().textContent).not.toBe(before);
});

test("a future end date cannot be applied", async () => {
	const { router } = await renderControls();
	await openRange();
	await picker().getByRole("tab", { name: "Custom", exact: true }).click();
	await picker().getByRole("button", { name: "To date", exact: true }).click();
	const calendar = page.getByRole("dialog", { name: "To calendar", exact: true });
	calendar
		.getByRole("grid")
		.getByRole("button", { name: /selected/i })
		.element()
		.focus();
	await userEvent.keyboard("{ArrowRight}{ArrowRight}{Enter}");
	await expect.element(calendar).not.toBeInTheDocument();
	await picker().getByRole("button", { name: "Apply", exact: true }).click();
	await expect.element(picker().getByRole("alert")).toHaveTextContent("The end can't be in the future.");
	expect(new URLSearchParams(router.state.location.search).has("to")).toBe(false);
});

test("an invalid typed range blocks application and correcting it clears the error", async () => {
	await renderControls();
	await openRange();
	const typed = picker().getByRole("textbox", { name: "Type a time range", exact: true });
	await expect.poll(() => typed.element().getAttribute("placeholder")).toBe("Enter a duration…");
	await typed.fill("soon");
	await userEvent.keyboard("{Enter}");
	await expect.element(picker().getByRole("alert")).toHaveLength(1);
	await expect.element(picker().getByRole("alert")).toMatchTextContent(/^Try a span like/);
	await expect.element(typed).toHaveAttribute("aria-invalid", "true");
	await typed.fill("15m");
	await expect.element(picker().getByRole("alert")).not.toBeInTheDocument();
});
