import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import type { CSSProperties } from "react";

import { cn } from "@/lib/utils";

import { COLUMNS, FILL, GAP_PX, ROW_PX, isTile, settled } from "./layout";
import { WidgetView } from "./WidgetView";
import type { DashboardScope } from "./widgets";

/** The drawn widgets at their places; one below the other in reading order where the columns are too narrow. */
export function WidgetGrid({ widgets, scope }: { widgets: readonly DashboardWidget[]; scope: DashboardScope }) {
	return (
		<div className="@container">
			<div
				className="grid grid-cols-2 @4xl:grid-cols-(--columns)"
				style={
					{
						"--columns": `repeat(${COLUMNS.toString()}, minmax(0, 1fr))`,
						gridAutoRows: ROW_PX,
						gap: GAP_PX,
					} as CSSProperties
				}
			>
				{settled(widgets).map((widget) => (
					<div
						key={widget.id}
						className={cn(
							"col-span-2 row-[span_var(--height)] min-w-0 @4xl:col-(--column) @4xl:row-(--row)",
							isTile(widget) && "@lg:col-span-1",
							FILL,
						)}
						style={
							{
								"--height": widget.height,
								"--column": `${(widget.x + 1).toString()} / span ${widget.width.toString()}`,
								"--row": `${(widget.y + 1).toString()} / span ${widget.height.toString()}`,
							} as CSSProperties
						}
					>
						<WidgetView widget={widget} scope={scope} growLeft={widget.x + widget.width === COLUMNS} />
					</div>
				))}
			</div>
		</div>
	);
}
