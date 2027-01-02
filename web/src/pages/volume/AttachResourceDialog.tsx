import { useQuery as useTanstackQuery } from "@tanstack/react-query";
import { useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { getResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogClose, DialogContent } from "@/components/design/Dialog";
import { PartialError } from "@/components/design/ErrorState";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SearchSelect } from "@/components/design/SearchSelect";
import { Skeleton } from "@/components/design/Skeleton";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useHeldRead } from "@/hooks/useHeldError";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useWorkspaceResourcesOptions } from "@/hooks/workspace-resources";
import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";
import { toast } from "@/lib/toast";
import {
	DEPLOY_OUTAGE,
	fitsVolume,
	mountPathError,
	mountUserError,
	type ReplicaDefaults,
	USER_HINT,
	volumeState,
} from "@/lib/volume";

import { useAttachVolume } from "./useAttachVolume";

const REGION_LIST = new Intl.ListFormat("en-US");

/** The services and jobs that run in the volume's region and have no volume in the environment. */
function candidates(resources: readonly Resource[], environmentId: string, region: string): Resource[] {
	const holders = new Set(
		resources.flatMap((other) => {
			const user = volumeState(other, environmentId)?.usedBy;
			return user === undefined || user.detached ? [] : [user.resourceId];
		}),
	);
	return resources.filter((other) => {
		const runs = other.type === ResourceType.SERVICE || other.type === ResourceType.JOB;
		return runs && !holders.has(other.id) && configuredRegions(other, environmentId).includes(region);
	});
}

interface MountFields {
	path: string;
	user: string;
}

/** What attaching does to the picked service or job, and the button that does it. */
function MountForm({
	resource,
	env,
	volumeId,
	region,
	defaults,
	fields,
	onFields,
	onDone,
	onClose,
}: {
	resource: Resource;
	env: Environment;
	volumeId: string;
	region: string;
	defaults: ReplicaDefaults;
	fields: MountFields;
	onFields: (next: Partial<MountFields>) => void;
	onDone: () => Promise<void>;
	onClose: () => void;
}) {
	const attach = useAttachVolume(resource, env.id);
	const [tried, setTried] = useState(false);
	const job = resource.type === ResourceType.JOB;
	const noun = job ? "job" : "service";
	const moves = !fitsVolume(resourceConfiguration(resource, env.id)?.spec, region, defaults);
	const leaves = configuredRegions(resource, env.id).filter((other) => other !== region);
	const pathProblem = mountPathError(fields.path);
	const userProblem = mountUserError(fields.user);
	const refused = attach.refusedFolder?.path === fields.path ? attach.refusedFolder.message : null;
	const shownPath = tried || fields.path !== "" ? pathProblem : null;

	const submit = async () => {
		setTried(true);
		if (pathProblem !== null || userProblem !== null || attach.pending) return;
		const mount = { volumeId, path: fields.path, ...(fields.user === "" ? {} : { user: BigInt(fields.user) }) };
		if (!(await attach.save({ moveTo: moves ? region : undefined, mount }))) return;
		toast.success(`Attached to ${resource.name}`);
		await onDone();
		onClose();
	};

	return (
		<form
			noValidate
			className="contents"
			onSubmit={(e) => {
				e.preventDefault();
				void submit();
			}}
		>
			<Field label="Folder" hint={`Where the ${noun} sees the volume's files.`} error={refused ?? shownPath}>
				<Input
					value={fields.path}
					className="font-mono"
					placeholder="/data"
					autoComplete="off"
					spellCheck={false}
					onChange={(e) => {
						onFields({ path: e.target.value });
					}}
				/>
			</Field>
			<Field label="Runs as user" hint={USER_HINT} error={userProblem}>
				<Input
					value={fields.user}
					className="font-mono"
					inputMode="numeric"
					placeholder="The image's own"
					autoComplete="off"
					onChange={(e) => {
						onFields({ user: e.target.value });
					}}
				/>
			</Field>
			<p className="m-0 text-[13px] text-fg2">
				{job
					? "A job with a volume runs in the volume's region only."
					: `${resource.name} redeploys with the volume, as one replica in ${region}, with no autoscaling. ${DEPLOY_OUTAGE}`}
				{moves && leaves.length > 0 ? ` It stops running in ${REGION_LIST.format(leaves)}.` : ""}
			</p>
			{attach.error !== null && <Notice tone="bad">{attach.error}</Notice>}
			<div className="-mx-5 -mb-[18px] flex justify-end gap-2 border-t border-line px-5 py-3.5">
				<DialogClose render={<Button type="button" variant="outline" disabled={attach.pending} />}>Cancel</DialogClose>
				<Button type="submit" disabled={attach.pending}>
					{attach.pending ? "Attaching…" : "Attach"}
				</Button>
			</div>
		</form>
	);
}

/** Attaches a volume nothing uses to a service or job in its region. */
export function AttachResourceDialog({
	volume,
	env,
	region,
	onDone,
	onClose,
}: {
	volume: Resource;
	env: Environment;
	region: string;
	onDone: () => Promise<void>;
	onClose: () => void;
}) {
	const { activeOrgId } = useOrgWorkspace();
	const { holds } = useMyScopes();
	const [pickedId, setPickedId] = useState("");
	const [fields, setFields] = useState<MountFields>({ path: "", user: "" });
	const list = useTanstackQuery(useWorkspaceResourcesOptions(volume.workspaceId));
	const listError = useHeldRead(list);
	const config = useQuery(getConfig, {});
	const configError = useHeldRead(config);
	// The list leaves out run settings, which the attach sends back, so the picked one is read whole.
	const picked = useQuery(getResource, { key: { case: "resourceId", value: pickedId } }, { enabled: pickedId !== "" });
	const pickedError = useHeldRead(picked);
	const defaults = config.data?.serviceDefaults;
	const resources = list.data?.resources;
	const options = resources === undefined ? [] : candidates(resources, env.id, region);
	const chosen = options.find((other) => other.id === pickedId);

	/** Why the caller can't change a service or job here. */
	const blocked = (other: Resource) => {
		if (other.partial !== undefined) return `loco.yaml manages ${other.name}. Attach the volume in the file.`;
		const writes = activeOrgId !== null && holds(activeOrgId, other.workspaceId, Scope.WRITE, other.id);
		return writes ? undefined : `You need Write on ${other.name} to attach a volume.`;
	};
	const chosenBlocked = chosen === undefined ? undefined : blocked(chosen);

	const body = () => {
		const error = (resources === undefined ? listError : null) ?? (defaults === undefined ? configError : null);
		if (error !== null)
			return (
				<PartialError
					title="Couldn’t load the services and jobs"
					error={error}
					onRetry={async () => await Promise.all([list.refetch(), config.refetch()])}
				/>
			);
		if (resources === undefined || defaults === undefined)
			return <Skeleton role="status" aria-label="Loading services and jobs" className="h-20 w-full" />;
		if (options.length === 0)
			return (
				<p className="m-0 text-[13.5px] text-fg2">
					No service or job in <span className="font-mono">{region}</span> is free to take a volume.
				</p>
			);
		return (
			<>
				<Field label="Resource">
					<SearchSelect
						options={options.map((other) => ({ value: other.id, label: other.name }))}
						value={pickedId}
						placeholder="Pick a service or job"
						searchPlaceholder="Find a service or job"
						onChange={setPickedId}
					/>
				</Field>
				{chosenBlocked !== undefined && <Notice tone="lock">{chosenBlocked}</Notice>}
				{pickedError !== null && (
					<PartialError title="Couldn’t load its settings" error={pickedError} onRetry={picked.refetch} />
				)}
				{chosen !== undefined && chosenBlocked === undefined && picked.data?.resource !== undefined && (
					<MountForm
						key={chosen.id}
						resource={picked.data.resource}
						env={env}
						volumeId={volume.id}
						region={region}
						defaults={defaults}
						fields={fields}
						onFields={(next) => {
							setFields((current) => ({ ...current, ...next }));
						}}
						onDone={onDone}
						onClose={onClose}
					/>
				)}
			</>
		);
	};

	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			<DialogContent title="Attach to a resource" size="form">
				<DialogBody>{body()}</DialogBody>
			</DialogContent>
		</Dialog>
	);
}
