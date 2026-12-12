import { chapterAt, chapterFill, TOUR } from "./tour-chapters";

interface TourSnapshot {
	chapter: number;
	playing: boolean;
}

const VISIBLE_SHARE = 0.3;

/**
 * Plays the tour recording while it is on screen and loops it. The video downloads only when it first plays.
 * The line under each chapter fills from the recording's clock.
 */
export class TourPlayer {
	private snapshot: TourSnapshot;
	private readonly listeners = new Set<() => void>();
	private readonly bars: (HTMLElement | null)[] = [];
	private video: HTMLVideoElement | null = null;
	private visible = false;
	private frame = 0;

	/** `still` starts the tour paused, for visitors who prefer reduced motion. */
	constructor(still: boolean, chapter: number) {
		this.snapshot = { chapter, playing: !still };
	}

	subscribe = (listener: () => void) => {
		this.listeners.add(listener);
		return () => {
			this.listeners.delete(listener);
		};
	};

	getSnapshot = () => this.snapshot;

	bar = (index: number) => (el: HTMLElement | null) => {
		this.bars[index] = el;
	};

	attach = (video: HTMLVideoElement | null) => {
		if (video === null) return;
		this.video = video;
		video.muted = true;
		video.currentTime = TOUR.chapters[this.snapshot.chapter]?.start ?? 0;
		video.addEventListener("play", this.tick);
		video.addEventListener("seeked", this.paint);
		const inView = new IntersectionObserver(
			(entries) => {
				this.visible = entries.some((e) => e.isIntersecting);
				this.sync();
			},
			{ threshold: VISIBLE_SHARE },
		);
		inView.observe(video);
		return () => {
			inView.disconnect();
			video.removeEventListener("play", this.tick);
			video.removeEventListener("seeked", this.paint);
			cancelAnimationFrame(this.frame);
			this.video = null;
		};
	};

	/** Jumps to the start of chapter `index` and plays from there. */
	pick = (index: number) => {
		const video = this.video;
		const chapter = TOUR.chapters[index];
		if (video === null || chapter === undefined) return;
		this.visible = true;
		this.set({ chapter: index, playing: true });
		video.currentTime = chapter.start;
		void video.play().catch(() => undefined);
	};

	toggle = () => {
		const playing = !this.snapshot.playing;
		this.set({ playing });
		if (playing) this.visible = true;
		this.sync();
	};

	private sync() {
		const video = this.video;
		if (video === null) return;
		if (this.visible && this.snapshot.playing) void video.play().catch(() => undefined);
		else video.pause();
	}

	private tick = () => {
		cancelAnimationFrame(this.frame);
		const step = () => {
			this.paint();
			if (this.video !== null && !this.video.paused) this.frame = requestAnimationFrame(step);
		};
		step();
	};

	private paint = () => {
		const video = this.video;
		if (video === null) return;
		const time = video.currentTime;
		const duration = Number.isFinite(video.duration) ? video.duration : TOUR.duration;
		this.bars.forEach((bar, i) => {
			bar?.style.setProperty("--fill", String(chapterFill(time, i, duration)));
		});
		this.set({ chapter: chapterAt(time) });
	};

	private set(patch: Partial<TourSnapshot>) {
		const next = { ...this.snapshot, ...patch };
		if (next.chapter === this.snapshot.chapter && next.playing === this.snapshot.playing) return;
		this.snapshot = next;
		for (const listener of this.listeners) listener();
	}
}
