import type { Event } from "@gen/loco/event/v1/event_pb";
import type { Fact } from "@/lib/facts";
import { problemFacts } from "@/lib/facts";
import type { Glyph } from "@/components/design/StatusGlyph";
import type { WorkspaceEventWithResource } from "@/hooks/useWorkspaceEvents";
import type { RuntimeEvent } from "@/lib/runtime-events";
import { tsMs } from "@/lib/time";
import { formatShortId } from "@/lib/utils";

export type Severity = "error" | "warning" | "normal";

export function eventDataLabel(key: string): string {
	return key.replace(/([a-z0-9])([A-Z])/g, "$1_$2").toLowerCase();
}

export function eventSummary(e: RuntimeEvent): string {
	if (e.message !== "") return e.message;
	if (e.type === "resource.degraded") return e.reason;
	for (const [key, label] of [
		["deploymentId", "deployment"],
		["buildId", "build"],
	] as const) {
		const value = e.event.data?.[key];
		if (typeof value === "string" && value !== "") return `${label} ${formatShortId(value)}`;
	}
	return "";
}

/** The API's severity for an event; an unknown value shows as normal. */
export function asSeverity(value: string): Severity {
	return value === "error" || value === "warning" ? value : "normal";
}

export interface SeverityStyle {
	glyph: Glyph;
	fg: string;
}

export function severityStyle(s: Severity): SeverityStyle {
	switch (s) {
		case "error":
			return {
				glyph: "err",
				fg: "text-bad-fg",
			};
		case "warning":
			return {
				glyph: "warn",
				fg: "text-warn-fg",
			};
		case "normal":
			return {
				glyph: "off",
				fg: "text-foreground",
			};
	}
}

export interface EventItem extends WorkspaceEventWithResource {
	detail: string;
	severity: Severity;
	ts: number;
}

export function eventItem(e: WorkspaceEventWithResource): EventItem {
	return {
		...e,
		detail: eventSummary(e),
		severity: asSeverity(e.severity),
		ts: tsMs(e.timestamp),
	};
}

const PRODUCERS: Record<string, string> = {
	agent: "Cluster agent",
	controller: "Controller",
	builder: "Builder",
	api: "Loco API",
	scheduler: "Loco scheduler",
};

/** Who reported an event, such as "Cluster agent". */
export function producerLabel(event: Event): string {
	const type = event.producer?.type ?? "";
	return PRODUCERS[type] ?? type;
}

function dataNumber(event: Event, key: string): number | undefined {
	const value = event.data?.[key];
	return typeof value === "number" ? value : undefined;
}

/** The facts an event row shows as labelled chips: its region, its exit code and restarts, and a builder or controller as the source. */
export function eventFacts(e: RuntimeEvent): Fact[] {
	const facts: Fact[] = [];
	if (e.region !== "") facts.push({ label: "Region", value: e.region });
	const producer = e.event.producer?.type ?? "";
	if (producer === "builder" || producer === "controller")
		facts.push({ label: "Source", value: producerLabel(e.event) });
	return [
		...facts,
		...problemFacts({
			exitCode: dataNumber(e.event, "exitCode"),
			restarts: dataNumber(e.event, "restarts"),
			maxRestarts: dataNumber(e.event, "maxRestarts"),
		}),
	];
}

/** The cause a problem event reports in plain words; empty when the sentence says it all. */
export function eventCause(e: RuntimeEvent): string {
	const cause = e.event.data?.["detail"];
	return typeof cause === "string" ? cause : "";
}

export function eventValue(e: EventItem, key: string): string {
	switch (key) {
		case "resource":
			return e.resourceName;
		case "severity":
			return e.severity;
		case "type":
			return e.type;
		case "region":
			return e.region;
		case "reason":
			return e.reason;
		case "producer":
			return e.event.producer?.type ?? "";
		default:
			return "";
	}
}

export function eventJson(e: EventItem): string {
	return JSON.stringify(
		{
			seq: e.event.seq.toString(),
			id: e.id,
			type: e.type,
			producer: { type: e.event.producer?.type ?? "", id: e.event.producer?.id ?? "" },
			subject_type: e.event.subjectType,
			reason: e.reason,
			message: e.event.message,
			request_id: e.event.requestId,
			data: e.event.data ?? {},
			occurred_at: new Date(e.ts).toISOString(),
		},
		null,
		2,
	);
}
