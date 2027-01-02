import { createConnectQueryKey, useMutation, useTransport } from "@connectrpc/connect-query";
import { type Environment } from "@gen/loco/environment/v1/environment_pb";
import {
	createEnvironment,
	listEnvironments,
	updateEnvironment,
} from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { Field } from "@/components/design/Field";
import { withCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { SearchSelect } from "@/components/design/SearchSelect";
import { Textarea } from "@/components/design/Textarea";
import { invalidateResourceSettings } from "@/hooks/workspace-resources";
import { standardEnvironments } from "@/lib/previews";
import { charCount, clampChars } from "@/lib/characters";
import { toastConnectError } from "@/lib/error-handler";
import { derivedSlugError, nameError } from "@/lib/slug";
import { toast } from "@/lib/toast";

const MAX_DESCRIPTION = 256;

/** The source value that starts a new environment empty. */
const EMPTY_SOURCE = "";

/** Creates an environment (`"new"`) or edits one; closed when `editing` is null. */
export function EnvironmentDialog({
	environments,
	workspaceId,
	workspaceName,
	editing,
	onClose,
}: {
	environments: Environment[];
	workspaceId: string;
	workspaceName: string;
	editing: Environment | "new" | null;
	onClose: () => void;
}) {
	const queryClient = useQueryClient();
	const envsKey = createConnectQueryKey({
		schema: listEnvironments,
		input: { workspaceId },
		cardinality: "finite",
	});

	return (
		<Dialog
			open={editing !== null}
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			{editing !== null && (
				<EnvironmentForm
					workspaceId={workspaceId}
					workspaceName={workspaceName}
					env={editing === "new" ? undefined : editing}
					environments={environments}
					onDone={() => {
						onClose();
						void queryClient.invalidateQueries({ queryKey: envsKey });
					}}
					onCancel={onClose}
				/>
			)}
		</Dialog>
	);
}

function EnvironmentForm({
	workspaceId,
	workspaceName,
	env,
	environments,
	onDone,
	onCancel,
}: {
	workspaceId: string;
	workspaceName: string;
	env: Environment | undefined;
	environments: Environment[];
	onDone: () => void;
	onCancel: () => void;
}) {
	const others = environments.filter((e) => e.id !== env?.id);
	const create = useMutation(createEnvironment);
	const update = useMutation(updateEnvironment);
	const [rawName, setRawName] = useState(env?.name ?? "");
	const [desc, setDesc] = useState(env?.description ?? "");
	const [source, setSource] = useState(EMPTY_SOURCE);
	const queryClient = useQueryClient();
	const transport = useTransport();
	const pending = create.isPending || update.isPending;

	const name = rawName.trim();
	const nameErr =
		rawName === ""
			? null
			: (nameError(rawName, new Set(others.map((e) => e.name))) ??
				(env === undefined ? derivedSlugError(rawName, new Set(others.map((e) => e.slug))) : null));
	const unchanged = env === undefined ? false : name === env.name && desc.trim() === (env.description ?? "");
	const ok = name !== "" && nameErr === null && !unchanged && !pending;

	const submit = () => {
		if (!ok) return;
		const description = desc.trim();
		if (env !== undefined) {
			update.mutate(
				{
					environmentId: env.id,
					...(name === env.name ? {} : { name }),
					...(description === (env.description ?? "") ? {} : { description }),
				},
				{
					onSuccess: () => {
						toast.success(withCode`Saved ${name}`);
						onDone();
					},
					onError: (err) => {
						toastConnectError(err, "Failed to save environment");
					},
				},
			);
			return;
		}
		create.mutate(
			{
				workspaceId,
				name,
				description: description === "" ? undefined : description,
				sourceEnvironmentId: source === EMPTY_SOURCE ? undefined : source,
			},
			{
				onSuccess: () => {
					toast.success(withCode`Created ${name}`);
					// The copy gave the workspace's services and jobs settings in the new environment.
					if (source !== EMPTY_SOURCE) void invalidateResourceSettings(queryClient, transport, workspaceId);
					onDone();
				},
				onError: (err) => {
					toastConnectError(err, "Failed to create environment");
				},
			},
		);
	};

	return (
		<DialogContent
			title={env === undefined ? withCode`New environment in ${workspaceName}` : withCode`Edit ${env.name}`}
			showCloseButton={false}
		>
			<form
				className="contents"
				onSubmit={(e) => {
					e.preventDefault();
					submit();
				}}
			>
				<DialogBody>
					<Field label="Name" error={nameErr}>
						<Input
							autoFocus
							autoComplete="off"
							value={rawName}
							aria-invalid={nameErr !== null}
							className="h-9 text-[13.5px]"
							onChange={(e) => {
								setRawName(e.target.value);
							}}
						/>
					</Field>
					<Field label="Description" hint={`${charCount(desc).toString()} / ${MAX_DESCRIPTION.toString()}`}>
						<Textarea
							rows={2}
							value={desc}
							className="text-[13.5px]"
							onChange={(e) => {
								setDesc(clampChars(e.target.value, MAX_DESCRIPTION));
							}}
						/>
					</Field>
					{env === undefined && environments.length > 0 && (
						<Field
							label="Copy services from"
							hint="Copies each service's and job's settings, including image, variables and command, and the secrets they read. Each volume they use is created empty, with the same size. Nothing deploys, and no domain is copied."
						>
							<SearchSelect
								options={[
									{ value: EMPTY_SOURCE, label: "Nothing, start empty" },
									...standardEnvironments(environments).map((e) => ({ value: e.id, label: e.name })),
								]}
								value={source}
								placeholder="Nothing, start empty"
								searchPlaceholder="Search environments"
								onChange={setSource}
							/>
						</Field>
					)}
				</DialogBody>
				<DialogFooter>
					<Button type="button" variant="outline" onClick={onCancel}>
						Cancel
					</Button>
					<Button type="submit" disabled={!ok}>
						{env === undefined ? (pending ? "Creating…" : "Create") : pending ? "Saving…" : "Save"}
					</Button>
				</DialogFooter>
			</form>
		</DialogContent>
	);
}
