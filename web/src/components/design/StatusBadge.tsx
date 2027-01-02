import { DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceStatus } from "@gen/loco/resource/v1/resource_pb";

import { Badge } from "@/components/ui/badge";
import type { Rollout } from "@/lib/resource-status";
import { cn } from "@/lib/utils";

import { ReasonTooltip } from "./ReasonTooltip";
import type { Glyph } from "./StatusGlyph";

export interface StatusStyle {
	label: string;
	glyph: Glyph;
	/** What someone asked for, which is no trouble whatever its glyph. */
	asked?: true;
}

export function resourceStatusStyle(status: ResourceStatus | undefined): StatusStyle {
	switch (status) {
		case ResourceStatus.HEALTHY:
			return { label: "Healthy", glyph: "ok" };
		case ResourceStatus.DEPLOYING:
			return { label: "Deploying", glyph: "spin" };
		case ResourceStatus.DEGRADED:
			return { label: "Degraded", glyph: "warn" };
		case ResourceStatus.UNAVAILABLE:
			return { label: "Unavailable", glyph: "err" };
		case ResourceStatus.UNKNOWN:
			return { label: "Unknown", glyph: "off" };
		case ResourceStatus.PAUSED:
			return { label: "Paused", glyph: "paused" };
		case ResourceStatus.DELETING:
			return { label: "Being deleted", glyph: "warn", asked: true };
		case ResourceStatus.UNSPECIFIED:
		case undefined:
			return { label: "Not deployed", glyph: "draft" };
	}
}

export function deploymentPhaseStyle(phase: DeploymentStatus | undefined): StatusStyle {
	switch (phase) {
		case DeploymentStatus.BUILDING:
			return { label: "Building", glyph: "draft" };
		case DeploymentStatus.DEPLOYING:
			return { label: "Deploying", glyph: "spin" };
		case DeploymentStatus.RUNNING:
			return { label: "Running", glyph: "ok" };
		case DeploymentStatus.DEGRADED:
			return { label: "Degraded", glyph: "warn" };
		case DeploymentStatus.SUPERSEDED:
			return { label: "Completed", glyph: "done" };
		case DeploymentStatus.FAILED:
			return { label: "Failed", glyph: "err" };
		case DeploymentStatus.CANCELED:
			return { label: "Canceled", glyph: "off" };
		case DeploymentStatus.UNSPECIFIED:
			return { label: "Pending", glyph: "draft" };
		case undefined:
			return { label: "Pending", glyph: "draft" };
	}
}

type Tone = "ok" | "done" | "info" | "warn" | "err" | "neutral";

const TONE: Record<Glyph, Tone> = {
	ok: "ok",
	done: "done",
	spin: "info",
	warn: "warn",
	err: "err",
	off: "neutral",
	paused: "neutral",
	draft: "neutral",
};

/** A tinted fill with tone text, like the level badge; a completed deployment is a quiet gray with a thin ring. */
const TONE_CLASS: Record<Tone, string> = {
	ok: "[--tn:var(--ok)]",
	info: "[--tn:var(--info)]",
	warn: "[--tn:var(--warn)]",
	err: "[--tn:var(--err)]",
	neutral: "[--tn:var(--fg4)]",
	done: "[--tn:var(--fg)] bg-foreground/7 text-fg2 shadow-[inset_0_0_0_1px_color-mix(in_oklch,var(--ok)_35%,var(--line2))]",
};

const TONE_COLOR: Record<Tone, string> = {
	ok: "var(--ok)",
	info: "var(--info)",
	warn: "var(--warn)",
	err: "var(--err)",
	neutral: "var(--fg4)",
	done: "color-mix(in oklch, var(--ok) 35%, var(--line2))",
};

/** The solid colour of a status outside its badge, such as a chart bar. */
export function statusColor(glyph: Glyph): string {
	return TONE_COLOR[TONE[glyph]];
}

/** A badge with a `reason` takes keyboard focus and shows the reason on hover and focus. */
export function StatusBadge({
	glyph,
	label,
	reason = "",
	className,
}: Pick<StatusStyle, "label" | "glyph"> & { reason?: string | undefined; className?: string | undefined }) {
	const tone = TONE[glyph];
	const badge = (
		<Badge
			variant="outline"
			data-status-badge={tone}
			tabIndex={reason === "" ? undefined : 0}
			className={cn(
				"h-5 justify-start gap-0 rounded-[5px] border-0 bg-[color-mix(in_oklch,var(--tn)_13%,transparent)] px-[7px] py-0 text-[12px] font-medium text-[color:color-mix(in_oklch,var(--tn)_72%,var(--fg))]",
				TONE_CLASS[tone],
				className,
			)}
		>
			{label}
		</Badge>
	);
	return <ReasonTooltip reason={reason} trigger={badge} />;
}

export function ResourceStatusBadge({ status }: { status: ResourceStatus | undefined }) {
	return <StatusBadge {...resourceStatusStyle(status)} />;
}

export const ROLLOUT_STYLE: Record<Rollout, StatusStyle & { short: string }> = {
	updating: { label: "Updating", short: "Updating", glyph: "spin" },
	failed: { label: "Update failed, previous version still serving", short: "Update failed", glyph: "err" },
};

const SUPERSEDED: StatusStyle = { label: "Completed", glyph: "done" };

export function DeploymentStatusBadge({
	phase,
	superseded = false,
	reason,
}: {
	phase: DeploymentStatus | undefined;
	superseded?: boolean;
	reason?: string;
}) {
	return <StatusBadge {...(superseded ? SUPERSEDED : deploymentPhaseStyle(phase))} reason={reason} />;
}
