import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";

import { StatusBadge, type StatusStyle } from "@/components/design/StatusBadge";

const UNKNOWN: StatusStyle = { label: "Unknown", glyph: "off" };
const RETRIED: StatusStyle = { label: "Succeeded on retry", glyph: "warn" };

const OUTCOMES: Partial<Record<JobRunOutcome, StatusStyle>> = {
	[JobRunOutcome.PENDING]: { label: "Queued", glyph: "draft" },
	[JobRunOutcome.RUNNING]: { label: "Running", glyph: "spin" },
	[JobRunOutcome.SUCCEEDED]: { label: "Succeeded", glyph: "ok" },
	[JobRunOutcome.FAILED]: { label: "Failed", glyph: "err" },
	[JobRunOutcome.TIMED_OUT]: { label: "Timed out", glyph: "err" },
	[JobRunOutcome.CANCELED]: { label: "Canceled", glyph: "off" },
	[JobRunOutcome.MISSED]: { label: "Missed", glyph: "warn" },
};

/** A run's result; a run that succeeded after more than one attempt says so. */
export function OutcomeBadge({
	outcome,
	attempts = 1,
	reason,
}: {
	outcome: JobRunOutcome;
	attempts?: number;
	reason?: string;
}) {
	const retried = outcome === JobRunOutcome.SUCCEEDED && attempts > 1;
	return <StatusBadge {...(retried ? RETRIED : (OUTCOMES[outcome] ?? UNKNOWN))} reason={reason} />;
}
