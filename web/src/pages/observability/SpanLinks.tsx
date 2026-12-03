import type { ReactNode } from "react";
import type { TraceSpan, TraceSpanBacklink } from "@gen/loco/observability/v1/observability_pb";
import { Link, useLocation } from "react-router";

import { Badge } from "@/components/design/Badge";
import { NavArrow } from "@/components/design/NavArrow";
import { formatClock } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";

import { durationLabel, spanError, spanLinkSearch, spanStatus, timestampMs } from "./traces";

export function SpanLinks({
	span,
	linkedFrom,
	truncated,
}: {
	span: TraceSpan;
	linkedFrom: TraceSpanBacklink[];
	truncated: boolean;
}) {
	const { search } = useLocation();
	const timePref = useTimePreferences();
	return (
		<div className="flex min-w-0 flex-col gap-4">
			{span.links.length > 0 && (
				<section aria-label="Span links" className="min-w-0">
					<LinkHeading>Links to</LinkHeading>
					<ol className="m-0 flex list-none flex-col gap-3 p-0">
						{span.links.map((link, index) => (
							<li key={`${index.toString()}:${link.spanId}`} className="min-w-0">
								<LinkCard
									target={spanLinkSearch(search, link.traceId, link.spanId)}
									title={
										<span className="font-mono text-fg3 [overflow-wrap:anywhere]">
											{link.traceId === span.traceId ? "This trace" : link.traceId || "No trace ID"},{" "}
											{link.spanId || "no span ID"}
										</span>
									}
								>
									<dl className="m-0 mt-2 empty:hidden">
										{Object.entries(link.attributes).map(([key, value]) => (
											<div
												key={key}
												className="flex flex-wrap gap-x-3 gap-y-1 border-b border-line py-1.5 font-mono text-[12px] last:border-0"
											>
												<dt className="break-all text-fg3">{key}</dt>
												<dd className="m-0 min-w-0 whitespace-pre-wrap break-words text-foreground">{value}</dd>
											</div>
										))}
									</dl>
								</LinkCard>
							</li>
						))}
					</ol>
				</section>
			)}
			{linkedFrom.length > 0 && (
				<section aria-label="Linked from" className="min-w-0">
					<LinkHeading>Linked from</LinkHeading>
					<ol className="m-0 flex list-none flex-col gap-3 p-0">
						{linkedFrom.map((link) => (
							<li key={`${link.traceId}:${link.spanId}`} className="min-w-0">
								<LinkCard
									target={spanLinkSearch(search, link.traceId, link.spanId)}
									title={
										<span className="min-w-0 font-mono [overflow-wrap:anywhere]">
											{link.name === "" ? "Unnamed span" : link.name}
										</span>
									}
								>
									<span className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-fg3">
										{link.serviceName !== "" && <span>{link.serviceName}</span>}
										<span className="font-mono">{formatClock(timestampMs(link.startTime), true, timePref)}</span>
										<span className="font-mono">{durationLabel(link.durationNanos)}</span>
										<Badge tone={spanError(link) ? "bad" : "muted"}>{spanStatus(link)}</Badge>
									</span>
								</LinkCard>
							</li>
						))}
					</ol>
					{truncated && (
						<p className="m-0 mt-2 text-[12px] text-fg3">Only the earliest spans that link to this trace are shown.</p>
					)}
				</section>
			)}
		</div>
	);
}

function LinkHeading({ children }: { children: ReactNode }) {
	return <h5 className="m-0 pb-1.5 text-[12.5px] font-normal text-fg3">{children}</h5>;
}

function LinkCard({ target, title, children }: { target: string | null; title: ReactNode; children: ReactNode }) {
	const card = "block min-w-0 rounded-lg border border-line p-3 text-[12px]";
	const body = (
		<>
			<span className="flex items-center">
				{title}
				{target !== null && <NavArrow />}
			</span>
			{children}
		</>
	);
	if (target === null) return <div className={card}>{body}</div>;
	return (
		<Link
			to={target}
			className={cn(
				card,
				"group/nav text-foreground no-underline hover:border-line2 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
			)}
		>
			{body}
		</Link>
	);
}
