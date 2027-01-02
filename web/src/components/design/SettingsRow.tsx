import { ChevronRightIcon } from "lucide-react";
import type { ReactNode } from "react";

import "./SettingsRow.css";

/** A list of settings rows with a shared border. */
export function SettingsRows({ children }: { children: ReactNode }) {
	return <div className="srows">{children}</div>;
}

/** One setting: its name and current value in a button that opens its fields. */
export function SettingsRow({
	id,
	label,
	summary,
	unsaved,
	open,
	hidden,
	describedBy,
	onToggle,
	children,
}: {
	id: string;
	label: string;
	summary: ReactNode;
	unsaved: boolean;
	open: boolean;
	hidden: boolean;
	describedBy: string | undefined;
	onToggle: () => void;
	children: ReactNode;
}) {
	return (
		<section
			id={id}
			hidden={hidden}
			tabIndex={-1}
			aria-labelledby={`${id}-label`}
			aria-describedby={describedBy}
			className="srow"
		>
			<button type="button" className="srow-h" aria-expanded={open} aria-controls={`${id}-body`} onClick={onToggle}>
				<span id={`${id}-label`} className="srow-l">
					{label}
				</span>
				<span className="srow-v" aria-hidden={open}>
					{summary}
				</span>
				{unsaved && <span className="srow-u">Unsaved</span>}
				<span className="srow-c" aria-hidden="true">
					<ChevronRightIcon className="size-3.5" />
				</span>
			</button>
			<div id={`${id}-body`} className="srow-w">
				<div className="srow-i">
					<div className="srow-b">{children}</div>
				</div>
			</div>
		</section>
	);
}
