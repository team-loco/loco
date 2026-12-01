import { expect, onTestFinished, test } from "vitest";
import { page } from "vitest/browser";
import { renderApp } from "../fixture";

test("test finish callbacks retain their mounted UI, URL and storage until they release their resources", async () => {
	await renderApp(<h1>Lifecycle fixture</h1>, { route: "/?fixture=lifecycle" });
	localStorage.setItem("fixture-lifecycle", "active");
	onTestFinished(() => {
		expect(page.getByRole("heading", { name: "Lifecycle fixture", exact: true }).elements()).toHaveLength(1);
		expect(new URLSearchParams(location.search).get("fixture")).toBe("lifecycle");
		expect(localStorage.getItem("fixture-lifecycle")).toBe("active");
	});
});

test("the next test starts with the previous UI, URL and storage cleared", () => {
	expect(page.getByRole("heading", { name: "Lifecycle fixture", exact: true }).elements()).toHaveLength(0);
	expect(new URLSearchParams(location.search).has("fixture")).toBe(false);
	expect(localStorage.getItem("fixture-lifecycle")).toBeNull();
});
