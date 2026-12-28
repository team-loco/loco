import { Fragment, useMemo, type ReactNode } from "react";
import type { TraceSpan } from "@gen/loco/observability/v1/observability_pb";
import { ChevronRightIcon, CircleAlertIcon, PlusIcon, MinusIcon } from "lucide-react";
import { parseAsString, useQueryStates } from "nuqs";
import { Badge } from "@/components/design/Badge";
import { CopyButton } from "@/components/design/CopyButton";
import { CopyId } from "@/components/design/CopyId";
import { Tabs, TabsList, TabsTrigger, TabsContent } from "@/components/design/Tabs";
import { formatClock } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";
import { useObs } from "../context";
import { queryKeyReason, quoteValue, withToken } from "../query";
import { SpanLinks } from "../SpanLinks";
import { failingSpan } from "../flame";
import {
	durationLabel,
	isPartial,
	spanDiagnostics,
	spanError,
	spanStart,
	spanStatus,
	type TraceLinks,
	type TraceSummary,
} from "../traces";
import { useTraceResources } from "./TraceColors";
import { attributeGroups } from "@/lib/attribute-groups";
import { AttrAction, AttributeGrid, AttributeRow } from "../AttributeRow";
import { spanAttributes, ATTRIBUTE_TABS } from "./attributes";

const NONE_RECORDED = {
	Attributes: "No attributes recorded.",
	Loco: "No Loco attributes recorded.",
	Telemetry: "No telemetry attributes recorded.",
};

type DetailFilter = { key: string; value: string };

export function SpanPanel({
	trace,
	links,
	selected,
	missing,
	select,
	label,
	tab: activeTab,
	onTab,
}: {
	trace: TraceSummary;
	links: TraceLinks;
	selected: TraceSpan;
	missing: boolean;
	select: (span: TraceSpan) => void;
	label: (span: TraceSpan) => string;
	tab: string;
	onTab: (tab: string) => void;
}) {
	const timePref = useTimePreferences();
	const { color, selfTime } = useTraceResources();
	const { tokens, text, setQuery, installation, resourceById } = useObs();
	const [, setOpen] = useQueryStates({ trace: parseAsString, span: parseAsString });
	// Filtering closes the drawer so the trace list shows the result.
	const filter = (neg: boolean, key: string, value: string) => {
		setQuery(withToken(tokens, { neg, key, value: quoteValue(value) }), text);
		void setOpen({ trace: null, span: null });
	};
	const reason = (key: string) =>
		key in selected.spanAttributes || key in selected.resourceAttributes
			? queryKeyReason(key, "traces")
			: `${key} isn't an attribute`;
	const cause = useMemo(() => failingSpan(trace, selected), [trace, selected]);
	const tabs = spanAttributes(selected);
	const causeMessages = cause === undefined ? [] : spanDiagnostics(cause);
	const diagnostics = [...new Set([...spanDiagnostics(selected), ...causeMessages])];
	const hasError = spanError(selected) || cause !== undefined;
	const stack = selected.events.find((event) => event.attributes["exception.stacktrace"])?.attributes[
		"exception.stacktrace"
	];
	const linkedFrom = links.linkedFrom.filter((link) => link.targetSpanId === selected.spanId);
	const hasLinks = selected.links.length > 0 || linkedFrom.length > 0;
	const tabNames = [...ATTRIBUTE_TABS.slice(0, 1), ...(hasLinks ? ["Links"] : []), ...ATTRIBUTE_TABS.slice(1)];
	const parent = trace.spans.find((span) => span.spanId === selected.parentSpanId);
	const share =
		trace.duration === 0n ? 100 : Math.round((Number(selected.durationNanos) / Number(trace.duration)) * 100);
	const resource = resourceById.get(selected.resourceId);
	const resourceFilter: DetailFilter | undefined = installation
		? selected.serviceName === ""
			? undefined
			: { key: "component", value: selected.serviceName }
		: resource && { key: "resource", value: resource.slug };
	const facts: {
		label: string;
		value: ReactNode;
		sub?: string;
		mono?: boolean;
		filter?: DetailFilter | undefined;
	}[] = [
		{ label: installation ? "Component" : "Resource", value: label(selected), mono: false, filter: resourceFilter },
		{
			label: "Duration",
			value: durationLabel(selected.durationNanos),
			sub: `${share.toString()}% of trace`,
		},
		{ label: "Self time", value: selfTime(selected) },
		{
			label: "Starts at",
			value: `+${durationLabel(spanStart(selected) - trace.start)}`,
			sub: formatClock(Number(spanStart(selected) / 1_000_000n), true, timePref),
		},
		{ label: "Kind", value: selected.kind },
		{ label: "Status", value: spanStatus(selected) },
		{
			label: "Span ID",
			value: (
				<CopyId value={selected.spanId} title="Copy span ID" className="max-w-full px-0 font-mono text-[12.5px]">
					<span className="truncate">{selected.spanId}</span>
				</CopyId>
			),
		},
		{
			label: "Parent",
			value: parent === undefined ? selected.parentSpanId : parent.name || "Unnamed span",
		},
	];
	return (
		<aside className="flex min-w-0 flex-col gap-4">
			{missing && (
				<p role="status" className="m-0 text-[12px] text-fg3">
					{isPartial(trace) ? "The selected span is not among the spans shown." : "The selected span is unavailable."}
				</p>
			)}
			{selected.detailsOmitted && (
				<p role="status" className="m-0 text-[12px] text-fg3">
					This span is over 1 MiB, too large to show its status message, attributes, events and links.
				</p>
			)}
			{selected.spanId !== trace.root.spanId && (
				<section aria-label="Selected span" className="flex min-w-0 items-center gap-2">
					<i className="size-2 shrink-0 rounded-full" style={{ background: color(selected) }} />
					<h3 className="m-0 min-w-0 break-words font-mono text-[14px] [overflow-wrap:anywhere]">
						{selected.name === "" ? "Unnamed span" : selected.name}
					</h3>
					<Badge tone={spanError(selected) ? "bad" : "muted"}>{spanStatus(selected)}</Badge>
				</section>
			)}
			<section aria-label="Span details" className="flex min-w-0 flex-col gap-2">
				<h4 className="m-0 text-[12px] font-medium text-fg2">Details</h4>
				<dl className="m-0 grid grid-cols-2 gap-x-4 gap-y-3 rounded-lg border border-line bg-background px-3.5 py-3">
					{facts.map((fact) => (
						<div key={fact.label} className="flex min-w-0 flex-col gap-[3px]">
							<dt className="group/fact flex min-w-0 items-center gap-1.5 text-[11.5px] text-fg3">
								{fact.label}
								{fact.filter !== undefined && (
									<span className="flex gap-px opacity-40 group-focus-within/fact:opacity-100 group-hover/fact:opacity-100">
										<FilterActions field={fact.filter.key} value={fact.filter.value} onFilter={filter} />
									</span>
								)}
							</dt>
							<dd
								className={cn(
									"m-0 text-[13px] [overflow-wrap:anywhere]",
									fact.mono !== false && "font-mono text-[12.5px]",
								)}
							>
								{fact.value === "" ? "—" : fact.value}
							</dd>
							{fact.sub !== undefined && <dd className="m-0 font-mono text-[11.5px] text-fg3">{fact.sub}</dd>}
						</div>
					))}
				</dl>
			</section>
			{cause !== undefined && (
				<button
					type="button"
					onClick={() => {
						select(cause);
					}}
					className="flex items-center gap-2 rounded-lg border border-bad-fg/25 bg-bad-bg px-3 py-2 text-left text-[12px] hover:brightness-[0.98] focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
				>
					<CircleAlertIcon className="size-4 shrink-0 text-bad-fg" />
					Failed in{" "}
					<span className="min-w-0 break-words font-mono">{cause.name === "" ? "Unnamed span" : cause.name}</span>
					<ChevronRightIcon className="ml-auto size-4 shrink-0 text-fg3" />
				</button>
			)}
			{diagnostics.length > 0 && (
				<section aria-label="Span diagnostics" className="flex flex-col gap-2">
					{diagnostics.map((message) => (
						<pre
							key={message}
							className={cn(
								"m-0 rounded-lg border border-line px-3 py-2.5 font-mono text-[12px] break-words whitespace-pre-wrap",
								hasError ? "border-bad-fg/25 bg-bad-bg text-bad-fg" : "bg-panel",
							)}
						>
							{message}
						</pre>
					))}
				</section>
			)}
			{stack !== undefined && (
				<div className="relative min-w-0 rounded-lg border border-bad-fg/25 bg-bad-bg">
					<div className="absolute top-1.5 right-1.5">
						<CopyButton text={stack} name="Copy stack trace" toastText="Copied stack trace" />
					</div>
					<pre className="m-0 max-h-[360px] overflow-auto px-3 py-2.5 pr-24 font-mono text-[12px] whitespace-pre-wrap text-bad-fg [overflow-wrap:anywhere]">
						{stack}
					</pre>
				</div>
			)}
			<section aria-label="Span attributes" className="min-w-0">
				<Tabs
					value={activeTab}
					onValueChange={(value) => {
						onTab(String(value));
					}}
				>
					<TabsList aria-label="Span detail tabs" variant="segmented" className="max-w-full overflow-x-auto">
						{tabNames.map((tab) => (
							<TabsTrigger key={tab} value={tab} className="tv-stab px-2 text-[12px]">
								{tab}
							</TabsTrigger>
						))}
					</TabsList>
					<TabsContent value="Links" className="pt-2">
						<SpanLinks span={selected} spans={trace.spans} links={links} linkedFrom={linkedFrom} />
					</TabsContent>
					{ATTRIBUTE_TABS.map((tab) => (
						<TabsContent key={tab} value={tab} className="pt-2">
							{tabs[tab].length === 0 ? (
								!selected.detailsOmitted && <p className="py-3 text-[12px] text-fg3">{NONE_RECORDED[tab]}</p>
							) : (
								<AttributeGrid>
									{(tab === "Attributes" ? attributeGroups(tabs[tab]) : [["", tabs[tab]] as const]).map(
										([title, rows]) => (
											<Fragment key={title}>
												{title !== "" && (
													<h5 className="col-span-full m-0 pt-3.5 pb-1 text-[12.5px] font-normal text-fg3 first:pt-0">
														{title}
													</h5>
												)}
												{rows.map(([key, value]) => (
													<AttributeRow key={key} name={key} value={value}>
														<FilterActions field={key} value={value} reason={reason(key)} onFilter={filter} />
													</AttributeRow>
												))}
											</Fragment>
										),
									)}
								</AttributeGrid>
							)}
						</TabsContent>
					))}
				</Tabs>
			</section>
		</aside>
	);
}

function FilterActions({
	field,
	value,
	reason = null,
	onFilter,
}: {
	field: string;
	value: string;
	reason?: string | null;
	onFilter: (neg: boolean, key: string, value: string) => void;
}) {
	return [false, true].map((neg) => (
		<AttrAction
			key={String(neg)}
			disabled={reason !== null}
			tip={reason ?? (neg ? "Hide this value" : "Only this value")}
			label={`${neg ? "Hide" : "Only"} traces with this value: ${field}`}
			onClick={() => {
				onFilter(neg, field, value);
			}}
		>
			{neg ? <MinusIcon /> : <PlusIcon />}
		</AttrAction>
	));
}
