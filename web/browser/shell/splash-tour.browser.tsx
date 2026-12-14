import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";

import { Tour } from "@/pages/splash/Tour";
import { TOUR } from "@/pages/splash/tour-chapters";

import { renderApp } from "../fixture";

const [, scale, observe, rollback] = TOUR.chapters;

/** Headless Chromium has no H.264 decoder, so the recording is a clock the test sets. */
function stubRecording() {
	let time = 0;
	let refused = false;
	const stubs = [
		vi.spyOn(HTMLMediaElement.prototype, "currentTime", "get").mockImplementation(() => time),
		vi.spyOn(HTMLMediaElement.prototype, "currentTime", "set").mockImplementation((next) => {
			time = next;
		}),
		vi.spyOn(HTMLMediaElement.prototype, "play").mockImplementation(async () => {
			await Promise.resolve();
			if (refused) throw new DOMException("blocked", "NotAllowedError");
		}),
		vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => undefined),
	];
	onTestFinished(() => {
		for (const stub of stubs) stub.mockRestore();
	});
	const [, , play, pause] = stubs;
	return {
		play,
		pause,
		/** Moves the recording's clock the way playback would. */
		advanceTo(next: number) {
			time = next;
			document.querySelector("video")!.dispatchEvent(new Event("seeked"));
		},
		time: () => time,
		/** Makes the browser refuse (or allow) the next play request. */
		refusePlay(refuse: boolean) {
			refused = refuse;
		},
	};
}

test("picking a chapter jumps the recording to its start and plays from there", async () => {
	const recording = stubRecording();
	await renderApp(<Tour />);
	await expect.element(page.getByRole("tab", { name: "Deploy" })).toHaveAttribute("aria-selected", "true");

	await page.getByRole("tab", { name: "Scale" }).click();
	await expect.element(page.getByRole("tab", { name: "Scale" })).toHaveAttribute("aria-selected", "true");
	await expect.element(page.getByRole("tab", { name: "Deploy" })).toHaveAttribute("aria-selected", "false");
	await vi.waitFor(() => {
		expect(recording.time()).toBe(scale.start);
		expect(recording.play).toHaveBeenCalled();
	});
	await expect.element(page.getByRole("button", { name: "Pause" })).toBeVisible();

	recording.advanceTo(scale.start + 9);
	await page.getByRole("tab", { name: "Scale" }).click();
	await vi.waitFor(() => {
		expect(recording.time()).toBe(scale.start);
	});

	await page.getByRole("tab", { name: "Roll back" }).click();
	await vi.waitFor(() => {
		expect(recording.time()).toBe(rollback.start);
	});
});

test("the selected chapter follows the recording as it plays", async () => {
	const recording = stubRecording();
	await renderApp(<Tour />);
	recording.advanceTo(observe.start + 1);
	await expect.element(page.getByRole("tab", { name: "Observe" })).toHaveAttribute("aria-selected", "true");
	recording.advanceTo(2);
	await expect.element(page.getByRole("tab", { name: "Deploy" })).toHaveAttribute("aria-selected", "true");
});

test("the play button and a click on the recording pause and resume it", async () => {
	const recording = stubRecording();
	await renderApp(<Tour />);
	// The suite runs with reduced motion on, so the tour waits for a click.
	await expect.element(page.getByRole("button", { name: "Play" })).toBeVisible();
	expect(recording.play).not.toHaveBeenCalled();

	await page.getByRole("button", { name: "Play" }).click();
	await expect.element(page.getByRole("button", { name: "Pause" })).toBeVisible();
	await vi.waitFor(() => {
		expect(recording.play).toHaveBeenCalledTimes(1);
	});

	await page.getByRole("button", { name: "Pause" }).click();
	await expect.element(page.getByRole("button", { name: "Play" })).toBeVisible();
	expect(recording.pause).toHaveBeenCalled();

	await page.getByLabelText(/A recording of Loco/).click();
	await expect.element(page.getByRole("button", { name: "Pause" })).toBeVisible();
});

function prefersReducedMotion(reduce: boolean) {
	const matchMedia = window.matchMedia.bind(window);
	const media = vi.spyOn(window, "matchMedia").mockImplementation((query) => {
		const result = matchMedia(query);
		if (query === "(prefers-reduced-motion: reduce)") Object.defineProperty(result, "matches", { value: reduce });
		return result;
	});
	onTestFinished(() => {
		media.mockRestore();
	});
}

async function renderFarBelow() {
	await renderApp(
		<>
			<div style={{ height: "5000px" }} />
			<Tour />
		</>,
	);
	return document.querySelector("video")!;
}

test("the recording downloads only once it comes near the screen", async () => {
	stubRecording();
	prefersReducedMotion(false);
	const video = await renderFarBelow();
	expect(video.preload).toBe("none");

	video.scrollIntoView();
	await vi.waitFor(() => {
		expect(video.preload).toBe("auto");
	});
});

test("with reduced motion the recording waits for play before downloading", async () => {
	stubRecording();
	prefersReducedMotion(true);
	const video = await renderFarBelow();

	// Every observer has reported by two frames after this one sees the video.
	const seen = new Promise<void>((resolve) => {
		new IntersectionObserver((entries) => {
			if (entries.some((e) => e.isIntersecting)) resolve();
		}).observe(video);
	});
	video.scrollIntoView();
	await seen;
	await new Promise((frame) => requestAnimationFrame(() => requestAnimationFrame(frame)));
	expect(video.preload).toBe("none");
});

test("the button reads Play when the browser refuses to start the recording", async () => {
	const recording = stubRecording();
	recording.refusePlay(true);
	await renderApp(<Tour />);

	await page.getByRole("button", { name: "Play" }).click();
	await vi.waitFor(() => {
		expect(recording.play).toHaveBeenCalledTimes(1);
	});
	await expect.element(page.getByRole("button", { name: "Play" })).toBeVisible();

	recording.refusePlay(false);
	await page.getByRole("button", { name: "Play" }).click();
	await expect.element(page.getByRole("button", { name: "Pause" })).toBeVisible();
});
