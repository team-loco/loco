import { PlusIcon } from "lucide-react";
import { useState } from "react";
import type { Installation } from "@gen/loco/github/v1/github_pb";

import { retrying, useHeldError } from "@/hooks/useHeldError";
import { PartialError } from "@/components/design/ErrorState";
import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { Skeleton } from "@/components/design/Skeleton";
import { useConnectGitHub, useInstallations } from "@/hooks/useGitHubConnect";
import { getErrorMessage } from "@/lib/error-handler";
import { UNAVAILABLE_TEXT } from "@/lib/github-source";
import { formatDate, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { DisconnectGitHubDialog } from "./DisconnectGitHubDialog";
import { SettingsCard, SettingsSection } from "./parts";

/** The GitHub accounts connected to the organization, and the way to connect another. */
export function GitHubSection({ orgId, canWrite }: { orgId: string; canWrite: boolean }) {
	const timePref = useTimePreferences();
	const installations = useInstallations(orgId);
	const loadError = useHeldError(installations.error, retrying(installations));
	const connect = useConnectGitHub(orgId);
	const list = installations.data?.installations ?? [];
	const [leaving, setLeaving] = useState<Installation | null>(null);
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
				{loadError !== null ? (
					<PartialError
						title="Couldn’t load the connected accounts"
						detail={getErrorMessage(loadError)}
						error={loadError}
						onRetry={installations.refetch}
					/>
				) : installations.isPending ? (
					<Skeleton className="h-9 w-full" />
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
								className="flex items-center justify-between gap-3 border-b border-line py-2 text-[13px] first:pt-0 last:border-b-0 last:pb-0"
							>
								<span className="min-w-0 truncate font-mono">{installation.accountLogin}</span>
								<span className="flex shrink-0 items-center gap-3 text-fg3">
									Connected {formatDate(maybeTsMs(installation.createdAt), timePref)}
									{canWrite && (
										<Button
											variant="outline"
											size="sm"
											aria-label={`Disconnect ${installation.accountLogin}`}
											onClick={() => {
												setLeaving(installation);
											}}
										>
											Disconnect
										</Button>
									)}
								</span>
							</li>
						))}
					</ul>
				)}
			</SettingsCard>
			<DisconnectGitHubDialog
				orgId={orgId}
				installation={leaving}
				onClose={() => {
					setLeaving(null);
				}}
			/>
		</SettingsSection>
	);
}
