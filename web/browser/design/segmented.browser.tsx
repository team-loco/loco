/// <reference types="@vitest/browser-playwright" />
import { useState } from "react";
import { afterAll, beforeAll, expect, onTestFinished, test } from "vitest";
import { cdp, page, userEvent } from "vitest/browser";
import { render } from "vitest-browser-react";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";

// The suite runs with reduced motion, which turns the thumb's slide off.
async function emulateMotion(value: "no-preference" | "reduce") {
	await cdp().send("Emulation.setEmulatedMedia", {
		features: [{ name: "prefers-reduced-motion", value }],
	});
}
beforeAll(async () => {
	await emulateMotion("no-preference");
});
afterAll(async () => {
	await emulateMotion("reduce");
});

function Toggle() {
	const [value, setValue] = useState("ws");
	const [loaded, setLoaded] = useState(false);
	return (
		<>
			<button
				type="button"
				onClick={() => {
					setLoaded(true);
				}}
			>
				Load counts
			</button>
			<ToggleGroup
				variant="segmented"
				aria-label="Owner"
				value={[value]}
				onValueChange={(v: string[]) => {
					setValue(v[0] ?? value);
				}}
			>
				{["org", "ws", "user"].map((key) => (
					<ToggleGroupItem key={key} value={key} count={loaded ? 12 : undefined}>
						{key}
					</ToggleGroupItem>
				))}
			</ToggleGroup>
		</>
	);
}

/** The distinct transforms the thumb wears on its way, until stopped: a slide is many, a snap at most a frame or two. */
function trackThumb(group: Element) {
	const transforms = new Set<string>();
	let running = true;
	const frame = () => {
		const thumb = group.querySelector<HTMLElement>('[data-slot="segmented-indicator"]');
		const transform = thumb?.style.transform ?? "none";
		if (transform !== "none" && transform !== "") transforms.add(transform);
		if (running) requestAnimationFrame(frame);
	};
	frame();
	onTestFinished(() => {
		running = false;
	});
	return {
		stop: async () => {
			await new Promise((resolve) => setTimeout(resolve, 500));
			running = false;
			return transforms.size;
		},
	};
}

test("the thumb snaps when counts load into the toggle", async () => {
	await render(<Toggle />);
	const group = page.getByRole("group", { name: "Owner", exact: true });
	await expect.element(group.getByRole("button", { name: "ws" })).toHaveAttribute("aria-pressed", "true");
	const track = trackThumb(group.element());
	await userEvent.click(page.getByRole("button", { name: "Load counts" }));
	// A snap shows at most a frame or two of correction; a slide runs about ten frames.
	expect(await track.stop()).toBeLessThan(3);
});

test("the thumb slides to a clicked segment", async () => {
	await render(<Toggle />);
	const group = page.getByRole("group", { name: "Owner", exact: true });
	await expect.element(group.getByRole("button", { name: "ws" })).toHaveAttribute("aria-pressed", "true");
	const track = trackThumb(group.element());
	await group.getByRole("button", { name: "user" }).click();
	expect(await track.stop()).toBeGreaterThan(0);
});
