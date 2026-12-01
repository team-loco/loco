import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";
import { Toaster } from "@/components/design/Sonner";
import { ThemeContext } from "@/lib/theme-context";
import { toast } from "@/lib/toast";
import { watchForUpdates } from "@/lib/update-check";
import { renderApp } from "../fixture";

test("version checks deduplicate notifications, respect dismissal and remove them on rollback", async () => {
	await renderApp(
		<ThemeContext
			value={{ theme: "light", mode: "light", color: "loco", setMode: () => undefined, setColor: () => undefined }}
		>
			<Toaster />
		</ThemeContext>,
	);
	const meta = document.createElement("meta");
	meta.name = "loco-version";
	meta.content = "sha-running";
	document.head.append(meta);
	let version = meta.content;
	const fetch = vi.spyOn(window, "fetch");
	// The production watcher lives for the document's lifetime; remove only its listeners and interval after this test.
	const listen = vi.spyOn(document, "addEventListener");
	const interval = vi.spyOn(window, "setInterval");
	onTestFinished(() => {
		for (const [type, listener] of listen.mock.calls) {
			if (type === "visibilitychange") document.removeEventListener(type, listener);
		}
		for (const result of interval.mock.results) clearInterval(result.value as number);
		meta.remove();
		toast.dismiss();
		vi.restoreAllMocks();
	});
	watchForUpdates();
	const check = async () => {
		fetch.mockResolvedValue(Response.json({ version }));
		const count = fetch.mock.calls.length;
		document.dispatchEvent(new Event("visibilitychange"));
		await expect.poll(() => fetch.mock.calls.length).toBe(count + 1);
		await new Promise<void>((resolve) => {
			requestAnimationFrame(() => {
				requestAnimationFrame(() => {
					resolve();
				});
			});
		});
	};
	const notice = () => page.getByText("Loco has been updated", { exact: true });
	await check();
	await expect.element(notice()).not.toBeInTheDocument();
	version = "sha-newer";
	await check();
	await expect.element(notice()).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Reload" })).toBeVisible();
	await check();
	await expect.element(notice()).toHaveLength(1);
	await page.getByRole("button", { name: "Close toast" }).click();
	await expect.element(notice()).not.toBeInTheDocument();
	await check();
	await expect.element(notice()).not.toBeInTheDocument();
	version = "sha-newest";
	await check();
	await expect.element(notice()).toBeVisible();
	version = meta.content;
	await check();
	await expect.element(notice()).not.toBeInTheDocument();
});
