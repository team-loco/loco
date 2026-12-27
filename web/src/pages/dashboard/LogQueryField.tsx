import { LogOrder } from "@gen/loco/observability/v1/observability_pb";
import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { useRef, useState } from "react";

import { Button } from "@/components/design/Button";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { isRefused, useQueryLogs } from "@/hooks/useQueryLogs";
import { getErrorMessage } from "@/lib/error-handler";
import { usePinnedQueries } from "@/lib/preferences";

import { useLogsRead } from "./useLogsRead";
import type { DashboardScope } from "./widgets";

/** The most bytes the API takes in a query. */
const MAX_QUERY = 4096;

/** A log query, written here or taken from the pinned ones; the server says what is wrong with it. */
export function LogQueryField({
	label,
	value,
	widget,
	scope,
	disabled,
	onChange,
}: {
	label: string;
	value: string;
	widget: DashboardWidget;
	scope: DashboardScope;
	disabled: boolean;
	onChange: (value: string) => void;
}) {
	// What is typed and not yet applied; undefined shows the widget's query.
	const [typed, setTyped] = useState<string>();
	// Applies what is typed; closing the panel by Escape or a click outside leaves the box without a blur.
	const pendingRef = useRef<() => void>(undefined);
	const [applyOnLeave] = useState(() => () => () => {
		pendingRef.current?.();
		pendingRef.current = undefined;
	});
	const [pinned] = usePinnedQueries(scope.workspaceId, "logs");
	const { selection, spanMs } = useLogsRead(widget, scope);
	const checked = useQueryLogs({
		workspaceId: scope.workspaceId,
		environmentId: scope.environmentId,
		resourceIds: selection.ids,
		spanMs,
		query: value,
		order: LogOrder.NEWEST_FIRST,
		limit: 1,
		enabled: selection.ready && value !== "",
	});
	const apply = () => {
		pendingRef.current?.();
		pendingRef.current = undefined;
		setTyped(undefined);
	};
	return (
		<div className="flex min-w-0 flex-col gap-2">
			<Field
				label={label}
				hint="Such as level:error. Empty matches every line."
				error={isRefused(checked.error) ? getErrorMessage(checked.error) : undefined}
			>
				<form
					ref={applyOnLeave}
					onSubmit={(event) => {
						event.preventDefault();
						apply();
					}}
				>
					<Input
						className="font-mono"
						value={typed ?? value}
						maxLength={MAX_QUERY}
						disabled={disabled}
						autoComplete="off"
						spellCheck={false}
						onChange={(event) => {
							const text = event.target.value;
							setTyped(text);
							pendingRef.current =
								text === value
									? undefined
									: () => {
											onChange(text);
										};
						}}
						onBlur={apply}
					/>
				</form>
			</Field>
			{pinned.length > 0 && (
				<ul aria-label="Pinned queries" className="m-0 flex list-none flex-wrap gap-1.5 p-0">
					{pinned.map((query) => (
						<li key={query} className="max-w-full">
							<Button
								variant="outline"
								size="sm"
								className="max-w-full font-mono text-[11.5px]"
								disabled={disabled}
								aria-pressed={query === value}
								onClick={() => {
									pendingRef.current = undefined;
									setTyped(undefined);
									onChange(query);
								}}
							>
								<span className="truncate">{query}</span>
							</Button>
						</li>
					))}
				</ul>
			)}
		</div>
	);
}
