import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import type { Ref } from "react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { RetentionRing } from "@/components/design/RetentionRing";
import { VolumeTank } from "@/components/design/VolumeTank";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { resourcePath } from "@/lib/routes";
import { maybeTsMs } from "@/lib/time";
import { cn } from "@/lib/utils";
import { volumeState } from "@/lib/volume";
import { useRetentionLeft } from "@/lib/volume-retention";
import { useVolumeDeletion } from "@/pages/volume/useVolumeDeletion";

import type { Verdict, Writes } from "./dock";
import type { useDragPan } from "./useDragPan";

const CHIP = "flex items-center gap-2 rounded-control border border-line bg-raise px-2.5 py-1.5";
const CLOCK_TICK_MS = 60_000;

/** A deleted volume: dashed, with the time left and Restore. */
function Ghost({
	volume,
	env,
	deleteAfterMs,
	canWrite,
}: {
	volume: Resource;
	env: Environment;
	deleteAfterMs: number;
	canWrite: boolean;
}) {
	const left = useRetentionLeft(deleteAfterMs, useNow(CLOCK_TICK_MS).getTime());
	const deletion = useVolumeDeletion(volume, env);
	return (
		<li className={cn(CHIP, "border-dashed border-line2 bg-transparent")}>
			<RetentionRing remaining={left?.remaining} strokeWidth={7} className="size-6">
				<VolumeTank deleting strokeWidth={2.4} className="w-2.5 text-fg3" />
			</RetentionRing>
			<span className="font-mono text-[11.5px] text-fg3">{volume.name}</span>
			<span className="text-[11.5px] text-fg3">{left?.text}</span>
			<Button
				variant="outline"
				size="sm"
				disabled={!canWrite || deletion.restorePending}
				title={canWrite ? undefined : NEEDS_WRITE}
				onClick={() => {
					void deletion.confirmRestore();
				}}
			>
				Restore
			</Button>
		</li>
	);
}

/** The volumes nothing has attached, along the bottom of the map; a held volume dropped here detaches. */
export function VolumeShelf({
	volumes,
	env,
	orgId,
	workspaceId,
	writes,
	holding,
	detach,
	onPickUp,
	onDetach,
	drag,
	ref,
}: {
	volumes: readonly Resource[];
	env: Environment;
	orgId: string;
	workspaceId: string;
	writes: Writes;
	/** The ID of the volume picked up. */
	holding: string | undefined;
	/** For a held volume that is docked: whether a drop here detaches it. */
	detach: Verdict | undefined;
	onPickUp: (volumeId: string) => void;
	onDetach: () => void;
	drag: ReturnType<typeof useDragPan>;
	ref: Ref<HTMLDivElement>;
}) {
	const shown = volumes.length > 0 || detach !== undefined;
	return (
		<div
			ref={ref}
			role="group"
			aria-label="Not attached"
			data-shelf
			className={cn(
				"flex max-h-40 flex-wrap items-center gap-2.5 overflow-y-auto rounded-card border border-dashed border-line2 px-3 py-2.5 select-none",
				detach?.allowed === true && "border-brand",
				!shown && "hidden",
			)}
			{...drag}
		>
			<span className="text-[12px] text-fg3">Not attached</span>
			<ul className="contents">
				{volumes.map((volume) => {
					const deleteAfterMs = maybeTsMs(volumeState(volume, env.id)?.deleteAfter);
					if (deleteAfterMs !== undefined)
						return (
							<Ghost
								key={volume.id}
								volume={volume}
								env={env}
								deleteAfterMs={deleteAfterMs}
								canWrite={writes(volume.id)}
							/>
						);
					const face = (
						<>
							<VolumeTank className="w-2.5 text-brand" strokeWidth={2} />
							<span className="font-mono text-[11.5px]">{volume.name}</span>
						</>
					);
					return (
						<li key={volume.id}>
							{writes(volume.id) ? (
								<button
									type="button"
									data-volume={volume.id}
									aria-label={`Move volume ${volume.name}`}
									aria-pressed={holding === volume.id}
									className={cn(
										CHIP,
										"cursor-grab outline-none focus-visible:ring-2 focus-visible:ring-ring",
										holding === volume.id && "border-brand",
									)}
									onClick={() => {
										onPickUp(volume.id);
									}}
								>
									{face}
								</button>
							) : (
								<Link to={resourcePath(orgId, workspaceId, volume.id, { env: env.slug })} className={CHIP}>
									{face}
								</Link>
							)}
						</li>
					);
				})}
			</ul>
			{detach?.allowed === true && (
				<Button variant="outline" size="sm" className="ml-auto" onClick={onDetach}>
					{detach.label}
				</Button>
			)}
			{detach?.allowed === false && <span className="ml-auto text-[12px] text-fg3">{detach.label}</span>}
		</div>
	);
}
