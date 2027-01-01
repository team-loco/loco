import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { useRef, useState, type ReactNode } from "react";

import { Badge } from "@/components/design/Badge";
import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogContent, DialogDescription, DialogFooter } from "@/components/design/Dialog";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { RadioCard, RadioGroup } from "@/components/design/RadioGroup";
import { pluralize } from "@/lib/format";

import { MAX_WIDGETS, addBelow, settled } from "./layout";
import { readLayoutLink } from "./read-link";
import { useSelections } from "./useSelections";
import { namedResources, widgetKind, type DashboardScope } from "./widgets";

type Mode = "add" | "replace";

/** A link's widgets, what importing them changes, and the question whether to. */
export function ImportDialog({
	link,
	current,
	scope,
	saving,
	error,
	onLink,
	onImport,
	onClose,
}: {
	link: string;
	/** The person's saved layout. */
	current: readonly DashboardWidget[];
	scope: DashboardScope;
	saving: boolean;
	/** Why the last import was not saved. */
	error: ReactNode;
	onLink: (link: string) => void;
	onImport: (widgets: DashboardWidget[]) => void;
	onClose: () => void;
}) {
	const [picked, setPicked] = useState<Mode>();
	const popupRef = useRef<HTMLDivElement>(null);
	const fieldRef = useRef<HTMLInputElement>(null);
	const shared = link.trim() === "" ? undefined : readLayoutLink(link);
	const incoming = shared !== undefined && "widgets" in shared ? shared.widgets : [];
	const fits = current.length + incoming.length <= MAX_WIDGETS;
	// Replacing removes widgets, so it is never picked for the person.
	const unfit = picked === "add" && !fits;
	const mode = unfit ? undefined : (picked ?? (fits ? "add" : undefined));
	// The service map names the resources it hides, which it needs none of.
	const charted = incoming.filter((widget) => widget.settings.case !== "serviceMap");
	const missing = useSelections(scope, charted.map(namedResources)).filter((s) => s.missing > 0).length;
	const theirs = pluralize(current.length, "widget");

	const confirm = () => {
		if (mode === undefined) return;
		// Ids of their own: a shared widget keeps none that a widget here already has.
		const added = incoming.map((widget) => ({ ...widget, id: crypto.randomUUID() }));
		onImport(mode === "add" ? addBelow(current, added) : settled(added));
	};

	return (
		<Dialog
			open
			onOpenChange={(open: boolean) => {
				// Closing would hide whether a save under way succeeds.
				if (!open && !saving) onClose();
			}}
		>
			<DialogContent
				ref={popupRef}
				size="form"
				title="Import dashboard"
				showCloseButton={!saving}
				// A link already in the field asks for an answer, not for typing.
				initialFocus={() => (link === "" ? fieldRef.current : popupRef.current)}
			>
				<DialogBody className="gap-5">
					<DialogDescription>
						Paste a link someone shared. Its widgets are copied into your layout for{" "}
						<InlineCode>{scope.envName}</InlineCode>.
					</DialogDescription>
					<Field label="Share link" error={shared !== undefined && "problem" in shared ? shared.problem : undefined}>
						<Input
							ref={fieldRef}
							value={link}
							autoComplete="off"
							spellCheck={false}
							onChange={(event) => {
								onLink(event.target.value);
							}}
						/>
					</Field>
					{incoming.length > 0 && (
						<>
							<div className="flex flex-col gap-1.5">
								<span className="text-[13px] font-medium">{pluralize(incoming.length, "widget")}</span>
								<ul aria-label="Widgets in the link" className="m-0 flex list-none flex-wrap gap-1.5 p-0">
									{incoming.map((widget) => (
										<li key={widget.id}>
											<Badge tone="muted">{widgetKind(widget)?.name}</Badge>
										</li>
									))}
								</ul>
							</div>
							<RadioGroup
								aria-label="How to import"
								className="grid-cols-2 gap-2.5"
								value={mode ?? ""}
								onValueChange={(value) => {
									setPicked(value === "replace" ? "replace" : "add");
								}}
							>
								<RadioCard value="add" disabled={!fits} className="gap-0.5 px-3 py-2.5">
									<span className="text-[13px] font-medium">Add below</span>
									<span className="text-[12px] text-fg3">
										{fits ? `Keep your ${theirs}` : `A layout holds ${MAX_WIDGETS.toString()} widgets`}
									</span>
								</RadioCard>
								<RadioCard value="replace" className="gap-0.5 px-3 py-2.5">
									<span className="text-[13px] font-medium">Replace</span>
									<span className="text-[12px] text-fg3">Remove your {theirs}</span>
								</RadioCard>
							</RadioGroup>
						</>
					)}
					{missing > 0 && (
						<Notice tone="warn">
							{pluralize(missing, "widget")} {missing === 1 ? "names" : "name"} a resource that{" "}
							<InlineCode>{scope.envName}</InlineCode> doesn’t have or you can’t read. Pick another under Customize
							after importing.
						</Notice>
					)}
					{error}
				</DialogBody>
				<DialogFooter>
					<Button variant="outline" disabled={saving} onClick={onClose}>
						Cancel
					</Button>
					<Button disabled={incoming.length === 0 || mode === undefined || saving} onClick={confirm}>
						Import
					</Button>
				</DialogFooter>
			</DialogContent>
		</Dialog>
	);
}
