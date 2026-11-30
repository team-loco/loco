import { useState, type ReactNode } from "react";
import { toJsonString } from "@bufbuild/protobuf";
import { AuditRecordSchema } from "@gen/loco/audit/v1/audit_pb";
import { BoxIcon, CopyIcon, UserIcon } from "lucide-react";

import { Badge } from "@/components/design/Badge";
import { CodeBlock } from "@/components/design/CodeBlock";
import { CollapsibleRow } from "@/components/design/CollapsibleRow";
import { CopyButton } from "@/components/design/CopyButton";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/design/DropdownMenu";
import { RowMenu } from "@/components/design/RowMenu";
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { useCopy } from "@/hooks/useCopy";
import { formatFullTime } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";
import { cn } from "@/lib/utils";
import { PanelNav } from "@/pages/observability/shared";

import type { AuditRow } from "./model";
import { OperatorTag } from "./OperatorTag";
import { fieldChanges } from "./record";

function Changes({ row }: { row: AuditRow }) {
	const [open, setOpen] = useState(false);
	const changes = fieldChanges(row.event.record);
	if (changes.length === 0) return null;
	return (
		<CollapsibleRow title="Changes" summary={`(${changes.length})`} open={open} onOpenChange={setOpen}>
			<ul aria-label="Changes" className="m-0 flex list-none flex-col gap-3 p-0 text-[12.5px]">
				{changes.map((change) => (
					<li key={change.field} className="flex min-w-0 flex-col gap-1 font-mono">
						<span className="min-w-0 overflow-x-auto whitespace-nowrap text-fg3">{change.field}</span>
						<span className="min-w-0 [overflow-wrap:anywhere]">
							<span className="text-muted-foreground">{change.before}</span>
							<span className="text-muted-foreground">{" → "}</span>
							<span>{change.after}</span>
						</span>
					</li>
				))}
			</ul>
		</CollapsibleRow>
	);
}

function IdField({ term, id }: { term: string; id: string }) {
	return (
		<Field term={term}>
			{id === "" ? (
				"—"
			) : (
				<span className="inline-flex max-w-full items-center gap-1">
					<span className="min-w-0 [overflow-wrap:anywhere]">{id}</span>
					<CopyButton text={id} name={`Copy ${term}`} toastText={`Copied ${term}`} />
				</span>
			)}
		</Field>
	);
}

function Field({ term, children, mono = true }: { term: string; children: ReactNode; mono?: boolean }) {
	return (
		<div className="grid grid-cols-[110px_minmax(0,1fr)] items-baseline gap-x-4 py-1.5">
			<dt className="text-fg3">{term}</dt>
			<dd className={cn("m-0 min-w-0 [overflow-wrap:anywhere]", mono && "font-mono text-[12.5px]")}>{children}</dd>
		</div>
	);
}

export function AuditDrawer({
	open,
	row,
	showOrg = false,
	onNewer,
	onOlder,
	onResource,
	onActor,
	onClose,
}: {
	open: boolean;
	row: AuditRow | undefined;
	showOrg?: boolean;
	onNewer: (() => void) | null;
	onOlder: (() => void) | null;
	onResource: (() => void) | null;
	onActor: () => void;
	onClose: () => void;
}) {
	const timePref = useTimePreferences();
	const [, copy] = useCopy();
	const raw = row === undefined ? "" : toJsonString(AuditRecordSchema, row.event.record, { prettySpaces: 2 });
	return (
		<Sheet
			open={open}
			onOpenChange={(next) => {
				if (!next) onClose();
			}}
		>
			<SheetContent size="wide" resizeKey="audit" showCloseButton={false}>
				{row !== undefined && (
					<>
						<SheetHeader className="items-start pr-4">
							<div className="flex min-w-0 flex-1 flex-col gap-1.5">
								<SheetTitle className="truncate text-[20px] font-normal tracking-[-0.02em]">{row.label}</SheetTitle>
								<SheetDescription className="truncate font-mono text-[12px] text-fg3">{row.detail}</SheetDescription>
							</div>
							<div className="flex shrink-0 items-center gap-0.5">
								<RowMenu label="More for this event">
									<DropdownMenuItem onClick={onActor}>
										<UserIcon />
										More by {row.actor.name}
									</DropdownMenuItem>
									{onResource !== null && (
										<DropdownMenuItem onClick={onResource}>
											<BoxIcon />
											More for {row.resource}
										</DropdownMenuItem>
									)}
									<DropdownMenuSeparator />
									{row.event.requestId !== "" && (
										<DropdownMenuItem
											onClick={() => {
												copy("request", row.event.requestId, "Copied request ID");
											}}
										>
											<CopyIcon />
											Copy request ID
										</DropdownMenuItem>
									)}
									<DropdownMenuItem
										onClick={() => {
											copy("json", raw, "Copied event as JSON");
										}}
									>
										<CopyIcon />
										Copy as JSON
									</DropdownMenuItem>
								</RowMenu>
								<PanelNav onPrev={onNewer} onNext={onOlder} onClose={onClose} />
							</div>
						</SheetHeader>
						<SheetBody>
							<dl className="m-0 shrink-0 text-[13px]">
								<Field term="Time">{formatFullTime(row.ms, false, timePref)}</Field>
								<Field term="Actor" mono={false}>
									{row.actor.name} {row.event.actedAsOperator && <OperatorTag />}
									{row.actor.detail !== "" && row.event.actorType !== "api_token" && (
										<span className="font-mono text-[12px] text-fg3"> {row.actor.detail}</span>
									)}
								</Field>
								{row.credential !== "" && (
									<Field term="Credential" mono={false}>
										{row.credential}
									</Field>
								)}
								{row.outcome !== null && (
									<Field term="Outcome" mono={false}>
										<Badge tone={row.outcome.tone} size="sm">
											{row.outcome.label}
										</Badge>
										{row.outcome.reason !== "" && <span className="text-fg2"> {row.outcome.reason}</span>}
									</Field>
								)}
								<IdField term="Event ID" id={row.event.id} />
								<Field term="Event">{row.event.type}</Field>
								{showOrg && <Field term="Organization">{row.org}</Field>}
								<Field term="Workspace">{row.workspace === "" ? "—" : row.workspace}</Field>
								<Field term="Resource">{row.resource === "" ? "—" : row.resource}</Field>
								<Field term="Environment">{row.environment === "" ? "—" : row.environment}</Field>
								<IdField term="Request ID" id={row.event.requestId} />
								{row.event.record.clientIp !== "" && <Field term="IP address">{row.event.record.clientIp}</Field>}
								{row.event.record.userAgent !== "" && <Field term="User agent">{row.event.record.userAgent}</Field>}
								<Field term="Sequence">#{row.event.seq.toLocaleString()}</Field>
							</dl>
							<Changes key={row.event.record.id} row={row} />
							<div className="flex min-h-64 flex-1 flex-col gap-1.5">
								<span className="shrink-0 text-[12.5px] text-fg3">Raw event</span>
								<CodeBlock
									language="json"
									copyLabel="Copy JSON"
									lineNumbers={false}
									wrap
									className="flex-1 [&_pre]:flex-1"
								>
									{raw}
								</CodeBlock>
							</div>
						</SheetBody>
					</>
				)}
			</SheetContent>
		</Sheet>
	);
}
