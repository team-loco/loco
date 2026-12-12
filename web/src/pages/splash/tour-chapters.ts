/** The screen recording behind the splash tour; each chapter starts `start` seconds in. */
export const TOUR = {
	src: "/media/loco-tour-v2.mp4",
	poster: "/media/loco-tour-v2.jpg",
	duration: 73.95,
	chapters: [
		{ id: "deploy", label: "Deploy", start: 0 },
		{ id: "scale", label: "Scale", start: 19.65 },
		{ id: "observe", label: "Observe", start: 43.96 },
		{ id: "rollback", label: "Roll back", start: 57.97 },
	],
} as const;

export const TOUR_CHAPTER_IDS = TOUR.chapters.map((chapter) => chapter.id);

/** A frame just before a chapter's start still counts as that chapter. */
const START_SLACK = 0.05;

/** The index of the chapter the recording is in at `time` seconds. */
export function chapterAt(time: number): number {
	let current = 0;
	TOUR.chapters.forEach((chapter, i) => {
		if (time >= chapter.start - START_SLACK) current = i;
	});
	return current;
}

/** How full chapter `index`'s bar is at `time` seconds, from 0 at its start to 1 at the next chapter's start. */
export function chapterFill(time: number, index: number): number {
	const start = TOUR.chapters[index]?.start ?? 0;
	const end = TOUR.chapters[index + 1]?.start ?? TOUR.duration;
	return Math.max(0, Math.min(1, (time - start) / (end - start)));
}
