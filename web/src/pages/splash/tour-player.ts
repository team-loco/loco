import { chapterAt, chapterFill, TOUR } from "./tour-chapters";

interface TourSnapshot {
	chapter: number;
	playing: boolean;
}

const VISIBLE_SHARE = 0.3;

/**
 * Plays the tour recording while it is on screen and loops it. The recording streams from its URL as the page loads.
 * A chapter whose start the stream cannot seek to (a host without byte ranges) fetches the whole file once and plays it from memory.
 * The line under each chapter fills from the recording's clock.
 */
export class TourPlayer {
	private snapshot: TourSnapshot;
	private readonly listeners = new Set<() => void>();
	private readonly bars: (HTMLElement | null)[] = [];
	private video: HTMLVideoElement | null = null;
	private visible = false;
	private frame = 0;
	private blobUrl: string | null = null;
	private wholeFile: Promise<void> | null = null;

	/** `still` starts the tour paused, for visitors who prefer reduced motion. */
	constructor(still: boolean) {
		this.snapshot = { chapter: 0, playing: !still };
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
			if (this.blobUrl !== null) URL.revokeObjectURL(this.blobUrl);
			this.blobUrl = null;
			this.wholeFile = null;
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
		const go = () => {
			void this.seekable(video, chapter.start).then(() => {
				if (this.video !== video) return;
				video.currentTime = chapter.start;
				this.sync();
			});
		};
		if (video.readyState >= 1) go();
		else video.addEventListener("loadedmetadata", go, { once: true });
	};

	toggle = () => {
		const playing = !this.snapshot.playing;
		this.set({ playing });
		if (playing) this.visible = true;
		this.sync();
	};

	private async seekable(video: HTMLVideoElement, time: number): Promise<void> {
		for (let i = 0; i < video.seekable.length; i++) {
			if (time >= video.seekable.start(i) && time <= video.seekable.end(i)) return;
		}
		this.wholeFile ??= this.playFromMemory(video);
		await this.wholeFile;
	}

	private async playFromMemory(video: HTMLVideoElement) {
		try {
			const response = await fetch(TOUR.src);
			if (!response.ok) throw new Error(`tour recording: ${String(response.status)}`);
			const blob = await response.blob();
			if (this.video !== video) return;
			const url = URL.createObjectURL(blob);
			this.blobUrl = url;
			await new Promise<void>((done, fail) => {
				video.addEventListener(
					"loadedmetadata",
					() => {
						done();
					},
					{ once: true },
				);
				video.addEventListener(
					"error",
					() => {
						fail(new Error("tour recording: not playable"));
					},
					{ once: true },
				);
				video.src = url;
			});
		} catch {
			// The stream stays in place and a later chapter click tries the download again.
			if (this.blobUrl !== null) URL.revokeObjectURL(this.blobUrl);
			this.blobUrl = null;
			if (this.video === video) video.src = TOUR.src;
			this.wholeFile = null;
		}
	}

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
		this.bars.forEach((bar, i) => {
			bar?.style.setProperty("--fill", String(chapterFill(time, i)));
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
