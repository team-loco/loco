import { createQueryOptions, useMutation, useTransport } from "@connectrpc/connect-query";
import { listSessions, revokeSession } from "@gen/loco/user/v1/user-UserService_connectquery";
import { type ListSessionsResponse, type Session, SessionKind } from "@gen/loco/user/v1/user_pb";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { LogOutIcon, MonitorIcon, SmartphoneIcon, TerminalIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { toast } from "@/lib/toast";

import { failedRead, retrying, useHeldError } from "@/hooks/useHeldError";
import { PartialError } from "@/components/design/ErrorState";
import { Badge } from "@/components/design/Badge";
import { Button } from "@/components/design/Button";
import { CellText, type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { getErrorMessage } from "@/lib/error-handler";
import { useNow } from "@/hooks/useNow";
import { type TimePreferences, formatFullTime, formatMonthDay, formatRelative, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { SettingsCard } from "./parts";
import { LogoutConfirm } from "./LogoutConfirm";
import { describeSession } from "./sessions";

const signedOutIcon = <LogOutIcon className="size-4" />;

function SessionTime({ ms, label, pref }: { ms: number; label: string; pref: TimePreferences }) {
	return (
		<time dateTime={new Date(ms).toISOString()} title={formatFullTime(ms, false, pref)}>
			{label}
		</time>
	);
}

export function ActiveSessions() {
	const pref = useTimePreferences();
	const transport = useTransport();
	const queryClient = useQueryClient();
	const options = createQueryOptions(listSessions, {}, { transport });
	const sessions = useQuery(options);
	const loadError = useHeldError(sessions.error, retrying(sessions));
	const nowMs = useNow(60_000).getTime();
	const [asking, setAsking] = useState<string | null>(null);
	const [loggingOut, setLoggingOut] = useState(false);
	const revoke = useMutation(revokeSession, {
		async onSuccess(_, { sessionId }) {
			const revoked = sessions.data?.sessions.find((session) => session.id === sessionId);
			await queryClient.cancelQueries({ queryKey: options.queryKey, exact: true });
			queryClient.setQueryData<ListSessionsResponse>(options.queryKey, (data) =>
				data === undefined ? data : { ...data, sessions: data.sessions.filter((session) => session.id !== sessionId) },
			);
			setAsking(null);
			if (revoked !== undefined) toast(`Signed out ${describeSession(revoked).label}`, { icon: signedOutIcon });
		},
	});

	const rows = sessions.data?.sessions.toSorted((a, b) => Number(b.current) - Number(a.current)) ?? [];

	const actions = (session: Session): ReactNode => {
		const { label } = describeSession(session);
		if (session.current)
			return (
				<Button
					variant="outline"
					size="sm"
					onClick={() => {
						setLoggingOut(true);
					}}
				>
					Log out
				</Button>
			);
		if (asking === session.id)
			return (
				<div
					role="group"
					aria-label="Confirm sign out"
					className="flex flex-wrap items-center gap-1.5 text-[12.5px] text-fg2"
				>
					<span className="mr-1">Sign out this session?</span>
					<Button
						variant="outline"
						size="sm"
						onClick={() => {
							setAsking(null);
						}}
					>
						Cancel
					</Button>
					<Button
						variant="destructive-outline"
						size="sm"
						disabled={revoke.isPending}
						onClick={() => {
							revoke.mutate({ sessionId: session.id });
						}}
					>
						{revoke.isPending ? "Signing out…" : "Sign out"}
					</Button>
					{revoke.isError && (
						<p role="alert" className="basis-full text-bad-fg">
							{getErrorMessage(revoke.error, "Could not sign out this session")}
						</p>
					)}
				</div>
			);
		return (
			<Button
				variant="outline"
				size="sm"
				aria-label={`Sign out ${label} session`}
				onClick={() => {
					revoke.reset();
					setAsking(session.id);
				}}
			>
				Sign out
			</Button>
		);
	};
	const table = useDataTable("active-sessions", {
		columns: sessionColumns(pref, nowMs, actions),
		data: rows,
		getRowId: (session) => session.id,
	});

	return (
		<section className="mt-5 flex min-w-0 flex-col gap-3" aria-labelledby="active-sessions-title">
			<h3 id="active-sessions-title" className="flex items-baseline gap-2 text-[13.5px] font-medium">
				Active sessions
				{sessions.isSuccess && <span className="font-mono text-[12px] font-normal text-fg3">{rows.length}</span>}
			</h3>
			{loadError !== null && (
				<PartialError
					title="Couldn’t load active sessions"
					detail={getErrorMessage(loadError)}
					error={loadError}
					onRetry={sessions.refetch}
				/>
			)}
			{(!failedRead(sessions) || rows.length > 0) && (
				<SettingsCard>
					<DataTable
						table={table}
						label="Active sessions"
						loading={sessions.isPending}
						className="[--row-h:62px]"
						empty={<p className="px-5 py-4 text-fg3">No active sessions.</p>}
					/>
				</SettingsCard>
			)}
			<LogoutConfirm
				open={loggingOut}
				onClose={() => {
					setLoggingOut(false);
				}}
			/>
		</section>
	);
}

function SessionChip({ term, value }: { term: string; value: string }) {
	if (value === "") return null;
	return (
		<Badge size="sm" title={term} aria-label={`${term} ${value}`} className="font-mono font-normal text-fg2">
			{value}
		</Badge>
	);
}

function sessionIcon(session: Session) {
	if (session.kind === SessionKind.CLI) return TerminalIcon;
	if (/iPhone|Android/.test(session.userAgent)) return SmartphoneIcon;
	return MonitorIcon;
}

function sessionColumns(
	pref: TimePreferences,
	nowMs: number,
	actions: (session: Session) => ReactNode,
): DataColumn<Session>[] {
	return [
		{
			id: "device",
			header: "Device",
			size: 350,
			minSize: 160,
			enableHiding: false,
			meta: { grow: true, fit: true, fitMax: 480 },
			cell: ({ row: { original: session } }) => {
				const { label, system, version, ipAddress } = describeSession(session);
				const Icon = sessionIcon(session);
				return (
					<div className="flex min-w-0 items-center gap-3">
						<Icon className="size-4 shrink-0 text-fg3" aria-hidden />
						<div className="flex min-w-0 flex-col gap-0.5">
							<div className="flex flex-wrap items-center gap-2">
								<CellText text={label} className="text-[13.5px] font-medium" />
								{session.current && (
									<Badge size="sm" tone="info">
										{session.kind === SessionKind.CLI ? "This session" : "This browser"}
									</Badge>
								)}
							</div>
							{(system !== "" || ipAddress !== "") && (
								<div className="flex min-w-0 flex-wrap items-center gap-1.5">
									<SessionChip term="System" value={system} />
									<SessionChip term="Version" value={version} />
									<SessionChip term="IP address" value={ipAddress} />
								</div>
							)}
						</div>
					</div>
				);
			},
		},
		{
			id: "active",
			header: "Last active",
			size: 160,
			minSize: 110,
			enableHiding: false,
			cell: ({ row: { original: session } }) => {
				const ms = maybeTsMs(session.lastUsedAt);
				return ms === undefined ? (
					"—"
				) : (
					<SessionTime ms={ms} label={formatRelative(ms, nowMs, { past: true })} pref={pref} />
				);
			},
		},
		{
			id: "created",
			header: "Signed in",
			size: 140,
			minSize: 100,
			enableHiding: false,
			cell: ({ row: { original: session } }) => {
				const ms = maybeTsMs(session.createdAt);
				return ms === undefined ? "—" : <SessionTime ms={ms} label={formatMonthDay(ms, pref)} pref={pref} />;
			},
		},
		{
			id: "actions",
			enableHiding: false,
			meta: { pinEnd: true },
			cell: ({ row }): ReactNode => actions(row.original),
		},
	];
}
