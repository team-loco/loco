import { useQuery } from "@connectrpc/connect-query";
import { CheckIcon, ChevronDownIcon, CopyIcon, PlusIcon, Trash2Icon, Undo2Icon, UploadIcon } from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { listResourceOutputs } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { GetResourceEnvResponse, ResourceOutput } from "@gen/loco/resource/v1/resource_pb";
import type { ConnectError } from "@connectrpc/connect";
import type { UseQueryResult } from "@tanstack/react-query";
import { listSecrets } from "@gen/loco/secret/v1/secret-SecretService_connectquery";

import { VariableReferenceInput, type ReferenceOptions } from "@/components/VariableReferenceInput";
import { retrying, useHeldError } from "@/hooks/useHeldError";
import { PartialError } from "@/components/design/ErrorState";
import { Badge } from "@/components/design/Badge";
import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuGroup,
	DropdownMenuItem,
	DropdownMenuLabel,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { InlineCode, InlineCodeList } from "@/components/design/InlineCode";
import { Skeleton } from "@/components/design/Skeleton";
import { Textarea } from "@/components/design/Textarea";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useCopy } from "@/hooks/useCopy";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { DotEnvNotes } from "@/components/DotEnvNotes";
import { dotEnvNotes, parseDotEnv } from "@/lib/dotenv";
import { resourcePath, secretsPath, withEnv } from "@/lib/routes";
import { cn } from "@/lib/utils";

import { addedProblems, plainEnv, type AddedVariable, type SettingsDraft } from "./settings-draft";
import { SectionBody } from "./SettingsSections";
import {
	HIDDEN,
	referenceGroups,
	referenceKey,
	referenceOf,
	resolveReferences,
	stagedVariable,
	type AddVariableState,
	type ReferenceContext,
	type Resolution,
	type Unknown,
} from "./variables";
import { getErrorMessage } from "@/lib/error-handler";

const ROW =
	"grid grid-cols-[minmax(0,1fr)_auto] items-start gap-2 border-b border-line py-2 pr-2.5 pl-3.5 last:border-b-0 md:grid-cols-[minmax(150px,0.7fr)_minmax(0,1.5fr)_72px]";
const BOX = "overflow-hidden rounded-[10px] border border-line bg-background";
const CELL = "h-8 font-mono text-[12.5px]";
const RESOLUTION_TONE: Record<Resolution["tone"], string> = {
	ok: "text-fg3",
	secret: "text-fg2",
	unknown: "text-fg3",
	bad: "text-warn",
};

function withoutKey<T>(values: Record<string, T>, key: string): Record<string, T> {
	return Object.fromEntries(Object.entries(values).filter(([k]) => k !== key));
}

let nextId = 0;
function newId(): string {
	nextId += 1;
	return `added-${nextId.toString()}`;
}

function ImportDialog({
	open,
	onOpenChange,
	existing,
	onImport,
}: {
	open: boolean;
	onOpenChange: (open: boolean) => void;
	existing: ReadonlySet<string>;
	onImport: (pairs: [string, string][]) => void;
}) {
	const [text, setText] = useState("");
	const parsed = parseDotEnv(text);
	const pairs = parsed.pairs;
	const close = () => {
		setText("");
		onOpenChange(false);
	};
	return (
		<Dialog
			open={open}
			onOpenChange={(next: boolean) => {
				if (!next) close();
			}}
		>
			<DialogContent title="Import .env" showCloseButton={false}>
				<DialogBody>
					<span className="text-[13.5px] text-fg2">
						Paste the contents of a .env file. Existing keys are overwritten.
					</span>
					<Textarea
						aria-label=".env contents"
						value={text}
						rows={8}
						spellCheck={false}
						placeholder={"DATABASE_URL=postgres://…\nLOG_LEVEL=info"}
						className="resize-none bg-panel font-mono text-[12.5px]"
						onChange={(e) => {
							setText(e.target.value);
						}}
					/>
					<span className="font-mono text-[12px] text-fg3">
						{pairs.length === 0
							? "Nothing to import yet"
							: `${pairs.length.toString()} variable${pairs.length > 1 ? "s" : ""}: ${pairs
									.slice(0, 5)
									.map(([key]) => key)
									.join(", ")}${pairs.length > 5 ? "…" : ""}`}
					</span>
					<DotEnvNotes notes={dotEnvNotes(parsed, existing)} />
				</DialogBody>
				<DialogFooter>
					<DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
					<Button
						disabled={pairs.length === 0}
						onClick={() => {
							onImport(pairs);
							close();
						}}
					>
						{pairs.length === 0 ? "Import" : `Import ${pairs.length.toString()}`}
					</Button>
				</DialogFooter>
			</DialogContent>
		</Dialog>
	);
}

function VariableRow({
	name,
	value,
	fresh,
	removed,
	editable,
	resolution,
	problem,
	onName,
	onValue,
	onRemove,
	references,
	onReference,
}: {
	references: ReferenceOptions;
	onReference?: ((key: string, value: string) => void) | undefined;
	name: string;
	value: string;
	fresh: boolean;
	removed: boolean;
	editable: boolean;
	resolution: Resolution | null;
	problem: ReactNode;
	onName?: ((name: string) => void) | undefined;
	onValue: (value: string) => void;
	onRemove: () => void;
}) {
	const label = name === "" ? "new variable" : name;
	return (
		<div className={ROW}>
			<div className="col-span-2 flex flex-col gap-1 md:col-span-1">
				<VariableReferenceInput
					references={references}
					onReference={onReference}
					aria-label={`Name of ${label}`}
					className={cn(CELL, "font-medium", removed && "text-fg3 line-through")}
					value={name}
					placeholder="NAME"
					spellCheck={false}
					autoComplete="off"
					readOnly={onName === undefined || !editable || removed}
					aria-invalid={problem !== undefined}
					onValue={(nextName) => {
						onName?.(nextName.replace(/[^A-Za-z0-9_]/g, "_"));
					}}
				/>
				{problem !== undefined && <span className="text-[12px] text-bad-fg">{problem}</span>}
			</div>
			<div className="flex min-w-0 flex-col gap-1">
				<VariableReferenceInput
					references={references}
					aria-label={`Value of ${label}`}
					className={cn(CELL, (!editable || removed) && "bg-panel text-fg2")}
					value={value}
					placeholder="value or ${{ secrets.NAME }}"
					spellCheck={false}
					autoComplete="off"
					readOnly={!editable || removed}
					onValue={onValue}
				/>
				{resolution !== null && !removed && (
					<span className={cn("pl-0.5 font-mono text-[11.5px] break-all", RESOLUTION_TONE[resolution.tone])}>
						{resolution.text}
					</span>
				)}
			</div>
			<span className="flex h-8 items-center justify-end gap-0.5">
				{fresh && (
					<Badge size="sm" tone="info">
						new
					</Badge>
				)}
				{editable && (
					<Button
						variant="ghost"
						size="icon-sm"
						aria-label={removed ? `Keep ${label}` : `Remove ${label}`}
						title={removed ? `Keep ${label}` : `Remove ${label}`}
						onClick={onRemove}
					>
						{removed ? <Undo2Icon /> : <Trash2Icon />}
					</Button>
				)}
			</span>
		</div>
	);
}

function UseIn({
	resourceSlug,
	outputKey,
	targets,
}: {
	resourceSlug: string;
	outputKey: string;
	targets: { slug: string; href: string }[];
}) {
	const state: AddVariableState = {
		addVariable: { key: referenceKey(resourceSlug, outputKey), value: referenceOf(resourceSlug, outputKey) },
	};
	return (
		<DropdownMenu>
			<DropdownMenuTrigger
				render={<Button variant="ghost" size="sm" className="h-6.5 text-[11.5px] text-fg3" />}
				aria-label={`Use ${outputKey} in another resource`}
			>
				Use in
				<ChevronDownIcon className="size-3" />
			</DropdownMenuTrigger>
			<DropdownMenuContent align="end" className="w-auto min-w-[220px]">
				<DropdownMenuGroup>
					<DropdownMenuLabel>
						Add <span className="font-mono">{state.addVariable.key}</span> to
					</DropdownMenuLabel>
					{targets.map((target) => (
						<DropdownMenuItem
							key={target.href}
							className="font-mono text-[12.5px]"
							render={<Link to={target.href} state={state} />}
						>
							{target.slug}
						</DropdownMenuItem>
					))}
				</DropdownMenuGroup>
			</DropdownMenuContent>
		</DropdownMenu>
	);
}

function ConnectionVariables({
	resourceSlug,
	outputs,
	usedBy,
	targets,
}: {
	resourceSlug: string;
	outputs: { key: string; value: string }[];
	usedBy: string[];
	/** The resources a connection variable can be added to; none hides Use in. */
	targets: { slug: string; href: string }[];
}) {
	const [copied, copy] = useCopy();
	return (
		<div className="mt-3 flex flex-col gap-2">
			<div className="flex items-baseline justify-between gap-3">
				<span className="flex flex-col gap-0.5">
					<span className="text-[13.5px] font-medium">Connection variables</span>
					<span className="text-[12.5px] text-fg3">
						Other resources in this environment can use these to reach <InlineCode>{resourceSlug}</InlineCode>.
					</span>
				</span>
				{usedBy.length > 0 && (
					<span className="text-[12.5px] text-fg3">
						Used by <InlineCodeList names={usedBy} />
					</span>
				)}
			</div>
			<div className={BOX}>
				{outputs.map((output) => {
					const ref = referenceOf(resourceSlug, output.key);
					return (
						<div
							key={output.key}
							className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 border-b border-line py-2 pr-2.5 pl-3.5 text-[12.5px] last:border-b-0 md:grid-cols-[150px_minmax(0,1fr)_auto]"
						>
							<span className="font-mono font-medium">{output.key}</span>
							<span className="col-span-full row-start-2 font-mono break-all text-fg2 md:col-span-1 md:row-start-auto">
								{output.value}
							</span>
							<span className="col-span-full row-start-3 flex min-w-0 items-center gap-0.5 md:col-span-1 md:row-start-auto">
								<Button
									variant="ghost"
									size="sm"
									className="h-6.5 text-[11.5px] text-fg3"
									aria-label={`Copy ${ref}`}
									onClick={() => {
										copy(ref, ref);
									}}
								>
									{copied === ref ? <CheckIcon /> : <CopyIcon />}
									<span className="font-mono">{copied === ref ? "Copied" : ref}</span>
								</Button>
								{targets.length > 0 && <UseIn resourceSlug={resourceSlug} outputKey={output.key} targets={targets} />}
							</span>
						</div>
					);
				})}
			</div>
		</div>
	);
}

export function VariablesSection({
	workspaceId,
	resourceId,
	resourceSlug,
	managed,
	configured,
	differingRegions,
	environmentId,
	draft,
	envQuery,
	canWrite,
	canReadWorkspace,
	onChange,
}: {
	workspaceId: string;
	resourceId: string;
	resourceSlug: string;
	managed: boolean;
	/** The resource has settings in the environment, where its variables are stored whether or not it runs. */
	configured: boolean;
	differingRegions: string[];
	environmentId: string;
	draft: SettingsDraft;
	/** The stored variables, shared with validation and the save plan. */
	envQuery: UseQueryResult<GetResourceEnvResponse, ConnectError>;
	canWrite: boolean;
	canReadWorkspace: boolean;
	onChange: (patch: Partial<SettingsDraft>) => void;
}) {
	const { activeOrgId } = useOrgWorkspace();
	const { environments } = useEnvironments();
	const environment = environments.find((env) => env.id === environmentId);
	const environmentName = environment?.name ?? "";
	const secretsHref = withEnv(secretsPath(activeOrgId ?? "", workspaceId), environment?.slug ?? null);
	const ready = environmentId !== "";
	const secretsQuery = useQuery(listSecrets, { environmentId }, { enabled: ready && canReadWorkspace });
	const outputsQuery = useQuery(listResourceOutputs, { environmentId }, { enabled: ready && canReadWorkspace });
	const { isLoading: scopesLoading } = useMyScopes();
	const unknown = (query: { isError: boolean }): Unknown => {
		if (!canReadWorkspace) return scopesLoading ? "loading" : "unreadable";
		return query.isError ? "failed" : "loading";
	};
	const [importing, setImporting] = useState(false);

	const stagedEnv = draft.env ?? {};
	const removedEnv = new Set(draft.removedEnv ?? []);
	const added = draft.added ?? [];
	const canEditVariables = !managed && configured && canWrite;
	const envError = useHeldError(envQuery.error, retrying(envQuery));
	const current = envQuery.data?.env ?? {};
	const existing = Object.entries(current).toSorted(([a], [b]) => a.localeCompare(b));
	const problems = addedProblems(draft, current);
	const secretNames = (secretsQuery.data?.secrets ?? []).map((secret) => secret.name);
	const resources = outputsQuery.data?.resources ?? [];
	const me = resources.find((resource) => resource.resourceId === resourceId);
	const outputValues = (listed: ResourceOutput[]) =>
		listed.map((output): [string, string] => [output.key, output.secret ? HIDDEN : output.value]);
	const outputs = new Map(
		resources.map((resource) => [resource.resourceSlug, new Map(outputValues(resource.outputs))] as const),
	);
	// A save resolves the resource's own variables as the form has them; a built-in output wins over one.
	if (envQuery.data !== undefined) {
		const builtIn = (me?.outputs ?? []).filter((output) => output.builtIn);
		outputs.set(resourceSlug, new Map([...Object.entries(plainEnv(current, draft)), ...outputValues(builtIn)]));
	}
	const ctx: ReferenceContext = {
		environment: environmentName,
		self: envQuery.data === undefined ? undefined : resourceSlug,
		secrets: secretsQuery.data === undefined ? unknown(secretsQuery) : new Set(secretNames),
		outputs: outputsQuery.data === undefined ? unknown(outputsQuery) : outputs,
	};
	const groups = referenceGroups(environmentName, secretNames, resources, resourceId);

	const references = { groups, environment: environmentName, manageHref: secretsHref };
	const taken = new Set([...Object.keys(current), ...added.map((row) => row.key)]);
	const addRow = (key: string, value: string) => {
		onChange({ added: [...added, { id: newId(), key, value }] });
	};
	const updateAdded = (id: string, patch: Partial<AddedVariable>) => {
		onChange({ added: added.map((row) => (row.id === id ? { ...row, ...patch } : row)) });
	};
	const importPairs = (pairs: [string, string][]) => {
		let env = { ...stagedEnv };
		let rows = [...added];
		const keep = new Set(removedEnv);
		for (const [key, value] of pairs) {
			if (Object.hasOwn(current, key)) {
				env = value === current[key] ? withoutKey(env, key) : { ...env, [key]: value };
				keep.delete(key);
			} else if (rows.some((row) => row.key === key)) {
				rows = rows.map((row) => (row.key === key ? { ...row, value } : row));
			} else rows.push({ id: newId(), key, value });
		}
		onChange({ env, added: rows, removedEnv: [...keep] });
	};
	const count = existing.length + added.length;

	// A variable sent here by Use in joins the draft once the section can be edited; write access loads after mount.
	const location = useLocation();
	const navigate = useNavigate();
	const consumedRef = useRef(false);
	useEffect(() => {
		if (consumedRef.current || !canEditVariables) return;
		const staged = stagedVariable(location.state);
		if (staged === undefined) return;
		consumedRef.current = true;
		void navigate({ search: location.search, hash: location.hash }, { replace: true, state: null });
		addRow(staged.key, staged.value);
	});
	const targetEnvironment = canWrite ? environment : undefined;
	const useInTargets =
		activeOrgId !== null && targetEnvironment !== undefined
			? resources
					.filter((resource) => resource.resourceId !== resourceId)
					.map((resource) => ({
						slug: resource.resourceSlug,
						href: `${resourcePath(activeOrgId, workspaceId, resource.resourceId, { tab: "settings", env: targetEnvironment.slug })}#set-env`,
					}))
			: [];

	return (
		<SectionBody
			actions={
				canEditVariables ? (
					<div className="flex flex-wrap gap-2">
						<Button
							variant="outline"
							size="sm"
							onClick={() => {
								setImporting(true);
							}}
						>
							<UploadIcon />
							Import .env
						</Button>
						<Button
							variant="outline"
							size="sm"
							onClick={() => {
								addRow("", "");
							}}
						>
							<PlusIcon />
							Add
						</Button>
					</div>
				) : undefined
			}
		>
			<span className="-mt-1 text-[12.5px] text-fg3">
				Plain values, visible to anyone who can read this resource. For anything sensitive, refer to a secret with{" "}
				<InlineCode>{referenceOf("secrets", "NAME")}</InlineCode>.
				{environment !== undefined && canReadWorkspace && (
					<>
						{" "}
						<Link
							to={secretsHref}
							className="font-medium whitespace-nowrap text-foreground no-underline after:opacity-0 after:transition-opacity after:duration-120 after:content-['_→'/''] hover:after:opacity-100 motion-reduce:after:transition-none"
						>
							Manage secrets in <InlineCode>{environmentName}</InlineCode>
						</Link>
					</>
				)}
			</span>
			{differingRegions.length > 0 && (
				<p role="status" className="m-0 text-[12.5px] text-warn-fg">
					{new Intl.ListFormat("en", { style: "long", type: "conjunction" }).format(differingRegions)} run different
					variables. This list shows one of them; saving applies it to every region.
				</p>
			)}
			<div className={BOX}>
				{envQuery.isLoading && envError === null && (
					<div className="flex flex-col gap-2 p-3.5">
						<Skeleton className="h-8 w-full" />
						<Skeleton className="h-8 w-full" />
					</div>
				)}
				{envError !== null && (
					<div className="p-3">
						<PartialError
							title="Couldn’t load the variables"
							detail={getErrorMessage(envError)}
							error={envError}
							onRetry={envQuery.refetch}
						/>
					</div>
				)}
				{!envQuery.isLoading && count === 0 && <div className="px-3.5 py-4 text-fg3">No variables.</div>}
				{existing.map(([name, value]) => {
					const gone = removedEnv.has(name);
					const shown = stagedEnv[name] ?? value;
					return (
						<VariableRow
							references={references}
							key={name}
							name={name}
							value={shown}
							fresh={false}
							removed={gone}
							editable={canEditVariables}
							resolution={resolveReferences(shown, ctx)}
							problem={undefined}
							onValue={(next) => {
								onChange({ env: next === value ? withoutKey(stagedEnv, name) : { ...stagedEnv, [name]: next } });
							}}
							onRemove={() => {
								const next = new Set(removedEnv);
								if (gone) next.delete(name);
								else next.add(name);
								onChange({ env: withoutKey(stagedEnv, name), removedEnv: [...next] });
							}}
						/>
					);
				})}
				{added.map((row) => (
					<VariableRow
						references={references}
						onReference={(key, value) => {
							updateAdded(row.id, { key, value: row.value || value });
						}}
						key={row.id}
						name={row.key}
						value={row.value}
						fresh
						removed={false}
						editable={canEditVariables}
						resolution={resolveReferences(row.value, ctx)}
						problem={problems.get(row.id)}
						onName={(key) => {
							updateAdded(row.id, { key });
						}}
						onValue={(value) => {
							updateAdded(row.id, { value });
						}}
						onRemove={() => {
							onChange({ added: added.filter((other) => other.id !== row.id) });
						}}
					/>
				))}
			</div>
			{me !== undefined && (
				<ConnectionVariables
					resourceSlug={resourceSlug}
					outputs={me.outputs.filter((output) => output.builtIn)}
					usedBy={me.usedBy.map((user) => user.resourceSlug)}
					targets={useInTargets}
				/>
			)}
			<ImportDialog open={importing} onOpenChange={setImporting} existing={taken} onImport={importPairs} />
		</SectionBody>
	);
}
