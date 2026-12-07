import { useState } from "react";
import { PlusIcon, SearchIcon, XIcon } from "lucide-react";

import { Spinner } from "@/components/design/Spinner";
import { Button } from "@/components/design/Button";
import {
	Combobox,
	ComboboxContent,
	ComboboxInput,
	ComboboxItem,
	ComboboxList,
	ComboboxGroup,
	ComboboxLabel,
	ComboboxTrigger,
} from "@/components/design/Combobox";
import { cn } from "@/lib/utils";

export interface ColumnOption {
	key: string;
	label: string;
	attributeKey?: string;
	group?: string;
	mono?: boolean;
	disabled?: boolean;
}

/** The button in an added column's header that removes the column. */
export function RemoveColumnButton({ label, onRemove }: { label: string; onRemove: () => void }) {
	return (
		<button
			type="button"
			aria-label={`Remove column ${label}`}
			onClick={onRemove}
			className="absolute top-1/2 right-3 flex size-[18px] -translate-y-1/2 items-center justify-center rounded-sm bg-panel text-fg3 opacity-0 group-hover/head:opacity-100 hover:bg-panel2 hover:text-foreground focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
		>
			<XIcon className="size-3" />
		</button>
	);
}

export interface ColumnPickerProps {
	columns: string[];
	options: ColumnOption[];
	onColumns: (next: string[]) => void;
	label?: string;
	loading?: boolean;
	error?: string | undefined;
	onAddColumn?: (key: string) => void;
	validateColumn?: (key: string) => string | null;
	onOpenChange?: (open: boolean) => void;
}

/** A plus button that opens a checklist of the columns a table can add. */
export function ColumnPicker({
	columns,
	options,
	onColumns,
	onAddColumn,
	validateColumn,
	onOpenChange,
	loading = false,
	error: loadError,
	label = "Add a column",
}: ColumnPickerProps) {
	const [attribute, setAttribute] = useState("");
	const query = attribute.trim().toLowerCase();
	const matching = options.filter((option) => option.label.toLowerCase().includes(query));
	const exact = options.some((option) => option.attributeKey === attribute.trim());
	const hasCustomKey = query !== "" && !exact;
	const error = hasCustomKey ? (validateColumn?.(attribute.trim()) ?? null) : null;
	const canAdd = onAddColumn !== undefined && hasCustomKey;
	type Item = ColumnOption & { create?: true };
	const items: Item[] = [...matching];
	if (canAdd && !loading)
		items.push({
			key: attribute.trim(),
			label: `Add attribute “${attribute.trim()}”`,
			group: "",
			create: true,
			disabled: error !== null,
		});
	const awaitingOptions = loading && items.length === 0;
	const groups = Map.groupBy(items, (option) => option.group ?? "Columns");
	const selected: Item[] = columns.flatMap((key) => {
		const option = options.find((item) => item.key === key);
		return option === undefined ? [] : [option];
	});
	return (
		<Combobox
			multiple
			autoHighlight
			items={[...groups.values()].flat()}
			filter={null}
			value={selected}
			inputValue={attribute}
			itemToStringLabel={(option: Item) => option.label}
			isItemEqualToValue={(item: Item, value: Item) => item.key === value.key && item.create === value.create}
			onInputValueChange={(value, details) => {
				if (details.reason === "input-change") setAttribute(value);
			}}
			onValueChange={(next: Item[]) => {
				const created = next.find((option) => option.create);
				if (created !== undefined) {
					onAddColumn?.(created.key);
				} else {
					onColumns([...new Set(next.map((option) => option.key))]);
				}
				setAttribute("");
			}}
			onOpenChange={(open) => {
				if (!open) setAttribute("");
				onOpenChange?.(open);
			}}
		>
			<ComboboxTrigger
				role="button"
				className="[&>svg:last-child]:hidden"
				render={<Button variant="ghost" size="icon-xs" aria-label={label} title={label} />}
			>
				<PlusIcon />
			</ComboboxTrigger>
			<ComboboxContent align="end" aria-label="Columns" className="w-[280px] min-w-0 gap-0 p-1">
				<div className="mx-1 flex items-center gap-2 border-b border-line px-1">
					<SearchIcon aria-hidden className="size-3.5 shrink-0 text-fg3" />
					<ComboboxInput
						onKeyDown={(event) => {
							if (awaitingOptions && event.key === "Enter") {
								event.preventDefault();
								event.preventBaseUIHandler();
							}
						}}
						aria-label="Search columns"
						placeholder="Search columns…"
						aria-invalid={error !== null}
						className="w-full"
					/>
				</div>
				{loadError !== undefined && (
					<p role="alert" className="m-0 px-2 py-1 text-xs text-err">
						{loadError}
					</p>
				)}
				{loading && (
					<p role="status" className="m-0 flex items-center gap-2 px-2 py-1.5 text-xs text-fg3">
						<Spinner className="size-3" />
						Loading columns…
					</p>
				)}
				<ComboboxList aria-label="Columns" className="max-h-[280px] pt-1">
					{[...groups].map(([group, groupOptions]) => (
						<ComboboxGroup key={group} aria-label={group || undefined}>
							{group !== "" && <ComboboxLabel className="px-2 pt-2 pb-1 text-[11px] text-fg3">{group}</ComboboxLabel>}
							{groupOptions.map((option) => (
								<ComboboxItem
									key={`${option.create ? "new" : "column"}:${option.key}`}
									value={option}
									disabled={option.disabled}
									className="min-h-8 px-2 text-[13px]"
								>
									{option.create && <PlusIcon className="size-3.5" />}
									<span
										className={cn("min-w-0 truncate", option.mono === true && "font-mono text-[12.5px]")}
										title={option.label}
									>
										{option.label}
									</span>
								</ComboboxItem>
							))}
						</ComboboxGroup>
					))}
					{items.length === 0 && !loading && <p className="m-0 px-2 py-2 text-xs text-fg3">No matching columns.</p>}
				</ComboboxList>
				{error !== null && (
					<p role="alert" className="m-0 px-2 py-1 text-xs text-bad-fg">
						{error}
					</p>
				)}
			</ComboboxContent>
		</Combobox>
	);
}
