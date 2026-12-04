import { useQuery } from "@connectrpc/connect-query";
import { getResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { getErrorMessage } from "@/lib/error-handler";
import { ChevronDownIcon, ChevronUpIcon, PlusIcon, WebhookIcon, XIcon } from "lucide-react";
import type { KeyboardEventHandler } from "react";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { Link, useParams } from "react-router";

import { Button } from "@/components/design/Button";
import { CopyId } from "@/components/design/CopyId";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/design/DropdownMenu";
import { NavArrow } from "@/components/design/NavArrow";
import { RowMenu } from "@/components/design/RowMenu";
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { useCopy } from "@/hooks/useCopy";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useHeldWhileClosed } from "@/hooks/useHeldWhileClosed";
import { scopeLevel, useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { aroundWindow, windowValues } from "@/lib/obs-time";
import { cn, formatShortId } from "@/lib/utils";
import { auditPath, resourcePath, webhooksPath, observabilityPath, systemObservabilityPath } from "@/lib/routes";
import { agoLabel, formatFullTime } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { useObs } from "./context";
import { PlainCode } from "./shared";
import { eventDataLabel, eventJson, eventValue, producerText, severityStyle, type EventItem } from "./events";
import { quoteValue, withToken, queryStr } from "./query";

export function EventIcon({ item }: { item: EventItem }) {
	return (
		<StatusGlyph
			glyph={item.type === "resource.recovered" ? "ok" : severityStyle(item.severity).glyph}
			className={cn(item.severity === "normal" && "opacity-60")}
		/>
	);
}

type Props = {
	onKeyDown: KeyboardEventHandler<HTMLDivElement>;
	item: EventItem | null;
	onPrev: (() => void) | null;
	onNext: (() => void) | null;
	onClose: () => void;
};

export function EventDetail({ item, onKeyDown, ...nav }: Props) {
	const shown = useHeldWhileClosed(item, item !== null);
	return (
		<Sheet
			open={item !== null}
			onOpenChange={(open) => {
				if (!open) nav.onClose();
			}}
		>
			<SheetContent size="wide" resizeKey="event" showCloseButton={false} onKeyDown={onKeyDown}>
				{shown !== null && <EventBody item={shown} {...nav} />}
			</SheetContent>
		</Sheet>
	);
}

function EventBody({ item, onPrev, onNext, onClose }: Omit<Props, "item" | "onKeyDown"> & { item: EventItem }) {
	const { orgId, workspaceId, tokens, text, setQuery, installation, resourceById } = useObs();
	const { environments } = useEnvironments(!installation);
	const scopes = useMyScopes();
	const { clusterId = "" } = useParams();
	const eventOrg = item.event.orgId || orgId;
	const eventWorkspace = item.event.workspaceId || workspaceId;
	const tenantScope = eventOrg !== "" && eventWorkspace !== "";
	const admin = tenantScope && scopes.workspaceLevel(eventOrg, eventWorkspace) >= scopeLevel(Scope.ADMIN);
	const pref = useTimePreferences();
	const now = useNow();
	const [copied, copy] = useCopy();
	const raw = eventJson(item);
	const knownResource = resourceById.get(item.resourceId);
	const resource = useQuery(
		getResource,
		{ key: { case: "resourceId", value: item.resourceId } },
		{
			enabled: item.resourceId !== "" && knownResource === undefined,
		},
	);
	const resourceSlug = knownResource?.slug ?? resource.data?.resource?.slug ?? "";
	const diagnosticReady = item.resourceId === "" || resourceSlug !== "";
	const diagnosticUnavailable = resource.isPending
		? "Loading resource"
		: getErrorMessage(resource.error, "Resource details are unavailable");
	const envSlug = environments.find((e) => e.id === item.environmentId)?.slug ?? null;
	const environment = envSlug ?? item.environmentId;
	const diagnosticPath = (view: "logs" | "metrics") => {
		const link = { ...windowValues(aroundWindow(item.ts, now.getTime())), at: item.ts };
		if (tenantScope)
			return observabilityPath(eventOrg, eventWorkspace, view, {
				...link,
				env: environment,
				r: resourceSlug === "" ? [] : [resourceSlug],
			});
		let cluster = clusterId;
		if (cluster === "" && item.event.subjectType === "cluster") cluster = item.event.subjectId;
		const q = cluster === "" ? "" : queryStr([{ neg: false, key: "cluster", value: quoteValue(cluster) }], "");
		return systemObservabilityPath(view, { ...link, q });
	};
	const fields: { key: string; value: string; shown?: string; filter: boolean; href?: string }[] = [
		{ key: "type", value: item.type, filter: true },
		{ key: "resource", value: item.resourceName, filter: true },
		{ key: "environment", value: environment, filter: false },
		{ key: "region", value: item.region, filter: true },
		{ key: "reason", value: item.reason, filter: true },
		{
			key: "deployment",
			value: formatShortId(item.event.deploymentId),
			filter: false,
			href: resourcePath(item.event.orgId || orgId, item.event.workspaceId || workspaceId, item.resourceId, {
				env: envSlug ?? item.environmentId,
			}),
		},
		{
			key: "producer",
			value: eventValue(item, "producer"),
			shown: producerText(item.event, item.region),
			filter: true,
		},
		{ key: "cluster", value: item.event.producer?.id ?? "", filter: false },
		...Object.entries(item.event.data ?? {})
			.filter(
				([key, value]) =>
					value !== null &&
					value !== "" &&
					![
						"region",
						"reason",
						"message",
						"resource_name",
						"creator_name",
						"creator_email",
						"environmentId",
						"environment_id",
						"deploymentId",
					].includes(key),
			)
			.map(([key, value]) => ({
				key: eventDataLabel(key),
				value: typeof value === "string" ? value : JSON.stringify(value),
				filter: false,
			})),
	].filter((field) => field.value !== "");
	const filter = (key: string, value: string) => {
		setQuery(withToken(tokens, { key, value: quoteValue(value), neg: false }), text);
	};
	return (
		<>
			<SheetHeader className="pr-4">
				<EventIcon item={item} />
				<SheetTitle className="min-w-0 flex-1 truncate font-medium">{item.title}</SheetTitle>
				<div className="flex shrink-0 items-center gap-1">
					<Button
						variant="outline"
						size="icon"
						aria-label="Newer event"
						disabled={onPrev === null}
						onClick={() => {
							onPrev?.();
						}}
					>
						<ChevronUpIcon />
					</Button>
					<Button
						variant="outline"
						size="icon"
						aria-label="Older event"
						disabled={onNext === null}
						onClick={() => {
							onNext?.();
						}}
					>
						<ChevronDownIcon />
					</Button>
					<RowMenu label="Event actions">
						{item.event.requestId !== "" && (
							<DropdownMenuItem
								render={
									<Link
										to={`${installation ? "/system/audit" : auditPath(orgId)}?${new URLSearchParams({ request: item.event.requestId })}`}
									/>
								}
							>
								Open in audit log
							</DropdownMenuItem>
						)}
						<DropdownMenuItem
							onClick={() => {
								copy("id", item.id, "Copied event ID");
							}}
						>
							Copy event ID
						</DropdownMenuItem>
						<DropdownMenuItem
							onClick={() => {
								copy("json", raw, "Copied event as JSON");
							}}
						>
							Copy as JSON
						</DropdownMenuItem>
						<DropdownMenuSeparator />
						{(["logs", "metrics"] as const).map((view) => (
							<DropdownMenuItem
								key={view}
								disabled={!diagnosticReady}
								title={diagnosticReady ? undefined : diagnosticUnavailable}
								render={diagnosticReady ? <Link to={diagnosticPath(view)} /> : undefined}
							>
								{view === "logs" ? "View logs" : "View metrics"}
							</DropdownMenuItem>
						))}
						{item.resourceId !== "" && (
							<DropdownMenuItem
								render={
									<Link
										to={resourcePath(
											item.event.orgId || orgId,
											item.event.workspaceId || workspaceId,
											item.resourceId,
											{ env: envSlug ?? item.environmentId },
										)}
									/>
								}
							>
								Open resource
							</DropdownMenuItem>
						)}
					</RowMenu>
					<Button
						variant="ghost"
						size="icon"
						aria-label="Close event"
						title="Close"
						onClick={onClose}
						className="text-fg3 hover:text-foreground"
					>
						<XIcon />
					</Button>
				</div>
			</SheetHeader>
			<SheetBody>
				<div className="flex flex-wrap items-center gap-2 text-[12px] text-fg3">
					<time dateTime={new Date(item.ts).toISOString()}>{formatFullTime(item.ts, false, pref)}</time>
					<span>{agoLabel(item.ts, now.getTime())}</span>
					{admin && (
						<Button
							className="ml-auto"
							variant="outline"
							nativeButton={false}
							render={<Link to={webhooksPath(eventOrg, eventWorkspace, item.type)} />}
							title={`Get a webhook for every ${item.type}`}
						>
							<WebhookIcon />
							Subscribe
						</Button>
					)}
				</div>
				{item.message !== "" && (
					<PlainCode
						copied={copied === "msg"}
						copyLabel="Copy message"
						onCopy={() => {
							copy("msg", item.message);
						}}
					>
						{item.message}
					</PlainCode>
				)}
				<section aria-label="Attributes" className="flex min-w-0 flex-col gap-1">
					<h3 className="m-0 text-[12.5px] font-normal text-fg3">Attributes</h3>
					<dl className="m-0">
						{fields.map((field) => (
							<div
								key={field.key}
								className="group/attr grid grid-cols-[100px_minmax(0,1fr)_auto] items-center gap-2 border-b border-line py-1.5 last:border-b-0"
							>
								<dt className="truncate font-mono text-[12px] text-fg3" title={field.key}>
									{field.key}
								</dt>
								<dd className="m-0 break-words font-mono text-[12px]">
									{field.href === undefined ? (
										(field.shown ?? field.value)
									) : (
										<Link to={field.href} className="group/nav text-foreground no-underline">
											{field.value}
											<NavArrow />
										</Link>
									)}
								</dd>
								<span className="flex opacity-60 group-hover/attr:opacity-100 group-focus-within/attr:opacity-100">
									{field.filter && (
										<Button
											variant="ghost"
											size="icon-xs"
											title="Only this value"
											aria-label={`Only events with ${field.key} ${field.value}`}
											onClick={() => {
												filter(field.key, field.value);
											}}
										>
											<PlusIcon />
										</Button>
									)}
								</span>
							</div>
						))}
						{item.event.requestId !== "" && (
							<div className="grid grid-cols-[100px_minmax(0,1fr)] items-center gap-2 py-1.5">
								<dt className="font-mono text-[12px] text-fg3">request</dt>
								<dd className="m-0 min-w-0">
									<CopyId
										value={item.event.requestId}
										title="Copy request ID"
										className="max-w-full bg-panel2 font-mono text-[12px]"
									>
										<span className="truncate">{item.event.requestId}</span>
									</CopyId>
								</dd>
							</div>
						)}
					</dl>
				</section>
				<section aria-label="Raw event" className="flex min-w-0 flex-col gap-1">
					<h3 className="m-0 text-[12.5px] font-normal text-fg3">Raw event</h3>
					<PlainCode
						copied={copied === "raw"}
						copyLabel="Copy raw event"
						onCopy={() => {
							copy("raw", raw);
						}}
						wrap={false}
						className="max-h-[min(60vh,640px)] text-[12px]"
					>
						{raw}
					</PlainCode>
				</section>
			</SheetBody>
		</>
	);
}
