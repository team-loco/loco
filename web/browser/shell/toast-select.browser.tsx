import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";
import { Toaster } from "@/components/design/Sonner";
import { ThemeContext } from "@/lib/theme-context";
import { toast } from "@/lib/toast";
import { renderApp, staticTheme } from "../fixture";

test("a pointer dragged slowly across a toast's text leaves the text selectable and the toast in place", async () => {
	await renderApp(
		<ThemeContext value={staticTheme}>
			<Toaster />
		</ThemeContext>,
	);
	// Synthetic pointers have no active pointer to capture.
	vi.spyOn(Element.prototype, "setPointerCapture").mockImplementation(() => {});
	onTestFinished(() => {
		toast.dismiss();
		vi.restoreAllMocks();
	});
	toast.error("Couldn’t save the variables", { description: "Request ID 01a2-copy-me" });
	const text = page.getByText("Request ID 01a2-copy-me", { exact: true });
	await expect.element(text).toBeVisible();
	const element = text.element();
	const card = element.closest<HTMLElement>("[data-sonner-toast]");
	if (card === null) throw new Error("toast card not found");
	const { left, top } = element.getBoundingClientRect();
	const at = (x: number) => ({ bubbles: true, pointerId: 1, button: 0, clientX: left + x, clientY: top + 5 });
	element.dispatchEvent(new PointerEvent("pointerdown", at(1)));
	for (const x of [3, 6, 12, 40]) {
		element.dispatchEvent(new PointerEvent("pointermove", at(x)));
		await new Promise((resolve) => setTimeout(resolve, 20));
	}
	await expect.poll(() => getComputedStyle(card).userSelect).not.toBe("none");
	expect(card.style.getPropertyValue("--swipe-amount-x")).toMatch(/^(0px)?$/);
	element.dispatchEvent(new PointerEvent("pointerup", at(40)));
	await expect.element(text).toBeVisible();
});
