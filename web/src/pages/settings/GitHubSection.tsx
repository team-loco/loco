import { PlusIcon } from "lucide-react";

import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { Skeleton } from "@/components/design/Skeleton";
import { useConnectGitHub, useInstallations } from "@/hooks/useGitHubConnect";
import { getErrorMessage } from "@/lib/error-handler";
import { UNAVAILABLE_TEXT } from "@/lib/github-source";
import { formatDate, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { SettingsCard, SettingsSection } from "./parts";

/** The GitHub accounts connected to the organization, and the way to connect another. */
export function GitHubSection({ orgId, canWrite }: { orgId: string; canWrite: boolean }) {
	const timePref = useTimePreferences();
	const installations = useInstallations(orgId);
	const connect = useConnectGitHub(orgId);
	const list = installations.data?.installations ?? [];
	const unavailable = installations.data?.configured === false || connect.unavailable;
	return (
		<SettingsSection
			id="organization-github"
			title="GitHub"
			actions={
				canWrite &&
				!unavailable && (
					<Button variant="outline" size="sm" disabled={connect.isPending} onClick={connect.connect}>
						<PlusIcon />
						Connect
					</Button>
				)
			}
		>
			<SettingsCard className="flex flex-col gap-3 px-5 py-[18px]">
				{unavailable && <Notice>{UNAVAILABLE_TEXT}</Notice>}
				{connect.error !== null && !unavailable && (
					<Notice tone="bad">{getErrorMessage(connect.error, "Couldn't start the connection")}</Notice>
				)}
				{installations.isPending ? (
					<Skeleton className="h-9 w-full" />
				) : installations.error !== null ? (
					<Notice tone="bad">{getErrorMessage(installations.error, "Couldn't load the connected accounts")}</Notice>
				) : list.length === 0 ? (
					unavailable ? null : (
						<span className="text-[13px] text-fg3">
							No GitHub account is connected. Connect one to deploy services from its repositories.
						</span>
					)
				) : (
					<ul aria-label="Connected GitHub accounts" className="m-0 flex list-none flex-col p-0">
						{list.map((installation) => (
							<li
								key={installation.id.toString()}
								className="flex items-baseline justify-between gap-3 border-b border-line py-2 text-[13px] first:pt-0 last:border-b-0 last:pb-0"
							>
								<span className="min-w-0 truncate font-mono">{installation.accountLogin}</span>
								<span className="shrink-0 text-fg3">
									Connected {formatDate(maybeTsMs(installation.createdAt), timePref)}
								</span>
							</li>
						))}
					</ul>
				)}
			</SettingsCard>
		</SettingsSection>
	);
}
