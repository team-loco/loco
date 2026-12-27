import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/design/Sheet";

import { MAX_WIDGETS } from "./layout";
import { widgetKind } from "./widgets";

/** The kinds that can be added, each with how many the draft already holds. */
export function AddWidgetSheet({
	open,
	onOpenChange,
	templates,
	draft,
	onAdd,
}: {
	open: boolean;
	onOpenChange: (open: boolean) => void;
	/** One widget of each kind this installation draws. */
	templates: readonly DashboardWidget[];
	draft: readonly DashboardWidget[];
	onAdd: (template: DashboardWidget) => void;
}) {
	const full = draft.length >= MAX_WIDGETS;
	return (
		<Sheet open={open} onOpenChange={onOpenChange}>
			<SheetContent>
				<SheetHeader>
					<div className="flex min-w-0 flex-1 flex-col gap-1">
						<SheetTitle>Add widget</SheetTitle>
						<SheetDescription>Each widget shows this environment.</SheetDescription>
					</div>
				</SheetHeader>
				<SheetBody>
					{full && (
						<Notice tone="warn" role="status">
							A dashboard holds up to {MAX_WIDGETS} widgets. Remove one to add another.
						</Notice>
					)}
					<ul className="m-0 flex list-none flex-col divide-y divide-line p-0">
						{templates.map((template) => {
							const kind = widgetKind(template)!;
							const count = draft.filter((widget) => widget.settings.case === template.settings.case).length;
							return (
								<li key={template.id} className="flex items-center gap-4 py-3">
									<span className="flex min-w-0 flex-1 flex-col gap-0.5">
										<span className="text-[13.5px] font-medium">{kind.name}</span>
										<span className="text-[12.5px] text-fg3">{kind.description}</span>
										{count > 0 && <span className="text-[12px] text-fg3">{count} on the dashboard</span>}
									</span>
									<Button
										variant="outline"
										size="sm"
										disabled={full}
										aria-label={`Add ${kind.name}`}
										onClick={() => {
											onAdd(template);
										}}
									>
										Add
									</Button>
								</li>
							);
						})}
					</ul>
				</SheetBody>
			</SheetContent>
		</Sheet>
	);
}
