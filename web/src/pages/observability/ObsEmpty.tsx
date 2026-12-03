import type { ReactNode } from "react";
import { HistoryIcon, SearchXIcon, XIcon } from "lucide-react";

import { DocsButton } from "@/components/design/DocsButton";
import { Button } from "@/components/design/Button";
import { EmptyHero } from "@/components/design/EmptyHero";
import { EmptyState } from "@/components/design/EmptyState";
import { formatSpan, windowSpan, type TimeWindow } from "@/lib/obs-time";
import type { ObservabilityView } from "@/lib/routes";
import { DOCS_LOGS, DOCS_OPERATIONS, DOCS_TRACES } from "@/pages/splash/links";

import { useObs } from "./context";
import { queryStr } from "./query";

const DOCS_PAGE: Record<ObservabilityView, string> = {
	logs: DOCS_LOGS,
	metrics: DOCS_OPERATIONS,
	traces: DOCS_TRACES,
	events: DOCS_OPERATIONS,
};

export function ObsHero({
	view,
	title,
	body,
	action,
	children,
}: {
	view: ObservabilityView;
	title: ReactNode;
	body?: ReactNode;
	action?: ReactNode;
	children?: ReactNode;
}) {
	return (
		<EmptyHero title={title} subtitle={body}>
			{children}
			<div className="mt-1.5 flex flex-wrap justify-center gap-2">
				{action}
				<DocsButton href={DOCS_PAGE[view]} />
			</div>
		</EmptyHero>
	);
}

/** True when the range already reaches as far back as this view can look, so an empty result means nothing was collected. */
export function coversWholeRange(range: TimeWindow, maxMs: number): boolean {
	return range.kind === "relative" && range.spanMs >= maxMs;
}

export function WidenRangeButton() {
	const { range, setRange, maxMs } = useObs();
	if (windowSpan(range) >= maxMs) return null;
	return (
		<Button
			variant="outline"
			onClick={() => {
				setRange({ kind: "relative", spanMs: maxMs });
			}}
		>
			<HistoryIcon />
			{`Show the past ${formatSpan(maxMs)}`}
		</Button>
	);
}

export function NoMatches({ title }: { title: string }) {
	const { tokens, text, setQuery } = useObs();
	return (
		<EmptyState
			icon={<SearchXIcon />}
			title={title}
			query={queryStr(tokens, text)}
			action={
				<>
					<Button
						variant="outline"
						onClick={() => {
							setQuery([], "");
						}}
					>
						<XIcon />
						Clear filters
					</Button>
					<WidenRangeButton />
				</>
			}
		/>
	);
}
