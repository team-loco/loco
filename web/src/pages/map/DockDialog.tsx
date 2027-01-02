import { useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { useState } from "react";

import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { Field, FieldError } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { InlineCode } from "@/components/design/InlineCode";
import { configuredRegions } from "@/lib/resource-regions";
import { DEPLOY_OUTAGE, mountPathError } from "@/lib/volume";
import { useAttachVolume } from "@/pages/volume/useAttachVolume";

import { attachChange } from "./dock";
import type { Drop } from "./useDock";

function Detach({ drop, environmentId, onClose }: { drop: Drop; environmentId: string; onClose: () => void }) {
	const { resource, volume } = drop;
	const detach = useAttachVolume(resource, environmentId);
	const stopped = configuredRegions(resource, environmentId).length === 0;
	return (
		<ConfirmDialog
			open
			title={`Detach ${volume.name} from ${resource.name}?`}
			description={
				<>
					{stopped || resource.type === ResourceType.JOB ? null : `${resource.name} redeploys without it. `}
					The files stay on <InlineCode>{volume.name}</InlineCode>.{stopped ? null : ` ${DEPLOY_OUTAGE}`}
				</>
			}
			confirmLabel="Detach volume"
			pendingLabel="Detaching…"
			pending={detach.pending}
			onClose={onClose}
			onConfirm={() => {
				void detach.save(null).then((saved) => {
					if (saved) onClose();
				});
			}}
		>
			{detach.error !== null && <FieldError>{detach.error}</FieldError>}
		</ConfirmDialog>
	);
}

function Attach({ drop, environmentId, onClose }: { drop: Drop; environmentId: string; onClose: () => void }) {
	const { resource, volume } = drop;
	const attach = useAttachVolume(resource, environmentId);
	const { data: config } = useQuery(getConfig, {});
	const [path, setPath] = useState("");
	const defaults = config?.serviceDefaults;
	const change = defaults && attachChange(resource, volume, environmentId, defaults);
	const problem = mountPathError(path);
	const refused = attach.refusedFolder?.path === path ? attach.refusedFolder.message : null;
	const job = resource.type === ResourceType.JOB;
	return (
		<ConfirmDialog
			open
			title={`Attach ${volume.name} to ${resource.name}?`}
			description={
				change === undefined ? null : job ? (
					`${resource.name} runs in ${change.region} only.`
				) : (
					<>
						{resource.name} runs as one replica in {change.region}, with no autoscaling.
						{change.leaves.length > 0 && ` It stops running in ${change.leaves.join(" and ")}.`}
						{change.stopped ? null : ` It redeploys now. ${DEPLOY_OUTAGE}`}
					</>
				)
			}
			confirmVariant="default"
			confirmLabel="Attach volume"
			pendingLabel="Attaching…"
			pending={attach.pending}
			confirmDisabled={change === undefined || problem !== null}
			onClose={onClose}
			onConfirm={() => {
				if (change === undefined) return;
				const attachment = { moveTo: change.moveTo, mount: { volumeId: volume.id, path } };
				void attach.save(attachment).then((saved) => {
					if (saved) onClose();
				});
			}}
		>
			<Field label="Folder" error={refused ?? (path === "" ? null : problem)}>
				<Input
					value={path}
					className="font-mono"
					placeholder="/data"
					autoComplete="off"
					spellCheck={false}
					disabled={attach.pending}
					onChange={(event) => {
						setPath(event.target.value);
					}}
				/>
			</Field>
			{attach.error !== null && <FieldError>{attach.error}</FieldError>}
		</ConfirmDialog>
	);
}

/** The confirmation a drop waits for: both redeploy what runs. */
export function DockDialog({
	drop,
	environmentId,
	onClose,
}: {
	drop: Drop;
	environmentId: string;
	onClose: () => void;
}) {
	const Shown = drop.kind === "attach" ? Attach : Detach;
	return <Shown drop={drop} environmentId={environmentId} onClose={onClose} />;
}
