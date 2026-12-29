import { XIcon } from "lucide-react";
import { useRef, useState } from "react";

import { PartialError } from "@/components/design/ErrorState";
import { Button } from "@/components/design/Button";
import {
	Combobox,
	ComboboxChipsInput,
	ComboboxContent,
	ComboboxEmpty,
	ComboboxItem,
	ComboboxList,
} from "@/components/design/Combobox";
import type { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { useResourceSearch } from "@/hooks/workspace-resources";

import { useSelection } from "./useSelections";
import type { DashboardScope } from "./widgets";

const PAGE = 20;

/** The resources a setting names, and a server-side search that adds to them. */
export function ResourceField({
	setting,
	value,
	scope,
	disabled,
	onChange,
}: {
	/** A `max` of one is a single choice: picking another replaces it. */
	setting: { label: string; empty: string; max: number; type?: ResourceType; anyEnvironment?: true };
	value: readonly string[];
	scope: DashboardScope;
	disabled: boolean;
	onChange: (value: string[]) => void;
}) {
	const [text, setText] = useState("");
	const [open, setOpen] = useState(false);
	const anchorRef = useRef<HTMLDivElement>(null);
	const selection = useSelection(setting.anyEnvironment === true ? { workspaceId: scope.workspaceId } : scope, value);
	const here = { environmentId: scope.environmentId, environmentScoped: true };
	const narrow = {
		...(setting.anyEnvironment === true ? {} : here),
		...(setting.type === undefined ? {} : { type: setting.type }),
	};
	const search = useResourceSearch(scope.workspaceId, text, PAGE, open, narrow);
	// What each named resource was last found to be called; null is one that is deleted or unreadable.
	const [shown, setShown] = useState<ReadonlyMap<string, string | null>>(() => new Map());
	const found = new Map(selection.resources.map((r) => [r.id, r.name]));
	const settled = selection.ready || selection.gone;
	const answered = settled ? value.map((id) => [id, found.get(id) ?? null] as const) : [];
	if (answered.some(([id, name]) => shown.get(id) !== name)) setShown(new Map([...shown, ...answered]));
	const options = search.resources.filter((r) => !value.includes(r.id));
	const single = setting.max === 1;
	const full = !single && value.length >= setting.max;
	const failure = selection.error ?? search.error;
	let placeholder = single ? "Search by name" : "Search by name to add";
	if (full) placeholder = `Up to ${setting.max.toString()} can be chosen`;
	return (
		<div role="group" aria-label={setting.label} className="flex flex-col gap-2">
			<div className="flex items-center justify-between gap-2">
				<span className="text-[13px] font-medium">{setting.label}</span>
				{value.length > 0 && (
					<Button
						variant="ghost"
						size="sm"
						disabled={disabled}
						aria-label={`Clear ${setting.label.toLowerCase()}`}
						onClick={() => {
							onChange([]);
						}}
					>
						Clear
					</Button>
				)}
			</div>
			{value.length === 0 ? (
				<span className="text-[12.5px] text-fg3">{setting.empty}</span>
			) : (
				<ul className="m-0 flex list-none flex-col divide-y divide-line rounded-lg border border-line p-0">
					{value.map((id) => {
						const known = shown.get(id);
						const name = known === null ? "Unavailable resource" : (known ?? "Loading…");
						return (
							<li key={id} className="flex min-h-9 items-center gap-2 pr-1.5 pl-3">
								<span className="min-w-0 flex-1 truncate text-[13px]" title={known ?? id}>
									{name}
								</span>
								<Button
									variant="ghost"
									size="icon-xs"
									disabled={disabled}
									aria-label={`Remove ${known ?? "unavailable resource"}`}
									onClick={() => {
										onChange(value.filter((other) => other !== id));
									}}
								>
									<XIcon />
								</Button>
							</li>
						);
					})}
				</ul>
			)}
			<Combobox
				items={options.map((r) => r.id)}
				filter={null}
				value={null}
				inputValue={text}
				onInputValueChange={(next, details) => {
					if (details.reason === "input-change") setText(next);
				}}
				onValueChange={(id: string | null) => {
					const picked = search.resources.find((r) => r.id === id);
					if (picked === undefined) return;
					setShown(new Map([...shown, [picked.id, picked.name]]));
					onChange(single ? [picked.id] : [...value, picked.id]);
					setText("");
				}}
				open={open}
				onOpenChange={setOpen}
				autoHighlight
			>
				<div ref={anchorRef} className="flex h-9 items-center rounded-lg border border-line2 bg-raise px-3">
					<ComboboxChipsInput
						disabled={disabled || full}
						placeholder={placeholder}
						autoComplete="off"
						aria-label={
							single ? `Search for a ${setting.label.toLowerCase()}` : `Add to ${setting.label.toLowerCase()}`
						}
						className="min-w-0 flex-1 border-0 bg-transparent text-[13px] outline-none placeholder:text-fg4"
					/>
				</div>
				<ComboboxContent anchor={anchorRef}>
					<ComboboxList>
						{options.map((r) => (
							<ComboboxItem key={r.id} value={r.id}>
								<span className="min-w-0 flex-1 truncate">{r.name}</span>
							</ComboboxItem>
						))}
						{!search.isSearching && failure === null && (
							<ComboboxEmpty className="p-3 text-[12.5px] text-fg3">Nothing to add.</ComboboxEmpty>
						)}
						{search.hasMore && <div className="px-2 py-1.5 text-[12px] text-fg3">Type a name to find more.</div>}
					</ComboboxList>
				</ComboboxContent>
			</Combobox>
			{failure !== null && (
				<PartialError
					title="Couldn’t load the resources"
					error={failure}
					onRetry={async () =>
						await Promise.all([
							selection.error === null ? undefined : selection.retry(),
							search.error === null ? undefined : search.refetch(),
						])
					}
				/>
			)}
		</div>
	);
}
