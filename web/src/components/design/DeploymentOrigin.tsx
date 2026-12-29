import { type Deployment, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import type { PrincipalSnapshot } from "@gen/loco/audit/v1/audit_pb";
import { ClockIcon, KeyRoundIcon } from "lucide-react";
import { CellText } from "./DataTable";
import { RegionChips } from "./PlacementChips";
import { DeploymentStatusBadge } from "./StatusBadge";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { formatRelative, formatStarted, readyMs } from "@/lib/time";

import { deploymentActor, deploymentMethod, deploymentRegions } from "@/lib/deployment-utils";
import { formatShortId } from "@/lib/utils";
import { depTag } from "@/pages/resource/model";
import { MemberAvatar } from "@/pages/team/MemberAvatar";

/** Who did it, with their avatar: an access token's key, a schedule's clock, or the person's picture. */
export function ActorCell({
	requestedBy,
	name,
	method = "",
	scheduled = false,
}: {
	requestedBy: PrincipalSnapshot | undefined;
	name: string;
	method?: string;
	scheduled?: boolean;
}) {
	const Icon = scheduled ? ClockIcon : requestedBy?.type === "api_token" ? KeyRoundIcon : undefined;
	return (
		<span className="flex min-w-0 items-center gap-2.5">
			{Icon !== undefined ? (
				<span
					aria-hidden
					className="flex size-[22px] shrink-0 items-center justify-center rounded-md border border-line2 text-fg2"
				>
					<Icon className="size-3" />
				</span>
			) : (
				<MemberAvatar
					name={requestedBy?.name ?? ""}
					email=""
					avatarUrl={requestedBy?.avatarUrl ?? ""}
					className="size-[22px] shrink-0 text-[9.5px]"
				/>
			)}
			<span className="flex min-w-0 flex-col gap-px">
				<span className="truncate text-[13px] text-foreground" title={name}>
					{name}
				</span>
				{method !== "" && <span className="truncate font-mono text-[11px] text-fg3">{method}</span>}
			</span>
		</span>
	);
}

export function DeploymentActor({ deployment: d }: { deployment: Deployment }) {
	return <ActorCell requestedBy={d.requestedBy} name={deploymentActor(d)} method={deploymentMethod(d)} />;
}

export function DeploymentId({ deployment: d }: { deployment: Deployment }) {
	return (
		<span className="flex min-w-0 flex-col gap-px">
			<span className="truncate font-mono text-[12.5px] text-foreground" title={d.id}>
				{formatShortId(d.id)}
			</span>
			<span className="truncate font-mono text-[11px] text-fg3">{depTag(d)}</span>
		</span>
	);
}

export const DEPLOYMENT_TIME_CELL = "font-mono text-[12px] whitespace-nowrap text-fg3";

export function DeploymentWhen({ deployment, nowMs }: { deployment: Deployment; nowMs: number }) {
	const timePref = useTimePreferences();
	const ready = readyMs(deployment);
	return (
		<span title={ready === undefined ? undefined : formatStarted(ready, timePref)}>
			{ready === undefined ? "—" : formatRelative(ready, nowMs, { past: true })}
		</span>
	);
}

export function DeploymentStatusCell({ deployment }: { deployment: Deployment }) {
	return (
		<DeploymentStatusBadge phase={deployment.status} superseded={deployment.status === DeploymentStatus.SUPERSEDED} />
	);
}

export function DeploymentRegionsCell({ deployment }: { deployment: Deployment }) {
	return <RegionChips regions={deploymentRegions(deployment)} />;
}

export function DeploymentMessageCell({ message }: { message: string }) {
	return <CellText text={message} className="text-fg2" />;
}
