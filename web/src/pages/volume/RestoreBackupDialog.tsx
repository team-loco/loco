import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { RegionInfo, Resource } from "@gen/loco/resource/v1/resource_pb";
import type { VolumeSpec } from "@gen/loco/deployment/v1/volume_pb";
import { useState } from "react";
import { useNavigate } from "react-router";

import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useDrafts } from "@/hooks/useDrafts";
import { useStorageCreate } from "@/hooks/useStorageCreate";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { resourcePath } from "@/lib/routes";
import { derivedSlugError, nameError } from "@/lib/slug";
import { restoreSizeError } from "@/lib/volume";

import { VolumeSizeInput } from "./VolumeFields";

const MAX_NAME_LENGTH = 63;

/** Creates a new volume, in the source's region, with the files of one of its backups. */
export function RestoreBackupDialog({
	source,
	env,
	spec,
	region,
	backupId,
	madeAt,
	onClose,
}: {
	source: Resource;
	env: Environment;
	spec: VolumeSpec;
	region: RegionInfo | undefined;
	backupId: string;
	/** When the backup was made, as the list shows it. */
	madeAt: string;
	onClose: () => void;
}) {
	const { activeOrgId } = useOrgWorkspace();
	const navigate = useNavigate();
	const { drafts } = useDrafts(activeOrgId ?? "", source.workspaceId, env.id);
	const [name, setName] = useState("");
	const [size, setSize] = useState(spec.sizeGib.toString());
	const taken = useTakenKeys(source.workspaceId, [name], drafts);
	const { create, isPending, error, clearError } = useStorageCreate(source.workspaceId, env);
	const nameProblem = nameError(name, taken.names) ?? derivedSlugError(name, taken.slugs) ?? taken.problem;
	const sizeProblem = restoreSizeError(size, spec.sizeGib);
	const nameFree = taken.ready && nameProblem === null;
	const filled = nameFree && sizeProblem === null;
	const ready = filled && !isPending;

	const submit = async () => {
		const id = await create({
			name,
			description: "",
			spec: {
				case: "volume",
				value: { region: spec.region, sizeGib: Number(size), restoreFrom: { volumeId: source.id, backupId } },
			},
		});
		if (id === undefined || activeOrgId === null) return;
		onClose();
		void navigate(resourcePath(activeOrgId, source.workspaceId, id, { env: env.slug }));
	};

	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open && !isPending) onClose();
			}}
		>
			<DialogContent title="Fork a volume from a backup" size="form">
				<form
					noValidate
					className="contents"
					onSubmit={(e) => {
						e.preventDefault();
						if (ready) void submit();
					}}
				>
					<DialogBody>
						<p className="m-0 text-[13.5px] text-fg2">
							{`This makes a new volume with the files of the backup from ${madeAt}. `}
							<InlineCode>{source.name}</InlineCode> stays as it is. A service uses the new volume after you attach it.
						</p>
						<Field label="Name" error={name === "" ? null : nameProblem}>
							<Input
								autoFocus
								value={name}
								className="h-9"
								placeholder={`${source.slug}-restored`}
								maxLength={MAX_NAME_LENGTH}
								autoComplete="off"
								aria-invalid={name !== "" && nameProblem !== null}
								onChange={(e) => {
									clearError();
									setName(e.target.value);
								}}
							/>
						</Field>
						<VolumeSizeInput
							value={size}
							error={sizeProblem}
							region={region}
							onChange={(next) => {
								clearError();
								setSize(next);
							}}
						/>
						<p className="m-0 text-[13px] text-fg3">
							Region <span className="font-mono text-foreground">{spec.region}</span>, the same as the volume this
							backup came from.
						</p>
						{error !== null && <Notice tone="bad">{error}</Notice>}
					</DialogBody>
					<DialogFooter>
						<DialogClose render={<Button type="button" variant="outline" disabled={isPending} />}>Cancel</DialogClose>
						<Button type="submit" disabled={!ready}>
							{isPending ? "Creating…" : "Create volume"}
						</Button>
					</DialogFooter>
				</form>
			</DialogContent>
		</Dialog>
	);
}
