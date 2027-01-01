import { useQuery } from "@connectrpc/connect-query";
import { useState } from "react";
import { Link } from "react-router";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { getResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { PartialError } from "@/components/design/ErrorState";
import { FactsStrip } from "@/components/design/FactsStrip";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useHeldRead } from "@/hooks/useHeldError";
import { resourceConfiguration } from "@/lib/resource-regions";
import { environmentStatus, failureNotice } from "@/lib/resource-status";
import { resourcePath } from "@/lib/routes";
import { configuredVolume, DEPLOY_OUTAGE, mountedVolume, volumeState } from "@/lib/volume";
import { REFRESH_MS } from "@/pages/resource/model";

import { AttachVolumeForm } from "./AttachVolumeForm";
import { useAttachVolume } from "./useAttachVolume";
import { VolumeWarnings } from "./VolumeWarnings";

/**
 * The volume a service or job reads and writes in one environment. It saves on its own, apart from the
 * page's other settings.
 */
export function VolumeAttachment({
	resource,
	env,
	canWrite,
	disabled,
	discards,
	onAttached,
}: {
	resource: Resource;
	env: Environment;
	canWrite: boolean;
	/** The page is saving its other settings. */
	disabled: boolean;
	/** The page has unsaved edits that attaching drops. */
	discards: boolean;
	/** Drops the page's pending region and scaling edits, which an attached volume locks. */
	onAttached: () => void;
}) {
	const noun = resource.type === ResourceType.JOB ? "job" : "service";
	const { activeOrgId } = useOrgWorkspace();
	const attach = useAttachVolume(resource, env.id);
	const busy = disabled || attach.pending;
	const mount = mountedVolume(resource, env.id);
	const volumeQuery = useQuery(
		getResource,
		{ key: { case: "resourceId", value: mount?.volumeId ?? "" } },
		{ enabled: mount !== undefined, refetchInterval: REFRESH_MS },
	);
	const volumeError = useHeldRead(volumeQuery);
	const attached = mount === undefined ? undefined : volumeQuery.data?.resource;
	const region = attached === undefined ? "" : (configuredVolume(attached, env.id)?.region ?? "");
	const restoring = attached !== undefined && volumeState(attached, env.id)?.restoring === true;
	const failed = attached === undefined ? null : failureNotice(environmentStatus(attached, env.id));
	const [editing, setEditing] = useState(false);
	const [detaching, setDetaching] = useState(false);
	const managed = resource.partial !== undefined;
	const readOnly = managed || !canWrite;

	if (resourceConfiguration(resource, env.id) === undefined)
		return <p className="m-0 text-[13px] text-fg3">{`Deploy the ${noun} in ${env.name} to attach a volume.`}</p>;

	const volumeLink = () => {
		if (attached === undefined) return volumeError === null ? "Loading" : "Unavailable";
		if (activeOrgId === null) return attached.name;
		return (
			<Link
				to={resourcePath(activeOrgId, resource.workspaceId, attached.id, { env: env.slug })}
				className="underline underline-offset-2"
			>
				{attached.name}
			</Link>
		);
	};
	const detach = async () => {
		setDetaching(false);
		await attach.save(null);
	};

	return (
		<div className="flex flex-col gap-4">
			{mount !== undefined && !editing && (
				<>
					<FactsStrip
						facts={[
							{ label: "Volume", value: volumeLink() },
							{ label: "Folder", value: <span className="font-mono">{mount.path}</span> },
							{ label: "Runs as user", value: mount.user?.toString() ?? "The image's own" },
							...(region === "" ? [] : [{ label: "Region", value: <span className="font-mono">{region}</span> }]),
						]}
					/>
					{volumeError !== null && (
						<PartialError title="Couldn’t load the volume" error={volumeError} onRetry={volumeQuery.refetch} />
					)}
					{restoring && failed === null && (
						<Notice>{`The volume's files are being restored. The ${noun} starts once they are there.`}</Notice>
					)}
					{restoring && failed !== null && (
						<Notice tone="bad" detail={failed.detail === "" ? undefined : failed.detail}>
							{`Restoring the volume's files failed. The ${noun} can't start until they are there.`}
						</Notice>
					)}
					<p className="m-0 text-[13px] text-fg3">
						{resource.type === ResourceType.JOB
							? "Runs stay in the volume's region."
							: `The service runs as one replica in the volume's region. ${DEPLOY_OUTAGE}`}
					</p>
				</>
			)}
			{mount === undefined && !editing && <p className="m-0 text-[13px] text-fg3">No volume.</p>}
			<VolumeWarnings resource={resource} environmentId={env.id} />
			{!readOnly && !editing && (
				<div className="flex flex-wrap gap-2">
					<Button
						variant="outline"
						size="sm"
						disabled={busy}
						onClick={() => {
							setEditing(true);
						}}
					>
						{mount === undefined ? "Attach a volume" : "Change"}
					</Button>
					{mount !== undefined && (
						<Button
							variant="destructive-outline"
							size="sm"
							disabled={busy}
							onClick={() => {
								setDetaching(true);
							}}
						>
							Detach
						</Button>
					)}
				</div>
			)}
			{!readOnly && editing && (
				<AttachVolumeForm
					resource={resource}
					env={env}
					attach={attach}
					disabled={disabled}
					discards={discards}
					onAttached={onAttached}
					onDone={() => {
						setEditing(false);
					}}
				/>
			)}
			{managed && (
				<p className="m-0 text-[13px] text-fg3">
					<InlineCode>loco.yaml</InlineCode> manages this {noun}. Change its volume in the file.
				</p>
			)}
			{!editing && attach.error !== null && <Notice tone="bad">{attach.error}</Notice>}
			<ConfirmDialog
				open={detaching}
				title={
					<>
						Detach the volume from <InlineCode>{resource.name}</InlineCode>?
					</>
				}
				description={`The ${noun} no longer sees the volume's files, so a database would start empty. The volume keeps them.`}
				confirmLabel="Detach"
				confirmVariant="destructive"
				onConfirm={() => void detach()}
				onClose={() => {
					setDetaching(false);
				}}
			/>
		</div>
	);
}
