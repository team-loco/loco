import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";

import { Tour } from "@/pages/splash/Tour";
import { TOUR } from "@/pages/splash/tour-chapters";

import { renderApp } from "../fixture";

const [, scale, observe, rollback] = TOUR.chapters;

/** Headless Chromium has no H.264 decoder, so the recording is a clock the test sets. */
function stubRecording() {
	let time = 0;
	const stubs = [
		vi.spyOn(HTMLMediaElement.prototype, "currentTime", "get").mockImplementation(() => time),
		vi.spyOn(HTMLMediaElement.prototype, "currentTime", "set").mockImplementation((next) => {
			time = next;
		}),
		vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(),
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

test("the recording downloads only once it comes near the screen", async () => {
	stubRecording();
	await renderApp(
		<>
			<div style={{ height: "5000px" }} />
			<Tour />
		</>,
	);
	const video = document.querySelector("video")!;
	expect(video.preload).toBe("none");

	video.scrollIntoView();
	await vi.waitFor(() => {
		expect(video.preload).toBe("auto");
	});
});
