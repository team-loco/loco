import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";

import { Tour } from "@/pages/splash/Tour";
import { TOUR } from "@/pages/splash/tour-chapters";

import { renderApp } from "../fixture";

const [, scale, observe, rollback] = TOUR.chapters;

/** Headless Chromium has no H.264 decoder, so the recording is a clock the test sets. */
function stubRecording() {
	let time = 0;
	let seekableTo: number = TOUR.duration;
	const stubs = [
		vi.spyOn(HTMLMediaElement.prototype, "currentTime", "get").mockImplementation(() => time),
		vi.spyOn(HTMLMediaElement.prototype, "currentTime", "set").mockImplementation((next) => {
			time = next;
		}),
		vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(),
		vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => undefined),
		vi.spyOn(HTMLMediaElement.prototype, "readyState", "get").mockReturnValue(1),
		vi.spyOn(HTMLMediaElement.prototype, "seekable", "get").mockImplementation(() => ({
			length: seekableTo > 0 ? 1 : 0,
			start: () => 0,
			end: () => seekableTo,
		})),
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
		/** How far into the recording the stream can seek; 0 is a host that serves no byte ranges. */
		seekableTo(next: number) {
			seekableTo = next;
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

test("a chapter the stream cannot seek to plays from the whole file fetched once", async () => {
	const recording = stubRecording();
	recording.seekableTo(0);
	const fetched = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(new Blob(["mp4"])));
	const objectUrl = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:tour");
	const revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => undefined);
	onTestFinished(() => {
		fetched.mockRestore();
		objectUrl.mockRestore();
		revoke.mockRestore();
	});
	const { unmount } = await renderApp(<Tour />);
	const video = document.querySelector("video")!;
	expect(video.preload).toBe("auto");

	await page.getByRole("tab", { name: "Scale" }).click();
	await vi.waitFor(() => {
		expect(video.getAttribute("src")).toBe("blob:tour");
	});
	expect(recording.time()).not.toBe(scale.start);
	video.dispatchEvent(new Event("loadedmetadata"));
	await vi.waitFor(() => {
		expect(recording.time()).toBe(scale.start);
		expect(recording.play).toHaveBeenCalled();
	});

	await page.getByRole("tab", { name: "Observe" }).click();
	await vi.waitFor(() => {
		expect(recording.time()).toBe(observe.start);
	});
	expect(fetched).toHaveBeenCalledTimes(1);
	await unmount();
	expect(revoke).toHaveBeenCalledWith("blob:tour");
});

test("a pending whole-file download neither resumes a paused tour nor outlives it", async () => {
	const recording = stubRecording();
	recording.seekableTo(0);
	let finish!: (response: Response) => void;
	const fetched = vi.spyOn(globalThis, "fetch").mockReturnValue(
		new Promise<Response>((done) => {
			finish = done;
		}),
	);
	const objectUrl = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:tour");
	onTestFinished(() => {
		fetched.mockRestore();
		objectUrl.mockRestore();
	});
	const { unmount } = await renderApp(<Tour />);
	await page.getByRole("tab", { name: "Scale" }).click();
	await vi.waitFor(() => {
		expect(fetched).toHaveBeenCalledTimes(1);
	});
	await page.getByRole("button", { name: "Pause" }).click();
	await unmount();
	finish(new Response(new Blob(["mp4"])));
	await new Promise((done) => setTimeout(done, 50));
	expect(objectUrl).not.toHaveBeenCalled();
	expect(recording.time()).toBe(0);
});
