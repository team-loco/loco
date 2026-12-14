import { RegionAvailability, type RegionInfo } from "@gen/loco/resource/v1/resource_pb";
import type { ComponentProps, ReactNode } from "react";

import { cn } from "@/lib/utils";
import { ToggleGroup, ToggleGroupItem } from "./ToggleGroup";
import { RegionHealth } from "./RegionHealth";
import "./RegionCards.css";

const unavailableNotes: Partial<Record<RegionAvailability, string>> = {
	[RegionAvailability.OFFLINE]: "Offline",
	[RegionAvailability.FULL]: "Full",
};

/** Cards that pick regions; `single` makes them a radio choice of one. */
export function RegionCards({
	className,
	single = false,
	...props
}: Omit<ComponentProps<typeof ToggleGroup>, "multiple"> & { single?: boolean }) {
	return (
		<ToggleGroup
			multiple={!single}
			variant="outline"
			className={cn("reg-cards w-full", single && "reg-one", className)}
			{...props}
		/>
	);
}

function noHealthNote(healthUnknown: boolean): string | undefined {
	return healthUnknown ? undefined : "No cluster in this region";
}

export function RegionCard({
	name,
	health,
	healthUnknown = false,
	configured = false,
	note,
	noteTone,
	className,
	disabled,
	...props
}: Omit<ComponentProps<typeof ToggleGroupItem>, "children"> & {
	name: string;
	health: RegionInfo | undefined;
	/** The region list failed to load, so a missing `health` says nothing about the region. */
	healthUnknown?: boolean;
	configured?: boolean;
	note?: ReactNode;
	noteTone?: "add" | "rm" | "warn" | undefined;
}) {
	const unavailable = health === undefined ? noHealthNote(healthUnknown) : unavailableNotes[health.availability];
	const warn = unavailable !== undefined && noteTone !== "rm";
	return (
		<ToggleGroupItem
			className={cn("reg-card", className)}
			{...props}
			disabled={disabled === true || (!configured && unavailable !== undefined)}
		>
			<span aria-hidden className="reg-cb" />
			<span className="flex flex-wrap items-center gap-2">
				<span className="font-mono text-[12.5px]">{name}</span>
				{unavailable === undefined && <RegionHealth region={health} />}
			</span>
			{(warn || note !== undefined) && (
				<span className="reg-note" data-tone={warn ? "warn" : noteTone}>
					{warn ? unavailable : note}
				</span>
			)}
		</ToggleGroupItem>
	);
}
