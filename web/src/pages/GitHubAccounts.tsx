import {
	InstalledAccountStatus,
	type AuthorizeInstallationResponse,
	type InstalledAccount,
} from "@gen/loco/github/v1/github_pb";

import { Button } from "@/components/design/Button";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { Page, PageHeader } from "@/components/design/Page";

import { SettingsCard } from "./settings/parts";

/** The GitHub accounts the app is installed on, to pick the one the organization connects. */
export function GitHubAccounts({
	authorized,
	orgName,
	connecting,
	onConnect,
	onInstall,
	onCancel,
}: {
	authorized: AuthorizeInstallationResponse;
	orgName: string | undefined;
	connecting: boolean;
	onConnect: (account: InstalledAccount) => void;
	onInstall: () => void;
	onCancel: () => void;
}) {
	const { accounts, moreAccounts } = authorized;
	const needsOwner = accounts.some((account) => account.status === InstalledAccountStatus.NOT_ADMIN);
	const connected = accounts.some((account) => account.status === InstalledAccountStatus.CONNECTED);
	const roleUnknown = accounts.some((account) => account.status === InstalledAccountStatus.ROLE_UNKNOWN);
	const canConnect = accounts.some((account) => account.status === InstalledAccountStatus.AVAILABLE);
	return (
		<Page className="max-w-[720px]">
			<PageHeader
				title={
					<span>
						Connect a GitHub account to{" "}
						{orgName === undefined ? "your organization" : <InlineCode>{orgName}</InlineCode>}
					</span>
				}
			/>
			{needsOwner && !canConnect && (
				<Notice>
					Only an owner of a GitHub account can connect it. Ask an owner to connect it, or install the Loco app on an
					account you own.
				</Notice>
			)}
			{roleUnknown && (
				<Notice>
					GitHub refused to tell Loco your role in some organizations. Ask an owner of the organization to approve the
					permissions the Loco app requests and, if the organization limits access by IP address, to allow Loco&apos;s.
				</Notice>
			)}
			<SettingsCard className="px-5 py-[18px]">
				{accounts.length === 0 ? (
					<span className="text-[13px] text-fg3">
						The Loco app isn&apos;t installed on any GitHub account you can access. Install it on an account to deploy
						from its repositories.
					</span>
				) : (
					<ul aria-label="GitHub accounts" className="m-0 flex list-none flex-col p-0">
						{accounts.map((account) => (
							<li
								key={account.installationId.toString()}
								className="flex min-h-12 items-center justify-between gap-3 border-b border-line py-2 text-[13px] last:border-b-0"
							>
								<span className="min-w-0 truncate font-mono">{account.login}</span>
								<AccountAction account={account} connecting={connecting} onConnect={onConnect} />
							</li>
						))}
					</ul>
				)}
			</SettingsCard>
			{connected && (
				<span className="text-[13px] text-fg3">
					To change which repositories Loco can read on a connected account, open GitHub&apos;s install page with the
					button below and pick the account.
				</span>
			)}
			{moreAccounts && (
				<span className="text-[13px] text-fg3">
					You can access more accounts than Loco lists here. The list holds at most 100.
				</span>
			)}
			<div className="flex flex-wrap gap-2">
				<Button type="button" variant={canConnect ? "outline" : "default"} disabled={connecting} onClick={onInstall}>
					{accounts.length === 0 ? "Install on GitHub" : "Install on another account"}
				</Button>
				<Button type="button" variant="outline" disabled={connecting} onClick={onCancel}>
					Cancel
				</Button>
			</div>
		</Page>
	);
}

function AccountAction({
	account,
	connecting,
	onConnect,
}: {
	account: InstalledAccount;
	connecting: boolean;
	onConnect: (account: InstalledAccount) => void;
}) {
	if (account.status === InstalledAccountStatus.AVAILABLE) {
		return (
			<Button
				type="button"
				size="sm"
				aria-label={`Connect ${account.login}`}
				disabled={connecting}
				onClick={() => {
					onConnect(account);
				}}
			>
				Connect
			</Button>
		);
	}
	return <span className="shrink-0 text-fg3">{UNAVAILABLE_REASON[account.status]}</span>;
}

const UNAVAILABLE_REASON: Partial<Record<InstalledAccountStatus, string>> = {
	[InstalledAccountStatus.CONNECTED]: "Already connected",
	[InstalledAccountStatus.NOT_ADMIN]: "You aren't an owner",
	[InstalledAccountStatus.ROLE_UNKNOWN]: "Role not confirmed by GitHub",
};
