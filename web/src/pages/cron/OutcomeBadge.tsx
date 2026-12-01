import { CronRunOutcome } from "@gen/loco/deployment/v1/cron_pb";

import { StatusBadge, type StatusStyle } from "@/components/design/StatusBadge";

const UNKNOWN: StatusStyle = { label: "Unknown", glyph: "off" };
const RETRIED: StatusStyle = { label: "Succeeded on retry", glyph: "warn" };

const OUTCOMES: Partial<Record<CronRunOutcome, StatusStyle>> = {
	[CronRunOutcome.PENDING]: { label: "Queued", glyph: "draft" },
	[CronRunOutcome.RUNNING]: { label: "Running", glyph: "spin" },
	[CronRunOutcome.SUCCEEDED]: { label: "Succeeded", glyph: "ok" },
	[CronRunOutcome.FAILED]: { label: "Failed", glyph: "err" },
	[CronRunOutcome.TIMED_OUT]: { label: "Timed out", glyph: "err" },
	[CronRunOutcome.CANCELED]: { label: "Canceled", glyph: "off" },
	[CronRunOutcome.MISSED]: { label: "Missed", glyph: "warn" },
};

/** A run's result; a run that succeeded after more than one attempt says so. */
export function OutcomeBadge({ outcome, attempts = 1 }: { outcome: CronRunOutcome; attempts?: number }) {
	const retried = outcome === CronRunOutcome.SUCCEEDED && attempts > 1;
	return <StatusBadge {...(retried ? RETRIED : (OUTCOMES[outcome] ?? UNKNOWN))} />;
}
