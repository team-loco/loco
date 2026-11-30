import type { CronRunOutcome } from "@gen/loco/deployment/v1/cron_pb";

import { StatusBadge } from "@/components/design/StatusBadge";
import { outcomeStyle } from "@/lib/cron";

export function OutcomeBadge({ outcome }: { outcome: CronRunOutcome }) {
	return <StatusBadge {...outcomeStyle(outcome)} />;
}
