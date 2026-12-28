import { useQuery as useRpcQuery } from "@connectrpc/connect-query";
import { ClipboardPasteIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useState } from "react";
import { cn } from "@/lib/utils";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { listSecrets } from "@gen/loco/secret/v1/secret-SecretService_connectquery";
import { listResourceOutputs } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { VariableReferenceInput } from "@/components/VariableReferenceInput";
import { referenceGroups } from "@/pages/resource/variables";
import { secretsPath, withEnv } from "@/lib/routes";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { CollapsibleRow } from "@/components/design/CollapsibleRow";
import { Collapsible, CollapsibleTrigger, CollapsibleContent } from "@/components/design/Collapsible";
import { Button } from "@/components/design/Button";
import { CommandFields } from "@/components/design/CommandFields";
import { Textarea } from "@/components/design/Textarea";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import type { SourceErrors, SourceForm } from "@/lib/github-source";
import { SourceFields } from "@/pages/resource/SourceFields";
import { useMyScopes } from "@/hooks/useMyScopes";
import { DotEnvNotes } from "@/components/DotEnvNotes";
import { dotEnvNotes, parseDotEnv } from "@/lib/dotenv";
import { envRowErrors, mergeEnv, type ApiField, type EnvRow } from "@/lib/new-resource";
import { startSummary, type CommandValue, type RailpackStart } from "@/lib/start-command";

function sourceSummary({ repository, branch }: SourceForm): string {
	if (repository === "") return "Choose a repository";
	return branch === "" ? repository : `${repository} on ${branch}`;
}

/** What a service or job draft deploys: the repository it builds from, or its container image. */
export function DraftSourceSection({
	orgId,
	workspaceId,
	source,
	errors,
	sourceDisabled,
	open,
	image,
	imageError,
	checkingImage,
	onOpenChange,
	onSource,
	onImage,
}: {
	orgId: string;
	workspaceId: string;
	/** Undefined for a draft that runs a container image. */
	source: SourceForm | undefined;
	errors: SourceErrors | undefined;
	sourceDisabled: boolean;
	open: boolean;
	image: string;
	imageError: string | null;
	checkingImage: boolean;
	onOpenChange: (open: boolean) => void;
	onSource: (source: SourceForm) => void;
	onImage: (image: string) => void;
}) {
	if (source !== undefined) {
		return (
			<CollapsibleRow title="Repository" summary={sourceSummary(source)} open={open} onOpenChange={onOpenChange}>
				<SourceFields
					orgId={orgId}
					workspaceId={workspaceId}
					value={source}
					errors={errors}
					disabled={sourceDisabled}
					onChange={(patch) => {
						onSource({ ...source, ...patch });
					}}
				/>
			</CollapsibleRow>
		);
	}
	return (
		<div>
			<Field
				label="Container image"
				error={imageError}
				aside={
					checkingImage ? (
						<span role="status" className="text-[12.5px] text-fg3">
							Checking the image…
						</span>
					) : undefined
				}
			>
				<Input
					autoFocus
					value={image}
					className="font-mono"
					autoComplete="off"
					spellCheck={false}
					aria-invalid={imageError !== null}
					onChange={(e) => {
						onImage(e.target.value);
					}}
				/>
			</Field>
		</div>
	);
}

/** The variables of a new or existing resource, with paste and add; heading and description are the caller's. */
export function EnvEditor({
	env,
	rows,
	onChange,
}: {
	env: Environment;
	rows: EnvRow[];
	onChange: (rows: EnvRow[]) => void;
}) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const scopes = useMyScopes();
	const canReadWorkspace = scopes.holds(activeOrgId ?? "", activeWorkspaceId ?? "", Scope.READ);
	const enabled = env.id !== "" && canReadWorkspace;
	const secrets = useRpcQuery(listSecrets, { environmentId: env.id }, { enabled });
	const outputs = useRpcQuery(listResourceOutputs, { environmentId: env.id }, { enabled });
	const references = {
		environment: env.name,
		manageHref: withEnv(secretsPath(activeOrgId ?? "", activeWorkspaceId ?? ""), env.slug),
		groups: referenceGroups(
			env.name,
			(secrets.data?.secrets ?? []).map(({ name }) => name),
			outputs.data?.resources ?? [],
		),
	};
	const rowErrors = envRowErrors(rows);
	const [pasteOpen, setPasteOpen] = useState(false);
	const [pasteText, setPasteText] = useState("");
	const [focusId, setFocusId] = useState<string | null>(null);
	const parsed = parseDotEnv(pasteText);
	const pasted = parsed.pairs;
	const newId = () => crypto.randomUUID();
	const update = (id: string, patch: Partial<EnvRow>) => {
		onChange(rows.map((r) => (r.id === id ? { ...r, ...patch } : r)));
	};
	return (
		<div className="flex flex-col gap-3">
			<Collapsible open={pasteOpen} onOpenChange={setPasteOpen} className="flex flex-col gap-3">
				<span className="flex gap-1.5">
					<CollapsibleTrigger render={<Button variant="outline" size="sm" />}>
						<ClipboardPasteIcon />
						Paste .env
					</CollapsibleTrigger>
					<Button
						type="button"
						variant="outline"
						size="sm"
						onClick={() => {
							const id = newId();
							setFocusId(id);
							onChange([...rows, { id, key: "", value: "" }]);
						}}
					>
						<PlusIcon />
						Add
					</Button>
				</span>
				<CollapsibleContent className="flex flex-col gap-2">
					<Textarea
						autoFocus
						rows={5}
						value={pasteText}
						aria-label="Paste .env"
						className="font-mono focus-visible:ring-inset"
						placeholder="KEY=value"
						spellCheck={false}
						onChange={(e) => {
							setPasteText(e.target.value);
						}}
					/>
					<DotEnvNotes notes={dotEnvNotes(parsed, new Set(rows.map((r) => r.key.trim())))} />
					<div className="flex justify-end">
						<Button
							type="button"
							size="sm"
							disabled={pasted.length === 0}
							onClick={() => {
								onChange(mergeEnv(rows, pasted, newId));
								setPasteText("");
								setPasteOpen(false);
							}}
						>
							{pasted.length === 0 ? "Add" : `Add ${pasted.length.toString()}`}
						</Button>
					</div>
				</CollapsibleContent>
			</Collapsible>
			{rows.length === 0 ? (
				<span className="text-[12.5px] text-fg3">None yet.</span>
			) : (
				<ul aria-label="Variables" className="m-0 list-none overflow-hidden rounded-[10px] border border-line p-0">
					{rows.map((r) => {
						const label = r.key.trim() === "" ? "variable" : r.key.trim();
						const rowError = rowErrors.get(r.id);
						return (
							<li
								key={r.id}
								data-invalid={rowError !== undefined || undefined}
								className={cn(
									"grid grid-cols-[minmax(0,1fr)_minmax(0,1.2fr)] items-center border-b border-line last:border-b-0 sm:grid-cols-[minmax(0,1fr)_minmax(0,1.2fr)_auto]",
									rowError !== undefined && "bg-bad-bg",
								)}
							>
								<span className="min-w-0 border-r border-line">
									<VariableReferenceInput
										references={references}
										onReference={(key, value) => {
											update(r.id, { key, value: r.value || value });
										}}
										autoFocus={r.id === focusId}
										value={r.key}
										placeholder="KEY"
										aria-label="Variable name"
										autoComplete="off"
										spellCheck={false}
										className={ENV_CELL}
										onValue={(key) => {
											update(r.id, { key });
										}}
									/>
								</span>
								<VariableReferenceInput
									references={references}
									value={r.value}
									placeholder="value or ${{ secrets.NAME }}"
									aria-label={`Value of ${label}`}
									autoComplete="off"
									spellCheck={false}
									className={ENV_CELL}
									onValue={(value) => {
										update(r.id, { value });
									}}
								/>
								<Button
									type="button"
									variant="ghost"
									size="icon-sm"
									className="mr-1.5"
									aria-label={`Remove ${label}`}
									onClick={() => {
										onChange(rows.filter((x) => x.id !== r.id));
									}}
								>
									<Trash2Icon />
								</Button>
								{rowError !== undefined && (
									<span className="col-span-full border-t border-line px-3 py-1.5 text-[12.5px] text-bad-fg">
										{rowError}
									</span>
								)}
							</li>
						);
					})}
				</ul>
			)}
		</div>
	);
}

export function EnvSection({
	env,
	rows,
	open,
	onOpenChange,
	onChange,
}: {
	env: Environment;
	rows: EnvRow[];
	open: boolean;
	onOpenChange: (open: boolean) => void;
	onChange: (rows: EnvRow[]) => void;
}) {
	return (
		<CollapsibleRow title="Variables" summary={variablesSummary(rows.length)} open={open} onOpenChange={onOpenChange}>
			<EnvEditor env={env} rows={rows} onChange={onChange} />
		</CollapsibleRow>
	);
}

function variablesSummary(count: number): string {
	if (count === 0) return "None";
	return `${count.toString()} ${count === 1 ? "variable" : "variables"}`;
}

const ENV_CELL =
	"h-9.5 min-w-0 flex-1 rounded-none border-0 bg-transparent font-mono focus-visible:bg-panel focus-visible:ring-0 dark:bg-transparent dark:focus-visible:bg-panel";

export function CommandSection({
	value,
	railpack,
	job = false,
	open,
	apiError,
	formError,
	onOpenChange,
	onChange,
}: {
	value: CommandValue;
	/** The repository names no Dockerfile, so Railpack builds it unless its folder has one. */
	railpack: boolean;
	/** Set for a job, whose container is meant to exit. */
	job?: boolean;
	open: boolean;
	apiError: (field: ApiField) => string | null;
	formError: string | null;
	onOpenChange: (open: boolean) => void;
	onChange: (patch: Partial<CommandValue>) => void;
}) {
	const start: RailpackStart | undefined = railpack ? { state: "undecided", ended: false } : undefined;
	return (
		<CollapsibleRow
			title="Start command"
			summary={startSummary(value, start, "Image default")}
			open={open}
			onOpenChange={onOpenChange}
		>
			<CommandFields
				value={value}
				railpack={start}
				job={job}
				errors={{ command: formError ?? apiError("command"), args: apiError("args") }}
				onChange={onChange}
			/>
		</CollapsibleRow>
	);
}
