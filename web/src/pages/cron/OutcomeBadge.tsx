import { CronRunOutcome } from "@gen/loco/deployment/v1/cron_pb";

import { StatusBadge, type StatusStyle } from "@/components/design/StatusBadge";

const UNKNOWN: StatusStyle = { label: "Unknown", glyph: "off" };

const OUTCOMES: Partial<Record<CronRunOutcome, StatusStyle>> = {
	[CronRunOutcome.PENDING]: { label: "Queued", glyph: "draft" },
	[CronRunOutcome.RUNNING]: { label: "Running", glyph: "spin" },
	[CronRunOutcome.SUCCEEDED]: { label: "Succeeded", glyph: "ok" },
	[CronRunOutcome.FAILED]: { label: "Failed", glyph: "err" },
	[CronRunOutcome.TIMED_OUT]: { label: "Timed out", glyph: "err" },
	[CronRunOutcome.CANCELED]: { label: "Canceled", glyph: "off" },
	[CronRunOutcome.MISSED]: { label: "Missed", glyph: "warn" },
};

export function OutcomeBadge({ outcome }: { outcome: CronRunOutcome }) {
	return <StatusBadge {...(OUTCOMES[outcome] ?? UNKNOWN)} />;
}
