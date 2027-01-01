import { useMutation, useQuery } from "@connectrpc/connect-query";
import {
	createMember,
	deleteMember,
	listOrgWorkspaces,
	setMemberScopes,
} from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { keepPreviousData } from "@tanstack/react-query";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { useState } from "react";

import { Pager } from "@/components/design/Pager";
import { SearchInput } from "@/components/design/SearchInput";
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useHeldWhileClosed } from "@/hooks/useHeldWhileClosed";
import { accessLabel, LEVEL_LABEL, presetOf, scopesFor, type ScopeName } from "@/lib/access";
import { toastConnectError } from "@/lib/error-handler";
import { useShownPage, useTokenPage } from "@/hooks/useTokenPage";
import { formatTotal, pagedRows, tokenPageLabel, tokenPager, type Paging } from "@/lib/paging";
import { userLabel } from "@/lib/user";
import { cn } from "@/lib/utils";

import { MemberAvatar } from "./MemberAvatar";
import { LEVELS, levelBlocked, type Level, type Member } from "./model";

const PAGE_SIZES = [25] as const;
const PRESSED: Record<Level, string> = {
	0: "data-pressed:text-fg3 aria-pressed:text-fg3",
	1: "",
	2: "data-pressed:text-info-fg aria-pressed:text-info-fg",
	3: "data-pressed:text-warn-fg aria-pressed:text-warn-fg",
};
const ACCESS_PARAMS = {
	aq: parseAsString.withDefault(""),
	af: parseAsStringLiteral(["has", "all"] as const),
};

export function WorkspaceAccessDrawer({
	orgId,
	member,
	holds,
	onClose,
	onChanged,
}: {
	orgId: string;
	member: Member | null;
	holds: (workspaceId: string, scope: ScopeName) => boolean;
	onClose: () => void;
	onChanged: () => Promise<void>;
}) {
	const shown = useHeldWhileClosed(member, member !== null);
	const [, setAccessParams] = useQueryStates(ACCESS_PARAMS, { history: "replace" });
	const user = shown?.member.user;
	return (
		<Sheet
			open={member !== null}
			onOpenChange={(open) => {
				if (open) return;
				void setAccessParams({ aq: null, af: null });
				onClose();
			}}
		>
			<SheetContent size="wide">
				<SheetHeader>
					<MemberAvatar
						name={user?.name ?? ""}
						email={user?.email ?? ""}
						avatarUrl={user?.avatarUrl ?? ""}
						className="size-[26px] shrink-0"
					/>
					<span className="flex min-w-0 items-baseline gap-2">
						<SheetTitle className="shrink-0">{user === undefined ? "" : userLabel(user)}</SheetTitle>
						<SheetDescription className="truncate font-mono text-[12px]">{user?.email}</SheetDescription>
					</span>
				</SheetHeader>
				{shown !== null && (
					<AccessRows key={shown.member.user?.id} orgId={orgId} member={shown} holds={holds} onChanged={onChanged} />
				)}
			</SheetContent>
		</Sheet>
	);
}

function AccessRows({
	orgId,
	member,
	holds,
	onChanged,
}: {
	orgId: string;
	member: Member;
	holds: (workspaceId: string, scope: ScopeName) => boolean;
	onChanged: () => Promise<void>;
}) {
	const create = useMutation(createMember);
	const set = useMutation(setMemberScopes);
	const remove = useMutation(deleteMember);
	const [busy, setBusy] = useState<string | null>(null);
	const [{ aq: q, af }, setAccessParams] = useQueryStates(ACCESS_PARAMS, { history: "replace" });
	const show = af ?? (member.workspaces.length > 0 ? "has" : "all");
	const userId = member.member.user?.id ?? "";
	const query = q.trim();
	const granted = member.workspaces.filter((w) => w.name.toLowerCase().includes(query.toLowerCase()));
	const [paging, setPaging] = useState<Paging>({ page: 0, size: PAGE_SIZES[0] });
	const grantedPage = pagedRows(granted, paging, setPaging, PAGE_SIZES);
	const [tokens, setTokens] = useState<string[]>([]);
	const all = useTokenPage(listOrgWorkspaces, { orgId, pageSize: PAGE_SIZES[0], query }, tokens, {
		enabled: show === "all",
		placeholderData: keepPreviousData,
	});
	const allCount = useQuery(listOrgWorkspaces, {
		orgId,
		pageSize: 1,
		pageToken: "",
		includeTotalCount: true,
		query: "",
	});
	const allRows = all.query.data?.workspaces ?? [];
	const allPager = tokenPager(tokens, all.nextPageToken, (next) => {
		if (!all.query.isPlaceholderData) setTokens(next ?? []);
	});
	const allShown = useShownPage(
		allPager.page,
		tokenPageLabel(allPager.page, PAGE_SIZES[0], allRows.length, all.total),
		all.query.isPlaceholderData,
	);
	const rows = show === "has" ? grantedPage.rows : allRows;
	const pager =
		show === "has"
			? grantedPage.pager
			: {
					...allPager,
					...allShown,
					total: allRows.length,
					pageSizes: PAGE_SIZES,
				};
	const loading = show === "all" && all.query.isPending;
	const resetPage = () => {
		setPaging((current) => ({ ...current, page: 0 }));
		setTokens([]);
	};

	const apply = async (workspaceId: string, current: ScopeName[], level: Level) => {
		if (presetOf(current) === level) return;
		const scopes = scopesFor(level);
		setBusy(workspaceId);
		try {
			if (level === 0) await remove.mutateAsync({ workspaceId, userId });
			else if (current.length === 0) await create.mutateAsync({ workspaceId, userId, scopes });
			else await set.mutateAsync({ workspaceId, userId, scopes });
		} catch (err) {
			toastConnectError(err, "Failed to change workspace access");
		} finally {
			await onChanged();
			setBusy(null);
		}
	};

	return (
		<>
			<div className="flex flex-wrap items-center gap-2.5 border-b border-line px-6 py-3">
				<ToggleGroup
					variant="segmented"
					aria-label="Show workspaces"
					value={[show]}
					onValueChange={(v: string[]) => {
						if (v[0] === "has" || v[0] === "all") {
							void setAccessParams({ af: v[0] });
							resetPage();
						}
					}}
				>
					<ToggleGroupItem value="has" count={member.workspaces.length}>
						Has access
					</ToggleGroupItem>
					<ToggleGroupItem
						value="all"
						count={allCount.data === undefined ? undefined : formatTotal(allCount.data.totalCount)}
					>
						All workspaces
					</ToggleGroupItem>
				</ToggleGroup>
				<SearchInput
					value={q}
					onChange={(e) => {
						void setAccessParams({ aq: e.target.value });
						resetPage();
					}}
					onClear={() => {
						void setAccessParams({ aq: null });
						resetPage();
					}}
					placeholder="Search workspaces"
					aria-label="Search workspaces"
					className="ml-auto min-w-0 flex-[1_1_120px]"
				/>
			</div>
			<SheetBody className="gap-0 pt-1">
				{rows.length === 0 && !loading && (
					<span className="py-6 text-center text-fg3">
						{query !== "" ? "No workspace matches." : "No access to any workspace yet."}
					</span>
				)}
				<ul className="m-0 flex list-none flex-col p-0">
					{rows.map((w) => {
						const current = member.workspaces.find((a) => a.id === w.id)?.scopes ?? [];
						const preset = presetOf(current);
						const held = (s: ScopeName) => holds(w.id, s);
						return (
							<li
								key={w.id}
								className="flex min-h-11 flex-wrap items-center gap-3 border-b border-line py-1.5 last:border-b-0"
							>
								<span className="min-w-0 flex-1 truncate font-mono text-[12.5px]">{w.name}</span>
								{preset === null && <span className="text-[12px] text-fg2">{accessLabel(current)}</span>}
								<ToggleGroup
									variant="segmented"
									aria-label={`Access to ${w.name}`}
									value={preset === null ? [] : [preset.toString()]}
									onValueChange={(v: string[]) => {
										const next = LEVELS.find((l) => l.toString() === v[0]);
										if (next !== undefined) void apply(w.id, current, next);
									}}
								>
									{LEVELS.map((l) => {
										const reason = levelBlocked(current, l, held);
										return (
											<ToggleGroupItem
												key={l}
												value={l.toString()}
												disabled={busy !== null || reason !== null}
												title={reason ?? undefined}
												className={cn("disabled:opacity-45", PRESSED[l])}
											>
												{LEVEL_LABEL[l]}
											</ToggleGroupItem>
										);
									})}
								</ToggleGroup>
							</li>
						);
					})}
				</ul>
			</SheetBody>
			<Pager {...pager} className="border-t border-line px-6" />
		</>
	);
}
