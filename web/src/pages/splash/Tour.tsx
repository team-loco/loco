import { Pause, Play } from "lucide-react";
import { parseAsStringLiteral, useQueryState } from "nuqs";
import { useState, useSyncExternalStore } from "react";

import { Button } from "@/components/design/Button";
import { Tabs, TabsList, TabsTrigger } from "@/components/design/Tabs";

import { Eyebrow, Section, SectionTitle } from "./primitives";
import { TOUR, TOUR_CHAPTER_IDS } from "./tour-chapters";
import { TourPlayer } from "./tour-player";

const REDUCED_MOTION = "(prefers-reduced-motion: reduce)";

export function Tour() {
	const [chapterParam, setChapterParam] = useQueryState(
		"tour",
		parseAsStringLiteral(TOUR_CHAPTER_IDS).withOptions({ history: "replace" }),
	);
	const [{ subscribe, getSnapshot, bar, attach, pick, toggle }] = useState(
		() =>
			new TourPlayer(
				window.matchMedia(REDUCED_MOTION).matches,
				Math.max(
					0,
					TOUR.chapters.findIndex((chapter) => chapter.id === chapterParam),
				),
			),
	);
	const { chapter, playing } = useSyncExternalStore(subscribe, getSnapshot);

	return (
		<Section id="regions">
			<Eyebrow>Multi-region</Eyebrow>
			<SectionTitle className="mt-2.5 mb-0">Every region, one click.</SectionTitle>
			<p className="mt-[18px] mb-0 max-w-[620px] text-[17px] text-pretty text-fg2">
				Zero-downtime rolling updates, one region at a time.
			</p>
			<div className="mt-12">
				<div className="flex items-start gap-[18px] max-[640px]:gap-2.5">
					<Tabs value={TOUR.chapters[chapter]?.id ?? null} className="min-w-0 flex-1">
						<TabsList aria-label="Product tour" className="grid grid-cols-4 gap-[18px] border-0 max-[640px]:gap-2.5">
							{TOUR.chapters.map(({ id, label }, i) => (
								<TabsTrigger
									key={id}
									value={id}
									onClick={() => {
										void setChapterParam(id);
										pick(i);
									}}
									className="m-0 h-auto flex-col items-start justify-start gap-3 border-0 p-0 text-left text-[16px] leading-[1.25] font-medium tracking-[-0.01em] whitespace-normal text-fg3 transition-colors duration-200 hover:text-foreground focus-visible:ring-0 focus-visible:outline-2 focus-visible:outline-offset-[3px] focus-visible:outline-brand data-active:border-0 data-active:bg-transparent data-active:text-foreground max-[640px]:text-[14px] dark:data-active:border-0 dark:data-active:bg-transparent"
								>
									<span aria-hidden="true" className="block h-0.5 w-full overflow-hidden bg-line2">
										<i ref={bar(i)} className="block size-full origin-left scale-x-(--fill) bg-brand [--fill:0]" />
									</span>
									<span>{label}</span>
								</TabsTrigger>
							))}
						</TabsList>
					</Tabs>
					<Button
						variant="outline"
						size="icon-sm"
						aria-label={playing ? "Pause" : "Play"}
						onClick={toggle}
						className="mt-2 size-[30px] rounded-full bg-background focus-visible:ring-0 focus-visible:outline-2 focus-visible:outline-offset-[3px] focus-visible:outline-brand"
					>
						{playing ? <Pause aria-hidden="true" /> : <Play aria-hidden="true" />}
					</Button>
				</div>
				<div className="mt-[22px] aspect-[16/10] overflow-hidden rounded-[14px] bg-panel shadow-[0_0_0_1px_var(--line2),0_40px_80px_-36px_color-mix(in_oklch,var(--fg)_50%,transparent),0_4px_14px_color-mix(in_oklch,var(--fg)_10%,transparent)] max-[640px]:rounded-lg">
					<video
						ref={attach}
						src={TOUR.src}
						poster={TOUR.poster}
						preload="none"
						muted
						loop
						playsInline
						aria-label="A recording of Loco: a service deployed to three regions, scaled, traced, and a failing deploy rolled back"
						onClick={toggle}
						className="block size-full cursor-pointer object-cover"
					/>
				</div>
			</div>
		</Section>
	);
}
