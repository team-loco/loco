import type { ReactNode } from "react";
import type { TraceLinkTarget, TraceLinkedFrom, TraceSpan } from "@gen/loco/observability/v1/observability_pb";
import { Link, useLocation } from "react-router";

import { Badge } from "@/components/design/Badge";
import { NavArrow } from "@/components/design/NavArrow";
import { formatClock } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";

import { durationLabel, spanError, spanLinkSearch, spanStatus, timestampMs, type TraceLinks } from "./traces";

export function SpanLinks({
	span,
	spans,
	links,
	linkedFrom,
}: {
	span: TraceSpan;
	spans: TraceSpan[];
	links: TraceLinks;
	linkedFrom: TraceLinkedFrom[];
}) {
	const { search } = useLocation();
	// A link within the trace resolves to one of its spans; the API resolves links to other traces.
	const target = (traceId: string, spanId: string) =>
		(traceId === span.traceId ? spans : links.linkedTo).find(
			(candidate) => candidate.traceId === traceId && candidate.spanId === spanId,
		);
	return (
		<div className="flex min-w-0 flex-col gap-4">
			{span.links.length > 0 && (
				<section aria-label="Span links" className="min-w-0">
					<h5 className="m-0 pb-1.5 text-[12.5px] font-normal text-fg3">Links to</h5>
					<ol className="m-0 flex list-none flex-col gap-3 p-0">
						{span.links.map((link, index) => {
							const resolved = target(link.traceId, link.spanId);
							return (
								<li key={`${index.toString()}:${link.spanId}`} className="min-w-0">
									<LinkCard
										target={spanLinkSearch(search, link.traceId, link.spanId)}
										title={
											resolved === undefined ? (
												<span className="font-mono text-fg3 [overflow-wrap:anywhere]">
													{link.traceId || "No trace ID"}, {link.spanId || "no span ID"}
												</span>
											) : (
												<SpanName name={resolved.name} />
											)
										}
									>
										{resolved !== undefined && <SpanSummary span={resolved} />}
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
							);
						})}
					</ol>
					{links.linkedToTruncated && (
						<p className="m-0 mt-2 text-[12px] text-fg3">Only the first spans this trace links to show details.</p>
					)}
				</section>
			)}
			{linkedFrom.length > 0 && (
				<section aria-label="Linked from" className="min-w-0">
					<h5 className="m-0 pb-1.5 text-[12.5px] font-normal text-fg3">Linked from</h5>
					<ol className="m-0 flex list-none flex-col gap-3 p-0">
						{linkedFrom.map((link) => (
							<li key={`${link.traceId}:${link.spanId}`} className="min-w-0">
								<LinkCard
									target={spanLinkSearch(search, link.traceId, link.spanId)}
									title={<SpanName name={link.name} />}
								>
									<SpanSummary span={link} />
								</LinkCard>
							</li>
						))}
					</ol>
					{links.linkedFromTruncated && (
						<p className="m-0 mt-2 text-[12px] text-fg3">Only the earliest spans that link to this trace are shown.</p>
					)}
				</section>
			)}
		</div>
	);
}

function SpanName({ name }: { name: string }) {
	return <span className="min-w-0 font-mono [overflow-wrap:anywhere]">{name === "" ? "Unnamed span" : name}</span>;
}

function SpanSummary({
	span,
}: {
	span: Pick<TraceLinkTarget, "serviceName" | "startTime" | "durationNanos" | "statusCode">;
}) {
	const timePref = useTimePreferences();
	return (
		<span className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-fg3">
			{span.serviceName !== "" && <span>{span.serviceName}</span>}
			<span className="font-mono">{formatClock(timestampMs(span.startTime), true, timePref)}</span>
			<span className="font-mono">{durationLabel(span.durationNanos)}</span>
			<Badge tone={spanError(span) ? "bad" : "muted"}>{spanStatus(span)}</Badge>
		</span>
	);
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
