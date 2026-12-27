import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import type { CSSProperties } from "react";

import { Section } from "@/components/design/Page";

import { ROW_COLUMNS, blocks, tilesPerRow, type Block } from "./layout";
import { WidgetView } from "./WidgetView";
import type { DashboardScope } from "./widgets";

/** The narrowest a tile gets before its row wraps, and the space between tiles. */
const TILE_PX = 180;
const TILE_GAP_PX = 10;

function TileRow({ row, scope }: { row: DashboardWidget[]; scope: DashboardScope }) {
	const perRow = tilesPerRow(row);
	const share = `calc((100% - ${(perRow * TILE_GAP_PX).toString()}px) / ${perRow.toString()})`;
	return (
		<div
			className="grid gap-[10px] sm:auto-rows-[minmax(178px,auto)]"
			style={{
				gridTemplateColumns: `repeat(auto-fill, minmax(max(min(${TILE_PX.toString()}px, 100%), ${share}), 1fr))`,
			}}
		>
			{row.map((widget, i) => (
				<WidgetView key={widget.id} widget={widget} scope={scope} growLeft={i % perRow === perRow - 1} />
			))}
		</div>
	);
}

function Tiles({ block, scope }: { block: Block; scope: DashboardScope }) {
	return (
		<section aria-label="Totals" className="flex flex-col gap-[10px]">
			{block.rows.map((row) => (
				<TileRow key={row[0]!.id} row={row} scope={scope} />
			))}
		</section>
	);
}

function Rows({ block, scope }: { block: Block; scope: DashboardScope }) {
	const cells = block.rows.flatMap((row) => {
		let end = 0;
		return row.map((widget) => {
			end += widget.columns;
			return { widget, last: end === ROW_COLUMNS };
		});
	});
	return (
		<div className="@container">
			<div className="grid grid-cols-12 items-start gap-x-6 gap-y-14">
				{cells.map(({ widget, last }) => (
					<div
						key={widget.id}
						// A header is as tall as one with a button, so the cards beside each other line up.
						className="col-span-full min-w-0 @4xl:[grid-column:span_var(--span)] [&>section>div:first-child]:min-h-9"
						style={{ "--span": widget.columns } as CSSProperties}
					>
						<WidgetView widget={widget} scope={scope} growLeft={last} />
					</div>
				))}
			</div>
		</div>
	);
}

/** The drawn widgets in their order; the first block of tiles is the Overview. */
export function WidgetGrid({ widgets, scope }: { widgets: readonly DashboardWidget[]; scope: DashboardScope }) {
	const all = blocks(widgets);
	const overview = all.find((block) => block.tiles);
	return all.map((block) => {
		const key = block.rows[0]![0]!.id;
		if (!block.tiles) return <Rows key={key} block={block} scope={scope} />;
		if (block !== overview) return <Tiles key={key} block={block} scope={scope} />;
		return (
			<Section key={key} title="Overview" card={false}>
				<Tiles block={block} scope={scope} />
			</Section>
		);
	});
}
