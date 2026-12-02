import { CheckIcon, CpuIcon, FileWarningIcon, GlobeIcon, ListFilterIcon, RocketIcon, ServerIcon } from "lucide-react";
import type { ReactNode } from "react";

import { CommandItem } from "@/components/design/Command";
import { FilterPopover } from "@/components/design/FilterPopover";
import { formatShortId } from "@/lib/utils";

import { quoteValue, unquoteValue, withToken, type FieldKey, type Token } from "./query";

const FILTERS: { key: FieldKey; label: string; icon: ReactNode }[] = [
	{ key: "type", label: "Event type", icon: <ListFilterIcon /> },
	{ key: "region", label: "Region", icon: <GlobeIcon /> },
	{ key: "reason", label: "Reason", icon: <FileWarningIcon /> },
	{ key: "producer", label: "Reported by", icon: <CpuIcon /> },
	{ key: "resource", label: "Resource", icon: <ServerIcon /> },
];

/** The value filters of the Events view: each lists the facet values, and several values of one key all match. */
export function EventFilters({
	tokens,
	valueCounts,
	deploymentId,
	onChange,
}: {
	tokens: Token[];
	valueCounts: (key: FieldKey) => [string, number][];
	deploymentId: string;
	onChange: (tokens: Token[]) => void;
}) {
	return (
		<>
			{deploymentId !== "" && (
				<FilterPopover
					icon={<RocketIcon />}
					label="Deployment"
					value={formatShortId(deploymentId)}
					mono
					onClear={() => {
						onChange(tokens.filter((t) => t.key !== "deployment"));
					}}
				>
					{(close) => (
						<CommandItem value={deploymentId} onSelect={close}>
							<span className="min-w-0 flex-1 truncate font-mono">{deploymentId}</span>
						</CommandItem>
					)}
				</FilterPopover>
			)}
			{FILTERS.map(({ key, label, icon }) => {
				const chosen = tokens.filter((t) => t.key === key && !t.neg).map((t) => unquoteValue(t.value));
				const counts = new Map(valueCounts(key));
				const values = [...new Set([...chosen, ...counts.keys()])];
				return (
					<FilterPopover
						key={key}
						icon={icon}
						label={label}
						value={chosen.length > 1 ? `${chosen[0] ?? ""} +${String(chosen.length - 1)}` : (chosen[0] ?? "")}
						mono
						onClear={() => {
							onChange(tokens.filter((t) => t.key !== key));
						}}
						placeholder={`Find a ${label.toLowerCase()}`}
					>
						{() =>
							values.map((value) => {
								const token = { neg: false, key, value: quoteValue(value) };
								const on = chosen.includes(value);
								return (
									<CommandItem
										key={value}
										value={value}
										onSelect={() => {
											onChange(
												on
													? tokens.filter((t) => !(t.key === key && unquoteValue(t.value) === value))
													: withToken(tokens, token),
											);
										}}
									>
										<span className="min-w-0 flex-1 truncate font-mono">{value}</span>
										<span className="font-mono text-[11.5px] text-fg3">
											{(counts.get(value) ?? 0).toLocaleString()}
										</span>
										{on && <CheckIcon className="size-3.5" />}
									</CommandItem>
								);
							})
						}
					</FilterPopover>
				);
			})}
		</>
	);
}
