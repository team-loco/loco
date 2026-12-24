import type { ReactNode } from "react";

import "./AutofillGlow.css";

/** Lights a field up once each time Loco fills in another value; undefined when the value is the user's own. */
export function AutofillGlow({ filled, children }: { filled: string | undefined; children: ReactNode }) {
	return (
		<div className="relative">
			{children}
			{filled !== undefined && <span key={filled} aria-hidden className="autofill-glow" />}
		</div>
	);
}
