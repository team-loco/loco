import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { getErrorMessage } from "@/lib/error-handler";

export function EventStreamNotice({ error, onRetry }: { error: unknown; onRetry: () => void }) {
	if (error === null) return null;
	return (
		<Notice
			role="status"
			tone="warn"
			title="Live updates disconnected"
			action={
				<Button variant="ghost" size="sm" onClick={onRetry}>
					Reconnect
				</Button>
			}
		>
			{getErrorMessage(error, "Couldn’t receive new events.")} Showing the last loaded events.
		</Notice>
	);
}
