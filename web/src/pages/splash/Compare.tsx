import { cn } from "@/lib/utils";

import { Eyebrow, Section, SectionTitle } from "./primitives";
import "./splash.css";

type Mark = "y" | "p" | "x" | "s";

const MARK_LABEL: Record<Mark, string> = { y: "Yes", p: "Partly", x: "No", s: "" };
const COLUMNS = ["Loco", "Heroku", "Render", "Railway", "Fly.io", "Northflank"] as const;
/** One mark per column: y is yes, p is partly or with an add-on, x is no, s is soon (Loco only). */
const ROWS: readonly { name: string; note: string; marks: readonly Mark[]; soon?: true }[] = [
	{
		name: "Infrastructure as code, per region",
		note: "One file sets size and replicas for every region",
		marks: ["y", "x", "x", "p", "p", "p"],
	},
	{ name: "Plan before apply", note: "See the diff before anything changes", marks: ["y", "x", "p", "x", "x", "p"] },
	{
		name: "Logs, metrics and traces built in",
		note: "No add-on, no second vendor",
		marks: ["y", "p", "p", "y", "p", "p"],
	},
	{ name: "Open source, self-hosted with every feature", note: "MIT licensed", marks: ["y", "x", "x", "x", "x", "p"] },
	{ name: "Managed Postgres", note: "", marks: ["s", "y", "y", "y", "y", "y"], soon: true },
	{ name: "Deploy on git push", note: "", marks: ["s", "y", "y", "y", "p", "y"], soon: true },
];

function Marker({ mark, className }: { mark: "y" | "p" | "x"; className?: string }) {
	return <i className={cn("sp-mark", className)} data-mark={mark} aria-hidden="true" />;
}

const CELL = "border-b border-line px-2.5 py-3.5 text-center align-middle font-normal";

export function Compare() {
	return (
		<Section id="compare">
			<Eyebrow>Compare</Eyebrow>
			<SectionTitle>Competition? What competition?</SectionTitle>
			<div className="relative mt-11 overflow-x-auto">
				<table className="w-full min-w-[760px] border-collapse text-[14px]">
					<thead>
						<tr>
							<th scope="col" className={cn(CELL, "min-w-[260px] border-b-fg pl-0 text-left")}>
								<span className="sr-only">Capability</span>
							</th>
							{COLUMNS.map((name, i) => (
								<th
									key={name}
									scope="col"
									className={cn(
										CELL,
										"border-b-fg text-[13.5px] font-medium whitespace-nowrap text-fg2",
										i === 0 &&
											"border-b-brand bg-[color-mix(in_oklab,var(--brand)_7%,var(--bg))] font-semibold text-brand",
									)}
								>
									{name}
								</th>
							))}
						</tr>
					</thead>
					<tbody>
						{ROWS.map((row) => (
							<tr key={row.name}>
								<th
									scope="row"
									className={cn(
										CELL,
										"min-w-[260px] pl-0 text-left font-medium",
										row.soon ? "text-fg2" : "text-foreground",
									)}
								>
									{row.name}
									<small className="mt-0.5 block text-[13px] font-normal text-fg3">{row.note}</small>
								</th>
								{row.marks.map((kind, i) => {
									return (
										<td
											key={COLUMNS[i]}
											className={cn(
												CELL,
												"text-fg2",
												i === 0 && "bg-[color-mix(in_oklab,var(--brand)_7%,var(--bg))] text-brand",
											)}
										>
											{kind !== "s" && <Marker mark={kind} />}
											<span className="sr-only">{MARK_LABEL[kind]}</span>
											<span className="text-[12.5px] text-fg3">{kind === "s" ? "Soon" : ""}</span>
										</td>
									);
								})}
							</tr>
						))}
					</tbody>
				</table>
			</div>
			<div className="mt-4 mb-0 flex flex-wrap gap-x-[22px] gap-y-2 text-[13px] text-fg3 [&_i]:text-fg2 [&>span]:inline-flex [&>span]:items-center [&>span]:gap-[7px]">
				<span>
					<Marker mark="y" />
					Yes
				</span>
				<span>
					<Marker mark="p" />
					Partly, or with an add-on
				</span>
				<span>
					<Marker mark="x" />
					No
				</span>
			</div>
		</Section>
	);
}
