import { useQuery } from "@connectrpc/connect-query";
import { getOrg, listOrgMembers } from "@gen/loco/org/v1/org-OrgService_connectquery";
import { listOrgs } from "@gen/loco/admin/v1/org-OrgAdminService_connectquery";
import type { OrgMember } from "@gen/loco/org/v1/org_pb";
import { listOrgWorkspaces } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { keepPreviousData } from "@tanstack/react-query";
import { ExternalLinkIcon } from "lucide-react";
import { useQueryStates } from "nuqs";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router";

import { ErrorState, PartialError } from "@/components/design/ErrorState";
import { Button } from "@/components/design/Button";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { CopyId } from "@/components/design/CopyId";
import { Page, PageHeader, PageLoading, Section } from "@/components/design/Page";
import { Pager } from "@/components/design/Pager";
import { ElevationRequired } from "@/components/shell/ElevationControl";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useShownPage } from "@/hooks/useTokenPage";
import { elevationRequired } from "@/lib/elevation";
import { formatCount } from "@/lib/format";
import { notFound, resourceMissing } from "@/lib/not-found";
import { pageTokensParser, tokenPageLabel, tokenPager } from "@/lib/paging";
import { workspacePath } from "@/lib/routes";
import { orgSummaryRequest, systemAccess } from "@/lib/system";
import { userLabel } from "@/lib/user";

import { OrgWorkspaces } from "./OrgWorkspaces";
import { OrgSuspensionButton } from "./OrgActions";
import { OrgLimitsSection } from "./OrgLimits";
import { OrgStateBadge, SystemDate, SystemTime } from "./shared";
import { retrying, useHeldError } from "@/hooks/useHeldError";

function orgTeamPath(orgId: string): string {
	return `/org/${orgId}/team`;
}

const MEMBER_PAGE = 25;

function Unknown() {
	return <span className="text-fg3">—</span>;
}

function countOr(count: bigint | number | undefined): ReactNode {
	return count === undefined ? <Unknown /> : formatCount(Number(count));
}
const MEMBER_PAGE_SIZES = [MEMBER_PAGE] as const;
const PARAMS = { members: pageTokensParser };

function Fact({ label, children }: { label: string; children: ReactNode }) {
	return (
		<div className="flex min-w-0 flex-col gap-1">
			<dt className="text-[12.5px] text-fg3">{label}</dt>
			<dd className="m-0 min-w-0 text-[13.5px]">{children}</dd>
		</div>
	);
}

const MEMBER_COLUMNS: DataColumn<OrgMember>[] = [
	{
		id: "name",
		header: "Member",
		size: 220,
		minSize: 120,
		meta: { primary: true, fit: true, fitMax: 280 },
		cell: ({ row: { original: m } }) => <CellText text={m.user === undefined ? "" : userLabel(m.user)} />,
	},
	{
		id: "email",
		header: "Email",
		size: 260,
		minSize: 140,
		meta: { grow: true, hideOnMobile: true },
		cell: ({ row: { original: m } }) => <CellText text={m.user?.email ?? ""} className="text-fg2" />,
	},
	{
		id: "role",
		header: "Role",
		size: 100,
		minSize: 80,
		cell: ({ row: { original: m } }) => (m.scopes.includes("admin") ? "Admin" : "Member"),
	},
	{
		id: "joined",
		header: "Joined",
		size: 140,
		minSize: 100,
		meta: { hideOnMobile: true, cellClassName: "whitespace-nowrap text-[12.5px] text-fg3" },
		cell: ({ row: { original: m } }) => <SystemDate ts={m.joinedAt} />,
	},
];

function Members({ orgId, total }: { orgId: string; total: number | undefined }) {
	const [params, setParams] = useQueryStates(PARAMS, { history: "replace" });
	const members = useQuery(
		listOrgMembers,
		{ orgId, pageSize: MEMBER_PAGE, pageToken: params.members.at(-1) ?? "" },
		{ placeholderData: keepPreviousData },
	);
	const membersError = useHeldError(members.error, retrying(members));
	const rows = members.data?.members ?? [];
	const pager = tokenPager(params.members, members.data?.nextPageToken ?? "", (tokens) => {
		if (!members.isPlaceholderData) void setParams({ members: tokens });
	});
	const shown = useShownPage(
		pager.page,
		tokenPageLabel(pager.page, MEMBER_PAGE, rows.length, total),
		members.isPlaceholderData,
	);
	const table = useDataTable("system-org-members", {
		columns: MEMBER_COLUMNS,
		data: rows,
		getRowId: (m) => m.user?.id ?? "",
	});
	return (
		<Section title="Members" count={total === undefined ? undefined : formatCount(total)}>
			{membersError !== null ? (
				<div className="p-3">
					<PartialError title="Couldn’t load the members" error={membersError} onRetry={members.refetch} />
				</div>
			) : (
				<>
					<DataTable table={table} label="Members" loading={members.isPending} />
					<Pager
						label={shown.label}
						page={shown.page}
						total={rows.length}
						pageSizes={MEMBER_PAGE_SIZES}
						loading={members.isPlaceholderData}
						onFirst={pager.onFirst}
						onPrev={pager.onPrev}
						onNext={pager.onNext}
					/>
				</>
			)}
		</Section>
	);
}

export function SystemOrgDetail() {
	const { orgId = "" } = useParams();
	const admin = systemAccess(useMyScopes().scopes) === "admin";
	const got = useQuery(getOrg, { orgId }, { retry: false });
	const found = useQuery(listOrgs, orgSummaryRequest(orgId));
	const firstWorkspace = useQuery(listOrgWorkspaces, { orgId, pageSize: 1 });
	// Without an elevation the installation's organization list still names the organization, for Suspend and Resume.
	const elevate = elevationRequired(got.error);
	const listed = elevate ? found : got;
	const listedError = useHeldError(listed.error, retrying(listed));
	if (listed.isPending && listedError === null) return <PageLoading />;
	if (resourceMissing(got.error, false)) notFound();
	if (listedError !== null) {
		return (
			<ErrorState
				error={listedError}
				what="the organization"
				rpc={elevate ? listOrgs : getOrg}
				onRetry={listed.refetch}
			/>
		);
	}
	// The owners and counts come from the organization list, which matches the ID as text.
	const summary = found.data?.orgs.find((s) => s.organization?.id === orgId);
	const counted = summary?.organization;
	const org = got.data?.organization ?? counted;
	if (org === undefined) notFound();
	const workspaceId = firstWorkspace.data?.workspaces[0]?.id;
	return (
		<Page>
			<PageHeader
				title={
					<>
						{org.name}
						<OrgStateBadge org={org} />
					</>
				}
				actions={
					<div className="flex flex-wrap items-center gap-2">
						<Button
							variant="outline"
							size="sm"
							nativeButton={false}
							render={
								<Link to={workspaceId === undefined ? orgTeamPath(org.id) : workspacePath(org.id, workspaceId)} />
							}
						>
							<ExternalLinkIcon />
							Open workspace
						</Button>
						{admin && <OrgSuspensionButton org={org} />}
					</div>
				}
			/>
			{org.suspendedAt !== undefined && (
				<p className="m-0 text-[13.5px] text-fg2">
					Suspended since <SystemTime ts={org.suspendedAt} />. Reason: {org.suspensionReason}
				</p>
			)}
			<Section title="Details">
				<dl className="m-0 grid grid-cols-[repeat(auto-fill,minmax(240px,1fr))] gap-x-6 gap-y-5 p-5">
					<Fact label="Owners">
						{summary === undefined ? (
							<Unknown />
						) : summary.owners.length === 0 ? (
							<span className="text-fg3">None</span>
						) : (
							summary.owners.map((o) => (
								<div key={o.id} className="truncate" title={o.email}>
									{userLabel(o)}
								</div>
							))
						)}
					</Fact>
					<Fact label="Created">
						<SystemDate ts={org.createdAt} />
					</Fact>
					<Fact label="Members">{countOr(counted?.memberCount)}</Fact>
					<Fact label="Workspaces">{countOr(counted?.workspaceCount)}</Fact>
					<Fact label="Resources">{countOr(summary?.resourceCount)}</Fact>
					<Fact label="Organization ID">
						<CopyId value={org.id} className="-ml-1.5">
							<span className="font-mono text-[12.5px]">{org.id}</span>
						</CopyId>
					</Fact>
				</dl>
			</Section>
			{elevate ? (
				<ElevationRequired />
			) : (
				<>
					<OrgWorkspaces key={org.id} orgId={org.id} />
					<OrgLimitsSection orgId={org.id} admin={admin} />
					<Members
						orgId={org.id}
						total={counted?.memberCount === undefined ? undefined : Number(counted.memberCount)}
					/>
				</>
			)}
		</Page>
	);
}
