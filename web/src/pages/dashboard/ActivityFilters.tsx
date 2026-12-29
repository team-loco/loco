import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";

import { ACTIVITY_KINDS, ACTIVITY_TABS, TAB_KEYS, onlyDeployments, type KindInfo, type TabKey } from "./activity-rows";

/** The kinds shown, which at least one keeps, and the status tabs with how many events each holds. */
export function ActivityFilters({
	kinds,
	onKinds,
	tab,
	onTab,
	counts,
}: {
	kinds: readonly KindInfo[];
	onKinds: (kinds: KindInfo[]) => void;
	tab: string;
	onTab: (tab: TabKey) => void;
	/** The events of each tab; undefined until they load. */
	counts: Record<TabKey, number> | undefined;
}) {
	return (
		<div className="flex max-w-full flex-wrap items-center gap-2">
			<ToggleGroup
				variant="segmented"
				multiple
				aria-label="Kinds shown"
				className="max-w-full overflow-x-auto"
				value={kinds.map((k) => k.key)}
				onValueChange={(next: string[]) => {
					const picked = ACTIVITY_KINDS.filter((k) => next.includes(k.key));
					if (picked.length > 0) onKinds(picked);
				}}
			>
				{ACTIVITY_KINDS.map((k) => (
					<ToggleGroupItem key={k.key} value={k.key}>
						{k.label}
					</ToggleGroupItem>
				))}
			</ToggleGroup>
			<ToggleGroup
				variant="segmented"
				aria-label={onlyDeployments(kinds) ? "Filter deployments by status" : "Filter activity by status"}
				className="max-w-full overflow-x-auto"
				value={[tab]}
				onValueChange={(next: string[]) => {
					const picked = TAB_KEYS.find((t) => t === next[0]);
					if (picked !== undefined) onTab(picked);
				}}
			>
				{ACTIVITY_TABS.map((t) => (
					<ToggleGroupItem key={t.value} value={t.value} count={counts?.[t.value]}>
						{t.label}
					</ToggleGroupItem>
				))}
			</ToggleGroup>
		</div>
	);
}
