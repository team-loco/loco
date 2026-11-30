import { useQuery } from "@connectrpc/connect-query";
import { Link, useNavigate } from "react-router";
import { useState } from "react";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { listRegions } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { EmptyState } from "@/components/design/EmptyState";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { Skeleton } from "@/components/design/Skeleton";
import { useImageCheck } from "@/hooks/useImageCheck";
import { scopeLevel, useMyScopes } from "@/hooks/useMyScopes";
import { useCronCreate } from "@/hooks/useCronCreate";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { defaultRegions } from "@/lib/drafts";
import { getErrorMessage } from "@/lib/error-handler";
import { cronSettingsErrors, type CronSettings } from "@/lib/cron-form";
import { envError, imageError, nameFromImage, type EnvRow } from "@/lib/new-resource";
import { resourcePath } from "@/lib/routes";
import { sizeOptions } from "@/lib/sizing";
import { derivedSlugError, nameError } from "@/lib/slug";
import { CronSettingsFields } from "./CronSettingsFields";
import { EnvSection } from "./NewService";

export function NewCron({
	orgId,
	workspaceId,
	env,
	loading,
	onClose,
}: {
	orgId: string;
	workspaceId: string;
	env: Environment | undefined;
	loading: boolean;
	onClose: () => void;
}) {
	const scopes = useMyScopes();
	const waiting = scopes.isLoading || loading;
	const notice = waiting
		? null
		: scopes.workspaceLevel(orgId, workspaceId) < scopeLevel(Scope.WRITE)
			? { title: "You can't create resources here", body: "Creating a resource needs write access to this workspace." }
			: env === undefined
				? { title: "No environments yet", body: "Create an environment before adding a resource." }
				: null;
	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			<DialogContent title="New cron job" titleClassName="text-[20px] font-normal tracking-[-0.02em]" size="form" top>
				{notice !== null ? (
					<>
						<DialogBody>
							<EmptyState title={notice.title}>{notice.body}</EmptyState>
						</DialogBody>
						<DialogFooter>
							<DialogClose render={<Button type="button" variant="outline" />}>Close</DialogClose>
						</DialogFooter>
					</>
				) : waiting || env === undefined ? (
					<DialogBody role="status" aria-label="Loading">
						<Skeleton className="h-14 w-full" />
						<Skeleton className="h-14 w-full" />
					</DialogBody>
				) : (
					<CronForm orgId={orgId} workspaceId={workspaceId} env={env} />
				)}
			</DialogContent>
		</Dialog>
	);
}

function CronForm({ orgId, workspaceId, env }: { orgId: string; workspaceId: string; env: Environment }) {
	const navigate = useNavigate();
	const configQuery = useQuery(getConfig, {});
	const regionsQuery = useQuery(listRegions, { environmentId: env.id });
	const taken = useTakenKeys(orgId, workspaceId);
	const create = useCronCreate(workspaceId, env);
	const [image, setImage] = useState("");
	const [editedName, setEditedName] = useState<string | null>(null);
	const [edits, setEdits] = useState<Partial<CronSettings>>({});
	const [vars, setVars] = useState<EnvRow[]>([]);
	const [varsOpen, setVarsOpen] = useState(false);
	const [tried, setTried] = useState(false);
	const imageCheck = useImageCheck(workspaceId, image);

	const config = configQuery.data;
	const defaults = config?.cronDefaults;
	const regions = regionsQuery.data?.regions;
	const loadError = configQuery.error ?? regionsQuery.error;
	if (loadError !== null) {
		return (
			<DialogBody>
				<EmptyState title="Couldn't load the form">{getErrorMessage(loadError, "Failed to load")}</EmptyState>
			</DialogBody>
		);
	}
	if (config === undefined || defaults === undefined || regions === undefined) {
		return (
			<DialogBody role="status" aria-label="Loading">
				<Skeleton className="h-14 w-full" />
				<Skeleton className="h-14 w-full" />
				<Skeleton className="h-14 w-full" />
			</DialogBody>
		);
	}

	const settings: CronSettings = {
		schedule: "",
		timeZone: "UTC",
		regions: defaultRegions(regions, config.defaultRegion),
		cpu: defaults.cpu,
		memory: defaults.memory,
		command: "",
		args: "",
		retries: defaults.retries.toString(),
		timeoutSeconds: defaults.timeoutSeconds.toString(),
		...edits,
	};
	const name = editedName ?? nameFromImage(image, new Set([...taken.names, ...taken.slugs]));
	const errors = cronSettingsErrors(settings, defaults);
	const imageProblem = imageError(image);
	const nameProblem = nameError(name, taken.names) ?? derivedSlugError(name, taken.slugs);
	const problems = [
		Object.keys(errors).length > 0,
		envError(vars) !== null,
		imageProblem !== null,
		nameProblem !== null,
	];
	const blocked = problems.some(Boolean);
	const shownImageError = tried || image.trim() !== "" ? (imageProblem ?? imageCheck.error) : null;

	return (
		<form
			noValidate
			className="contents"
			onSubmit={(e) => {
				e.preventDefault();
				setTried(true);
				if (blocked || imageCheck.error !== null) return;
				void create.create({ ...settings, name: name.trim(), image, vars }).then((resourceId) => {
					if (resourceId !== undefined) void navigate(resourcePath(orgId, workspaceId, resourceId, { env: env.slug }));
				});
			}}
		>
			<DialogBody className="gap-6">
				<div className="flex flex-col gap-3.5">
					<Field
						label="Container image"
						hint="A public image. Private registries aren't supported yet."
						error={shownImageError}
					>
						<Input
							autoFocus
							value={image}
							className="font-mono"
							placeholder="ghcr.io/acme/backup:1.4.2"
							autoComplete="off"
							spellCheck={false}
							aria-invalid={shownImageError !== null}
							onChange={(e) => {
								create.clearError();
								setImage(e.target.value);
							}}
						/>
					</Field>
					<Field label="Name" error={tried || editedName !== null ? nameProblem : null}>
						<Input
							value={name}
							autoComplete="off"
							aria-invalid={tried && nameProblem !== null}
							onChange={(e) => {
								setEditedName(e.target.value);
							}}
						/>
					</Field>
				</div>
				<CronSettingsFields
					value={settings}
					errors={tried ? errors : {}}
					regions={regions}
					envName={env.name}
					sizes={sizeOptions(config.sizeLimits)}
					onChange={(patch) => {
						create.clearError();
						setEdits((current) => ({ ...current, ...patch }));
					}}
				/>
				<EnvSection env={env} rows={vars} open={varsOpen} onOpenChange={setVarsOpen} onChange={setVars} />
				{create.error !== null && (
					<Notice tone="bad" title="Couldn't create the cron job">
						{create.error}
						{create.retainedResourceId !== undefined && (
							<>
								{" "}
								The cron job exists without a deployment.{" "}
								<Link
									to={resourcePath(orgId, workspaceId, create.retainedResourceId, { env: env.slug })}
									className="underline"
								>
									Open it
								</Link>
							</>
						)}
					</Notice>
				)}
			</DialogBody>
			<DialogFooter>
				<DialogClose render={<Button type="button" variant="outline" />}>Cancel</DialogClose>
				<Button type="submit" disabled={create.isPending || !taken.ready}>
					{create.isPending ? "Creating" : "Create cron job"}
				</Button>
			</DialogFooter>
		</form>
	);
}
