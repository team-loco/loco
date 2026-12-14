import type { ReactNode } from "react";

function Fact({ label, children }: { label: string; children: ReactNode }) {
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<dt className="text-[12.5px] text-fg3">{label}</dt>
			<dd className="m-0 text-[14px] break-words">{children}</dd>
		</div>
	);
}

/** The bucket's region, expiry rules and creation date. */
export function FactsStrip({ region, expire, created }: { region: string; expire: string; created: string }) {
	return (
		<dl className="m-0 flex flex-wrap gap-x-10 gap-y-3">
			<Fact label="Region">
				<span className="font-mono">{region === "" ? "—" : region}</span>
			</Fact>
			<Fact label="Expire objects">{expire}</Fact>
			<Fact label="Created">{created}</Fact>
		</dl>
	);
}
