/** The screen recording behind the splash tour; each chapter starts `start` seconds in. */
export const TOUR = {
	src: "/media/loco-tour.mp4",
	poster: "/media/loco-tour.jpg",
	duration: 78.4,
	chapters: [
		{ id: "deploy", label: "Deploy", start: 0 },
		{ id: "scale", label: "Scale", start: 23.51 },
		{ id: "observe", label: "Observe", start: 47.98 },
		{ id: "rollback", label: "Roll back", start: 63.37 },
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

/** How full chapter `index`'s bar is at `time` seconds: chapters before the current one are full, later ones empty. */
export function chapterFill(time: number, index: number, duration: number): number {
	const current = chapterAt(time);
	if (index < current) return 1;
	if (index > current) return 0;
	const start = TOUR.chapters[index]?.start ?? 0;
	const next = TOUR.chapters[index + 1];
	const end = next === undefined ? duration : next.start;
	return Math.max(0, Math.min(1, (time - start) / (end - start)));
}
