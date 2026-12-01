import { useTraceResources } from "./TraceColors";
import { logOffset } from "./trace-time";
import { aroundWindow } from "@/lib/obs-time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { useEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import type { TraceSpan } from "@gen/loco/observability/v1/observability_pb";
import { ChevronDownIcon, ChevronUpIcon } from "lucide-react";
import { Button } from "@/components/design/Button";
import { Spinner } from "@/components/design/Spinner";
import { Tabs, TabsList, TabsTrigger, TabsContent, TabsCount } from "@/components/design/Tabs";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { getErrorMessage } from "@/lib/error-handler";
import { formatClock } from "@/lib/time";
import { layoutNumber, useLayout } from "@/lib/layout";
import { cn } from "@/lib/utils";
import { useObs } from "../context";
import { LEVEL_LABEL, levelStyle } from "../format";
import { LogDetail } from "../LogDetail";
import type { LogRow } from "../rows";
import { durationLabel, type TraceSummary } from "../traces";
import { Infrastructure } from "./Infrastructure";
import { TraceEvents, useTraceEvents } from "./TraceEvents";
import type { useTraceLogs } from "./useTraceLogs";
import { descendantIds } from "../flame";

const MIN_HEIGHT = 192;
const parseHeight = layoutNumber(310, MIN_HEIGHT, 620);

export function TraceLogPanel({
	trace,
	selected,
	logs,
	highlighted,
	onHover,
	opened,
	onOpen,
	tab,
	onTab,
	collapsed,
	onCollapsed,
}: {
	trace: TraceSummary;
	selected: TraceSpan;
	logs: ReturnType<typeof useTraceLogs>;
	highlighted: Set<string>;
	onHover: (row: LogRow | null) => void;
	opened: LogRow | null;
	onOpen: (row: LogRow | null) => void;
	tab: string;
	onTab: (tab: string) => void;
	collapsed: boolean;
	onCollapsed: (collapsed: boolean) => void;
}) {
	const timePref = useTimePreferences();
	const { goTo, installation } = useObs();
	const { children } = useTraceResources();
	const [scope, setScope] = useState("trace");
	const [minutes, setMinutes] = useState(10);
	const events = useTraceEvents(trace, minutes);
	const [savedHeight, setHeight] = useLayout("trace.bottom", parseHeight);
	// A drag keeps its height here and saves it once when it ends.
	const [dragged, setDragged] = useState<number | null>(null);
	const height = dragged ?? savedHeight;
	const resizeRef = useRef<{ y: number; height: number } | null>(null);
	const panelRef = useRef<HTMLElement>(null);
	const rendered = () => panelRef.current?.offsetHeight ?? height;
	const [bodyHeight, setBodyHeight] = useState(0);
	const [wide, setWide] = useState(false);
	useEffect(() => {
		const body = panelRef.current?.parentElement;
		if (!body) return undefined;
		const measure = () => {
			setBodyHeight(body.clientHeight);
			setWide(window.matchMedia("(min-width: 1100px)").matches);
		};
		measure();
		const observer = new ResizeObserver(measure);
		observer.observe(body);
		return () => {
			observer.disconnect();
		};
	}, []);
	const descendants = useMemo(
		() => descendantIds(trace, selected.spanId, children),
		[trace, selected.spanId, children],
	);
	const rows = scope === "span" ? logs.rows.filter((r) => descendants.has(r.entry.spanId)) : logs.rows;
	const more = logs.newerCursor !== "";
	const openLogs = () => {
		goTo("logs", {
			range: { kind: "absolute", from: logs.from, to: logs.to },
			tokens: [{ key: "trace", value: trace.id, neg: false }],
		});
	};
	const clamp = (n: number) => Math.max(MIN_HEIGHT, Math.min(620, n));
	const capped = wide && bodyHeight > 0;
	const shownHeight = clamp(capped ? Math.min(height, 0.65 * bodyHeight) : height);
	return (
		<section
			ref={panelRef}
			aria-label="Trace bottom panel"
			className={cn(
				"tv-bottom relative flex shrink-0 flex-col border-t border-line bg-background",
				!collapsed && "h-(--panel-h) min-h-[192px] min-[1100px]:h-auto min-[1100px]:basis-[min(var(--panel-h),65%)]",
			)}
			style={{ "--panel-h": `${String(height)}px` } as CSSProperties}
		>
			{!collapsed && (
				<div
					role="separator"
					aria-label="Resize bottom panel"
					aria-orientation="horizontal"
					aria-valuenow={Math.round(shownHeight)}
					aria-valuemin={MIN_HEIGHT}
					aria-valuemax={620}
					tabIndex={0}
					className="absolute inset-x-0 -top-1 z-10 h-2 cursor-row-resize touch-none focus-visible:ring-2 focus-visible:ring-ring"
					onPointerDown={(e) => {
						e.currentTarget.setPointerCapture(e.pointerId);
						resizeRef.current = { y: e.clientY, height: rendered() };
					}}
					onPointerMove={(e) => {
						if (resizeRef.current !== null)
							setDragged(clamp(resizeRef.current.height + resizeRef.current.y - e.clientY));
					}}
					onLostPointerCapture={() => {
						resizeRef.current = null;
						if (dragged !== null) setHeight(dragged);
						setDragged(null);
					}}
					onKeyDown={(e) => {
						if (e.key === "ArrowUp" || e.key === "ArrowDown") {
							e.preventDefault();
							setHeight(clamp(rendered() + (e.key === "ArrowUp" ? 24 : -24)));
						}
					}}
				/>
			)}
			<Tabs
				value={tab}
				onValueChange={(value) => {
					onTab(String(value));
				}}
				className="flex min-h-0 flex-1 flex-col"
			>
				<div className="flex min-h-11 flex-wrap items-center gap-2 border-b border-line pr-3 pl-5">
					<TabsList aria-label="Trace bottom panel" variant="segmented" className="w-auto">
						<TabsTrigger
							value="logs"
							onClick={() => {
								onCollapsed(false);
							}}
						>
							Logs{" "}
							<TabsCount>
								{logs.rows.length}
								{more ? "+" : ""}
							</TabsCount>
						</TabsTrigger>
						{!installation && (
							<>
								<TabsTrigger
									value="events"
									onClick={() => {
										onCollapsed(false);
									}}
								>
									Events{" "}
									{!events.isLoading && events.error === null && (
										<TabsCount>{`${events.items.length.toString()}${events.more ? "+" : ""}`}</TabsCount>
									)}
								</TabsTrigger>
								<TabsTrigger
									value="infra"
									onClick={() => {
										onCollapsed(false);
									}}
								>
									Infrastructure
								</TabsTrigger>
							</>
						)}
					</TabsList>
					<span className="flex-1" />
					{tab === "logs" && !collapsed && (
						<>
							<ToggleGroup
								variant="segmented"
								aria-label="Which logs"
								value={[scope]}
								onValueChange={(v) => {
									if (v[0]) setScope(v[0]);
									onOpen(null);
								}}
							>
								<ToggleGroupItem value="trace" className="h-6 text-[11px]">
									Whole trace
								</ToggleGroupItem>
								<ToggleGroupItem value="span" className="h-6 text-[11px]">
									This span
								</ToggleGroupItem>
							</ToggleGroup>
							<Button variant="link" size="sm" className="h-6 text-[11px]" onClick={openLogs}>
								Open in Logs
							</Button>
						</>
					)}
					<Button
						variant="ghost"
						size="icon-sm"
						aria-label={collapsed ? "Expand bottom panel" : "Collapse bottom panel"}
						onClick={() => {
							onCollapsed(!collapsed);
						}}
					>
						{collapsed ? <ChevronUpIcon /> : <ChevronDownIcon />}
					</Button>
				</div>
				{!collapsed && (
					<>
						<TabsContent data-trace-log-scroll value="logs" className="min-h-0 flex-1 overflow-auto">
							{opened !== null ? (
								<aside aria-label="Log line" className="flex h-full min-w-0 flex-col">
									<LogDetail
										row={opened}
										title="h3"
										onFilterToken={(token) => {
											goTo("logs", {
												range: { kind: "absolute", from: logs.from, to: logs.to },
												tokens:
													token.key === "trace" ? [token] : [{ key: "trace", value: trace.id, neg: false }, token],
												focusTs: opened.ts,
											});
										}}
										words={[]}
										columns={[]}
										onAround={() => {
											goTo("logs", {
												range: aroundWindow(opened.ts, Date.now()),
												tokens: [{ key: "trace", value: trace.id, neg: false }],
												focusTs: opened.ts,
											});
										}}
										onPrev={null}
										onNext={null}
										onClose={() => {
											onOpen(null);
										}}
									/>
								</aside>
							) : (
								<section aria-label="Logs in this trace" className="min-w-0">
									{logs.isLoading && (
										<p role="status" className="flex items-center gap-2 px-5 py-3 text-fg3">
											<Spinner />
											Loading logs…
										</p>
									)}
									{logs.error !== null && (
										<p role="alert" className="px-5 py-3 text-bad-fg">
											{getErrorMessage(logs.error, "Couldn’t load trace logs")}
										</p>
									)}
									{!logs.isLoading && logs.error === null && rows.length === 0 && (
										<p className="px-5 py-4 text-[12px] text-fg3">
											{more
												? "No matching lines among the loaded logs. Open in Logs to search the full trace."
												: scope === "span"
													? "No logs from this span or its children."
													: "No log lines carry this trace ID."}
										</p>
									)}
									<ol className="m-0 list-none p-0">
										{rows.map((row) => (
											<li key={row.key}>
												<button
													type="button"
													aria-label={`Open log: ${row.message}`}
													data-log-key={row.key}
													onMouseEnter={() => {
														onHover(row);
													}}
													onMouseMove={() => {
														onHover(row);
													}}
													onMouseLeave={() => {
														onHover(null);
													}}
													onFocus={() => {
														onHover(row);
													}}
													onBlur={() => {
														onHover(null);
													}}
													onClick={() => {
														onOpen(row);
													}}
													className={cn(
														"grid w-full grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-x-3 gap-y-1 border-b border-line py-1.5 pr-3 pl-5 text-left font-mono text-[12px] hover:bg-panel2 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none sm:grid-cols-[116px_60px_64px_minmax(72px,104px)_minmax(0,1fr)]",
														highlighted.has(row.key) && "bg-info/10",
													)}
												>
													<span className="whitespace-nowrap text-fg3">{formatClock(row.ts, true, timePref)}</span>
													<span className="text-fg3">+{durationLabel(logOffset(trace, row.entry.timestamp))}</span>
													<span
														className={cn(
															"inline-flex h-5 w-fit items-center rounded-[5px] px-[7px] font-sans text-[12px]",
															row.level === "error" || row.level === "warn"
																? levelStyle(row.level).badge
																: "bg-panel2 text-fg2",
														)}
													>
														{LEVEL_LABEL[row.level]}
													</span>
													<span className="col-span-3 flex min-w-0 items-center gap-1.5 font-sans sm:col-span-1">
														<i className="size-2 shrink-0 rounded-[2px]" style={{ background: row.color }} />
														<span className="truncate">{row.resourceName}</span>
													</span>
													<span className="col-span-3 min-w-0 sm:col-span-1 [overflow-wrap:anywhere]">
														{row.message}
													</span>
												</button>
											</li>
										))}
									</ol>
									{more && (
										<Button variant="link" size="sm" className="ml-3" onClick={openLogs}>
											All lines in Logs
										</Button>
									)}
								</section>
							)}
						</TabsContent>
						{!installation && (
							<>
								<TabsContent value="events" className="min-h-0 flex-1 overflow-auto">
									<TraceEvents trace={trace} events={events} minutes={minutes} onMinutes={setMinutes} />
								</TabsContent>
								<TabsContent value="infra" className="min-h-0 flex-1 overflow-auto">
									<Infrastructure
										trace={trace}
										selected={selected}
										events={events.items}
										moreEvents={events.more}
										minutes={minutes}
										onMinutes={setMinutes}
									/>
								</TabsContent>
							</>
						)}
					</>
				)}
			</Tabs>
		</section>
	);
}
