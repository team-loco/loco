import { type Deployment, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { KeyRoundIcon } from "lucide-react";
import { CellText } from "./DataTable";
import { RegionChips } from "./PlacementChips";
import { DeploymentStatusBadge } from "./StatusBadge";
import { deploymentMessage } from "@/hooks/deployment-watch";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { formatRelative, formatStarted, readyMs } from "@/lib/time";

import { deploymentActor, deploymentMethod, deploymentRegions } from "@/lib/deployment-utils";
import { formatShortId } from "@/lib/utils";
import { depTag } from "@/pages/resource/model";
import { MemberAvatar } from "@/pages/team/MemberAvatar";

export function DeploymentActor({ deployment: d }: { deployment: Deployment }) {
	const actor = deploymentActor(d);
	const method = deploymentMethod(d);
	return (
		<span className="flex min-w-0 items-center gap-2.5">
			{d.requestedBy?.type === "api_token" ? (
				<span
					aria-hidden
					className="flex size-[22px] shrink-0 items-center justify-center rounded-md border border-line2 text-fg2"
				>
					<KeyRoundIcon className="size-3" />
				</span>
			) : (
				<MemberAvatar
					name={d.requestedBy?.name ?? ""}
					email=""
					avatarUrl={d.requestedBy?.avatarUrl ?? ""}
					className="size-[22px] shrink-0 text-[9.5px]"
				/>
			)}
			<span className="flex min-w-0 flex-col gap-px">
				<span className="truncate text-[13px] text-foreground" title={actor}>
					{actor}
				</span>
				{method !== "" && <span className="truncate font-mono text-[11px] text-fg3">{method}</span>}
			</span>
		</span>
	);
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
		<DeploymentStatusBadge
			phase={deployment.status}
			superseded={deployment.status === DeploymentStatus.SUPERSEDED}
			reason={deploymentMessage(deployment)}
		/>
	);
}

export function DeploymentRegionsCell({ deployment }: { deployment: Deployment }) {
	return <RegionChips regions={deploymentRegions(deployment)} />;
}

export function DeploymentMessageCell({ message }: { message: string }) {
	return <CellText text={message} className="text-fg2" />;
}
