import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { Field } from "@/components/design/Field";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { Stepper } from "@/components/design/Stepper";

import { LogQueryField } from "./LogQueryField";
import { RegionField } from "./RegionField";
import { ResourceField } from "./ResourceField";
import {
	MAX_ROWS,
	MIN_ROWS,
	pickSetting,
	settingValue,
	widgetKind,
	type DashboardScope,
	type Setting,
} from "./widgets";

function SettingControl({
	setting,
	widget,
	scope,
	disabled,
	onChange,
}: {
	setting: Setting;
	widget: DashboardWidget;
	scope: DashboardScope;
	disabled: boolean;
	onChange: (value: unknown) => void;
}) {
	const value = settingValue(widget, setting.field);
	switch (setting.control) {
		case "resource":
			return (
				<ResourceField
					setting={{ ...setting, max: 1 }}
					value={value === "" ? [] : [value as string]}
					scope={scope}
					disabled={disabled}
					onChange={(ids) => {
						onChange(ids[0] ?? "");
					}}
				/>
			);
		case "region":
			return (
				<RegionField
					label={setting.label}
					value={value as string}
					widget={widget}
					scope={scope}
					disabled={disabled}
					onChange={onChange}
				/>
			);
		case "query":
			return (
				<LogQueryField
					label={setting.label}
					value={value as string}
					widget={widget}
					scope={scope}
					disabled={disabled}
					onChange={onChange}
				/>
			);
		case "resources":
			return (
				<ResourceField
					setting={setting}
					value={value as readonly string[]}
					scope={scope}
					disabled={disabled}
					onChange={onChange}
				/>
			);
		case "choice":
			return (
				<Field label={setting.label}>
					<SegmentedChoice
						label={setting.label}
						options={setting.options.map((o) => ({ value: String(o.value), label: o.label }))}
						value={String(value)}
						disabled={disabled}
						onChange={(picked) => {
							onChange(setting.options.find((o) => String(o.value) === picked)!.value);
						}}
					/>
				</Field>
			);
		case "rows":
			return (
				<Field label={setting.label}>
					<Stepper
						label={setting.label}
						value={value as number}
						min={MIN_ROWS}
						max={MAX_ROWS}
						disabled={disabled}
						onChange={onChange}
					/>
				</Field>
			);
	}
}

/** The form for one widget's settings, drawn from its kind's list; each change goes to the draft. */
export function SettingsSheet({
	label,
	widget,
	scope,
	disabled,
	onChange,
	onClose,
}: {
	label: string;
	widget: DashboardWidget;
	scope: DashboardScope;
	disabled: boolean;
	onChange: (widget: DashboardWidget) => void;
	onClose: () => void;
}) {
	return (
		<Sheet
			open
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			<SheetContent>
				<SheetHeader>
					<div className="flex min-w-0 flex-1 flex-col gap-1">
						<SheetTitle>{label} settings</SheetTitle>
						<SheetDescription>Save the dashboard to keep your changes.</SheetDescription>
					</div>
				</SheetHeader>
				<SheetBody>
					{widgetKind(widget)?.settings?.map((setting) => (
						<SettingControl
							key={setting.field}
							setting={setting}
							widget={widget}
							scope={scope}
							disabled={disabled}
							onChange={(value) => {
								onChange(pickSetting(widget, setting, value));
							}}
						/>
					))}
				</SheetBody>
			</SheetContent>
		</Sheet>
	);
}
