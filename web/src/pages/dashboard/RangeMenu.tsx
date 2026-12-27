import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { ClockIcon } from "lucide-react";

import { Button } from "@/components/design/Button";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuRadioGroup,
	DropdownMenuRadioItem,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { DAY_MS } from "@/lib/time";

import { useRange } from "./Totals";
import { shortSpan, withRange, type DashboardScope } from "./widgets";

const HOUR_SECONDS = 3600;
const DAY_SECONDS = 24 * HOUR_SECONDS;
/** The ranges offered, up to the longest a widget stores. */
const PRESETS = [HOUR_SECONDS, 6 * HOUR_SECONDS, DAY_SECONDS, 7 * DAY_SECONDS, 30 * DAY_SECONDS];
const DASHBOARD = "dashboard";

/** The time range one widget shows: the dashboard's, or its own. */
export function RangeMenu({
	label,
	widget,
	scope,
	disabled,
	onChange,
}: {
	label: string;
	widget: DashboardWidget;
	scope: DashboardScope;
	disabled: boolean;
	onChange: (widget: DashboardWidget) => void;
}) {
	const { retentionMs = DAY_MS } = useRange(scope);
	const own = widget.rangeSeconds;
	const presets = PRESETS.filter((seconds) => seconds * 1000 <= retentionMs);
	// A stored range that is no preset stays a choice.
	const choices = own === undefined || presets.includes(own) ? presets : [...presets, own].toSorted((a, b) => a - b);
	const shown = own === undefined ? "Dashboard range" : shortSpan(own * 1000);
	return (
		<DropdownMenu>
			<DropdownMenuTrigger
				disabled={disabled}
				render={<Button variant="ghost" size="sm" aria-label={`${label} time range: ${shown}`} />}
			>
				<ClockIcon />
				{/* A narrow cell has room for the icon; the button's name still says what is picked. */}
				<span className={own === undefined ? "hidden @min-[280px]:inline" : undefined}>{shown}</span>
			</DropdownMenuTrigger>
			<DropdownMenuContent align="end">
				<DropdownMenuRadioGroup
					value={own?.toString() ?? DASHBOARD}
					onValueChange={(value: string) => {
						onChange(withRange(widget, value === DASHBOARD ? undefined : Number(value)));
					}}
				>
					<DropdownMenuRadioItem value={DASHBOARD} closeOnClick>
						Dashboard range
					</DropdownMenuRadioItem>
					{choices.map((seconds) => (
						<DropdownMenuRadioItem key={seconds} value={seconds.toString()} closeOnClick>
							{shortSpan(seconds * 1000)}
						</DropdownMenuRadioItem>
					))}
				</DropdownMenuRadioGroup>
			</DropdownMenuContent>
		</DropdownMenu>
	);
}
