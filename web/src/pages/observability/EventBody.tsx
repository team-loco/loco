import { CellText } from "@/components/design/DataTable";
import { FactChips } from "@/components/design/FactChips";
import { InlineCode } from "@/components/design/InlineCode";
import type { RuntimeEvent } from "@/lib/runtime-events";
import { cn } from "@/lib/utils";

import { eventCause, eventFacts, eventSummary } from "./events";

/** An event's sentence, its cause and its facts as labelled chips; `truncate` keeps the sentence to one line. */
export function EventBody({
	event,
	truncate = false,
	className,
}: {
	event: RuntimeEvent;
	truncate?: boolean;
	className?: string;
}) {
	const sentence = eventSummary(event);
	const cause = eventCause(event);
	return (
		<span className={cn("flex min-w-0 items-center gap-x-2 gap-y-1", truncate ? "" : "flex-wrap", className)}>
			{sentence !== "" && (truncate ? <CellText text={sentence} /> : <span className="break-words">{sentence}</span>)}
			{cause !== "" && <InlineCode className="shrink-0">{cause}</InlineCode>}
			<FactChips facts={eventFacts(event)} className="shrink-0" />
		</span>
	);
}
