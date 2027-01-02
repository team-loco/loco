import { useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { getResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { useState, type ReactNode } from "react";

import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { Dialog, DialogBody, DialogContent } from "@/components/design/Dialog";
import { PartialError } from "@/components/design/ErrorState";
import { FieldError } from "@/components/design/Field";
import { Notice } from "@/components/design/Notice";
import { Skeleton } from "@/components/design/Skeleton";
import { useHeldRead } from "@/hooks/useHeldError";
import { configuredVolume, mountedVolume } from "@/lib/volume";
import { MountForm } from "@/pages/volume/AttachResourceDialog";
import { useDetach } from "@/pages/volume/VolumeDanger";

import type { Drop } from "./useDock";

interface Shown {
	drop: Drop;
	env: Environment;
	onClose: () => void;
}

const done = async () => {};

/** The service or job with its run settings, which a list leaves out and a save sends back. */
function useWhole(id: string) {
	const query = useQuery(getResource, { key: { case: "resourceId", value: id } });
	return { resource: query.data?.resource, error: useHeldRead(query), refetch: query.refetch };
}

function Frame({
	title,
	busy,
	onClose,
	children,
}: {
	title: string;
	busy?: boolean;
	onClose: () => void;
	children: ReactNode;
}) {
	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open && busy !== true) onClose();
			}}
		>
			<DialogContent title={title} size="form">
				<DialogBody>{children}</DialogBody>
			</DialogContent>
		</Dialog>
	);
}

const loading = <Skeleton role="status" aria-label="Loading settings" className="h-20 w-full" />;

function Attach({ drop, env, onClose }: Shown) {
	const { volume } = drop;
	const whole = useWhole(drop.resource.id);
	const config = useQuery(getConfig, {});
	const configError = useHeldRead(config);
	const [fields, setFields] = useState({ path: "", user: "" });
	const [attaching, setAttaching] = useState(false);
	const defaults = config.data?.serviceDefaults;
	const { resource } = whole;
	const error = (resource === undefined ? whole.error : null) ?? (defaults === undefined ? configError : null);
	const body = () => {
		if (error !== null)
			return (
				<PartialError
					title="Couldn’t load its settings"
					error={error}
					onRetry={async () => await Promise.all([whole.refetch(), config.refetch()])}
				/>
			);
		if (resource === undefined || defaults === undefined) return loading;
		if (!attaching && mountedVolume(resource, env.id) !== undefined)
			return <Notice tone="lock">{resource.name} already has a volume. Detach it first.</Notice>;
		return (
			<MountForm
				resource={resource}
				env={env}
				volumeId={volume.id}
				region={configuredVolume(volume, env.id)?.region ?? ""}
				defaults={defaults}
				fields={fields}
				onFields={(next) => {
					setFields((current) => ({ ...current, ...next }));
				}}
				onPending={setAttaching}
				onDone={done}
				onClose={onClose}
			/>
		);
	};
	return (
		<Frame title={`Attach ${volume.name} to ${drop.resource.name}?`} busy={attaching} onClose={onClose}>
			{body()}
		</Frame>
	);
}

function ConfirmDetach({ resource, drop, env, onClose }: Shown & { resource: Resource }) {
	const { attach, description, detach } = useDetach(resource, env, done);
	return (
		<ConfirmDialog
			open
			title={`Detach ${drop.volume.name} from ${resource.name}?`}
			description={description}
			confirmLabel="Detach volume"
			pendingLabel="Detaching…"
			pending={attach.pending}
			onClose={onClose}
			onConfirm={() => {
				void detach().then((detached) => {
					if (detached) onClose();
				});
			}}
		>
			{attach.error !== null && <FieldError>{attach.error}</FieldError>}
		</ConfirmDialog>
	);
}

function Detach(shown: Shown) {
	const { resource, error, refetch } = useWhole(shown.drop.resource.id);
	if (resource !== undefined) return <ConfirmDetach {...shown} resource={resource} />;
	return (
		<Frame title={`Detach ${shown.drop.volume.name} from ${shown.drop.resource.name}?`} onClose={shown.onClose}>
			{error === null ? loading : <PartialError title="Couldn’t load its settings" error={error} onRetry={refetch} />}
		</Frame>
	);
}

/** The confirmation a drop waits for: both redeploy what runs. */
export function DockDialog(shown: Shown) {
	const Kind = shown.drop.kind === "attach" ? Attach : Detach;
	return <Kind {...shown} />;
}
