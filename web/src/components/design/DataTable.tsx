import { ColumnPicker, type ColumnPickerProps } from "./ColumnPicker";
import { columnOrder, parseOrder } from "./column-order";
import { columnCanHide, defaultColumnVisibility, parseColumnVisibility } from "./column-visibility";
import {
	columnOrderingFeature,
	columnResizingFeature,
	columnSizingFeature,
	columnVisibilityFeature,
	createPaginatedRowModel,
	createSortedRowModel,
	functionalUpdate,
	metaHelper,
	rowPaginationFeature,
	rowSortingFeature,
	sortFn_basic,
	Subscribe,
	tableFeatures,
	useTable,
	type Column,
	type ColumnDef,
	type ColumnDefTemplate,
	type ColumnSizingState,
	type Header,
	type ReactTable,
	type Row,
	type RowData,
	type SortDirection,
	type Table as TanStackTable,
	type TableOptions,
} from "@tanstack/react-table";
import {
	closestCenter,
	DndContext,
	MouseSensor,
	TouchSensor,
	useSensor,
	useSensors,
	type CollisionDetection,
} from "@dnd-kit/core";
import { restrictToHorizontalAxis } from "@dnd-kit/modifiers";
import { arrayMove, horizontalListSortingStrategy, SortableContext, useSortable } from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import { NavArrow } from "@/components/design/NavArrow";
import { ArrowDownIcon, ArrowUpIcon, ChevronRightIcon, PlusIcon } from "lucide-react";
import {
	Fragment,
	useLayoutEffect,
	useRef,
	useState,
	type CSSProperties,
	type KeyboardEvent,
	type MouseEvent,
	type ReactElement,
	type ReactNode,
} from "react";

import { ColumnResizeHandle } from "@/components/design/ColumnResizeHandle";
import { Button } from "@/components/design/Button";
import {
	DropdownMenu,
	DropdownMenuCheckboxItem,
	DropdownMenuContent,
	DropdownMenuGroup,
	DropdownMenuLabel,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { Skeleton } from "@/components/design/Skeleton";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { useIsMobile } from "@/hooks/use-mobile";
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { useLayout } from "@/lib/layout";
import { cn } from "@/lib/utils";

export interface DataColumnMeta {
	/** Aligns the header and cells to the column's end edge. */
	align?: "end";
	/** Sizes the column to its widest cell, between `minSize` and `fitMax` (or `maxSize`), until the viewer resizes it. */
	fit?: boolean;
	/** Caps a `fit` column's automatic width below the `maxSize` the viewer can resize it to. */
	fitMax?: number;
	/** Gives the column the width left over once every column has its size, until the viewer resizes it; the last column takes it otherwise. */
	grow?: boolean;
	/** Holds the row's name; a clickable row shows its arrow after this column's content, the first column by default. */
	primary?: boolean;
	/** Keeps the column at the right edge while the table scrolls sideways, end-aligned and as wide as its content; the first column always stays at the left. */
	pinEnd?: boolean;
	/** Keeps the column where it is: the viewer can't drag it or drop another column on it. */
	locked?: boolean;
	/** Hides the column below 768px. */
	hideOnMobile?: boolean;
	/** Names the column when its header is not plain text. */
	label?: string;
	cellClassName?: string;
	defaultHidden?: boolean;
}

export const dataTableFeatures = tableFeatures({
	columnOrderingFeature,
	columnVisibilityFeature,
	columnSizingFeature,
	columnResizingFeature,
	rowSortingFeature,
	sortedRowModel: createSortedRowModel(),
	sortFns: { basic: sortFn_basic },
	rowPaginationFeature,
	paginatedRowModel: createPaginatedRowModel(),
	columnMeta: metaHelper<DataColumnMeta>(),
});
type Features = typeof dataTableFeatures;
export type DataColumn<T extends RowData> = ColumnDef<Features, T> & {
	id: string;
};
export type DataTableInstance<T extends RowData> = TanStackTable<Features, T>;

export const sortOptions = {
	sortDescFirst: false,
	enableSortingRemoval: false,
	enableMultiSort: false,
} as const;

const MIN_WIDTH = 72;
const MAX_WIDTH = 520;

export function columnLabel<T extends RowData>(column: Column<Features, T>): string {
	const header = column.columnDef.header;
	return typeof header === "string" ? header : (column.columnDef.meta?.label ?? column.id);
}

function parseSizing(value: unknown): ColumnSizingState {
	if (typeof value !== "object" || value === null) return {};
	return Object.fromEntries(
		Object.entries(value).filter((entry): entry is [string, number] => Number.isFinite(entry[1])),
	);
}

/** Renders a column's header or cell template in one component type, so columns rebuilt on each render keep their state, such as an open menu. */
function Template<P extends object>({
	render,
	context,
}: {
	render: ColumnDefTemplate<P> | undefined;
	context: P;
}): ReactNode {
	return typeof render === "function" ? (render(context) as ReactNode) : render;
}

/** Shared column controls and browser-persisted widths, visibility and order. Callers can keep widths or visibility in URL state instead. */
export function useDataTable<T extends RowData>(
	id: string,
	options: Omit<TableOptions<Features, T>, "features" | "columns"> & {
		columns: DataColumn<T>[];
		columnPicker?: ColumnPickerProps;
	},
): ReactTable<Features, T> {
	const { columnPicker, ...tableOptions } = options;
	const pickerHeader = columnPicker === undefined ? DataTableColumnsMenu : () => <ColumnPicker {...columnPicker} />;
	const external = options.onColumnSizingChange !== undefined;
	const [stored, setStored] = useLayout(external ? null : `table.${id}`, parseSizing);
	const [visibility, setVisibility] = useLayout(
		options.onColumnVisibilityChange === undefined ? `table.${id}.columns` : null,
		parseColumnVisibility,
	);
	const [order, setOrder] = useLayout(`table.${id}.order`, parseOrder);
	const hasChoices = columnPicker !== undefined || options.columns.some(columnCanHide);
	const columns = options.columns.map((column) => {
		if (column.meta?.pinEnd === true) {
			return hasChoices ? { ...column, enableHiding: false, header: pickerHeader } : { ...column, enableHiding: false };
		}
		return column.meta?.primary === true ? { ...column, enableHiding: false } : column;
	});
	const hasActions = columns.some((column) => column.meta?.pinEnd === true);
	if (hasChoices && !hasActions) {
		columns.push({
			id: "table-controls",
			header: pickerHeader,
			enableHiding: false,
			meta: { pinEnd: true, label: "Columns" },
			cell: () => null,
		});
	}
	const defaults = defaultColumnVisibility(columns);
	const fixedVisibility = Object.fromEntries(
		columns.filter((column) => !columnCanHide(column)).map((column) => [column.id, true]),
	);
	const mobile = useIsMobile();
	const mobileHidden = mobile
		? options.columns.filter((c) => c.meta?.hideOnMobile === true).map((c): [string, boolean] => [c.id, false])
		: [];
	return useTable({
		...sortOptions,
		manualPagination: true,
		...tableOptions,
		columns,
		features: dataTableFeatures,
		state: {
			...options.state,
			columnVisibility: {
				...defaults,
				...Object.fromEntries(mobileHidden),
				...visibility,
				...options.state?.columnVisibility,
				...fixedVisibility,
			},
			columnSizing: external ? (options.state?.columnSizing ?? {}) : stored,
			// Locked columns keep their declared place, whatever order was saved.
			columnOrder: columnOrder(
				columns.map((column) => column.id),
				order.filter((key) => columns.find((column) => column.id === key)?.meta?.locked !== true),
			),
		},
		onColumnOrderChange: (updater) => {
			setOrder((current) => functionalUpdate(updater, current));
		},
		onColumnVisibilityChange: options.onColumnVisibilityChange ?? setVisibility,
		onColumnSizingChange:
			options.onColumnSizingChange ??
			((updater) => {
				setStored((current) => functionalUpdate(updater, current));
			}),
	});
}

/** One grid track per visible column: resized and fixed columns take their width, `fit` columns their widest cell. */
function growIndexOf<T extends RowData>(columns: Column<Features, T>[], sizing: ColumnSizingState): number {
	const grow = columns.findIndex((c) => c.columnDef.meta?.grow === true && !(c.id in sizing));
	return grow === -1 ? columns.length - 1 : grow;
}

/** The column's width in `sizing`, which may hold a drag in progress, within its bounds; its default size otherwise. */
function widthOf<T extends RowData>(column: Column<Features, T>, sizing: ColumnSizingState): number {
	const width = sizing[column.id];
	if (width === undefined) return column.getSize();
	return Math.min(maxOf(column), Math.max(column.columnDef.minSize ?? MIN_WIDTH, width));
}

/** A `grow` column has no default cap, so a drag can start from any width it fills. */
function maxOf<T extends RowData>(column: Column<Features, T>): number {
	return column.columnDef.maxSize ?? (column.columnDef.meta?.grow === true ? Infinity : MAX_WIDTH);
}

function gridTracks<T extends RowData>(columns: Column<Features, T>[], sizing: ColumnSizingState): string {
	const growIndex = growIndexOf(columns, sizing);
	const tracks = columns.map((column, index) => {
		const size = widthOf(column, sizing);
		const resized = column.id in sizing;
		const fit = column.columnDef.meta?.fit === true && !resized;
		if (column.columnDef.meta?.pinEnd === true) return index === growIndex ? "minmax(max-content,1fr)" : "max-content";
		if (index === growIndex) return `minmax(${String(fit ? (column.columnDef.minSize ?? MIN_WIDTH) : size)}px,1fr)`;
		if (fit) return "max-content";
		// Any column can move first and pin, so the pinned one stops at half the table's width.
		return index === 0 ? `min(${String(size)}px, 50cqi)` : `${String(size)}px`;
	});
	return tracks.join(" ");
}

// A fit column's cells cap the width they ask for, so its track spans the widest cell up to `maxSize`;
// the pinned first column also stops at half the table's width.
function fitBounds<T extends RowData>(
	column: Column<Features, T>,
	sizing: ColumnSizingState,
	index: number,
): CSSProperties | undefined {
	if (column.columnDef.meta?.fit !== true || column.id in sizing) return undefined;
	const max = `${String(column.columnDef.meta.fitMax ?? column.columnDef.maxSize ?? MAX_WIDTH)}px`;
	return {
		minWidth: column.columnDef.minSize ?? MIN_WIDTH,
		maxWidth: index === 0 ? `min(${max}, 50cqi)` : max,
	};
}

// Marks overflow and scroll position so pinned columns can show the edge of the scrolling content.
function trackScroll(container: HTMLElement | null) {
	if (container === null) return;
	const update = () => {
		const max = container.scrollWidth - container.clientWidth;
		if (max <= 1) container.removeAttribute("data-scroll");
		else
			container.setAttribute(
				"data-scroll",
				container.scrollLeft >= max - 1 ? "end" : container.scrollLeft > 0 ? "middle" : "start",
			);
	};
	update();
	const observer = new ResizeObserver(update);
	observer.observe(container);
	const head = container.querySelector("[data-slot=table-header] > tr");
	if (head !== null) observer.observe(head);
	container.addEventListener("scroll", update, { passive: true });
	return () => {
		observer.disconnect();
		container.removeEventListener("scroll", update);
	};
}

const SPAN = <span />;

/** Text that truncates to its cell and shows the full value in a tooltip when it does not fit. */
export function CellText({
	text,
	detail,
	className,
	render = SPAN,
}: {
	text: string;
	/** Secondary text shown muted after `text`. */
	detail?: string | undefined;
	className?: string;
	render?: ReactElement;
}) {
	const full = detail === undefined ? text : `${text}, ${detail}`;
	const ref = useRef<HTMLElement>(null);
	const [open, setOpen] = useState(false);
	return (
		<Tooltip
			open={open}
			onOpenChange={(next) => {
				const el = ref.current;
				setOpen(next && el !== null && el.scrollWidth > el.clientWidth);
			}}
		>
			<TooltipTrigger
				ref={(el) => {
					ref.current = el;
				}}
				render={render}
				className={cn("block truncate", className)}
			>
				{text}
				{detail !== undefined && <span className="text-fg3">, {detail}</span>}
			</TooltipTrigger>
			<TooltipContent className="max-w-[min(480px,90vw)] break-all">{full}</TooltipContent>
		</Tooltip>
	);
}

const ARIA_SORT = { asc: "ascending", desc: "descending" } as const;

const PINNED = "sticky z-1 bg-(--card-bg,var(--panel)) data-[pin=end]:right-0 data-[pin=start]:left-0";

function alignOf<T extends RowData>(column: Column<Features, T>): "end" | undefined {
	const meta = column.columnDef.meta;
	return meta?.pinEnd === true ? "end" : meta?.align;
}

function pinOf<T extends RowData>(column: Column<Features, T>, index: number): "start" | "end" | undefined {
	if (index === 0) return "start";
	return column.columnDef.meta?.pinEnd === true ? "end" : undefined;
}

// A dragged header moves its column's cells through these variables on the table.
const MOVE = (index: number) => `--column-move-${index}`;
const EASE = (index: number) => `--column-ease-${index}`;

/** Each cell follows its header; only the dragged column's cells lift, so idle cells keep their own background and stacking. */
function followHeader(index: number, lifted: boolean): CSSProperties {
	const follow = { transform: `var(${MOVE(index)}, none)`, transition: `var(${EASE(index)}, none)` };
	return lifted ? { ...follow, zIndex: 2, backgroundImage: "linear-gradient(var(--panel2), var(--panel2))" } : follow;
}

// Header and column objects keep their identity while table state changes, so the
// React Compiler would skip re-rendering a head that read its sort and width itself.
function DataTableHead<T extends RowData>({
	header,
	sorted,
	width,
	pin,
	bounds,
	grow,
	onPreview,
	index,
	movable,
}: {
	index: number;
	movable: boolean;
	header: Header<Features, T>;
	sorted: false | SortDirection;
	width: number;
	pin: "start" | "end" | undefined;
	bounds: CSSProperties | undefined;
	grow: boolean;
	onPreview: (width: number | null) => void;
}) {
	const { column } = header;
	const { setNodeRef, listeners, node, transform, transition, isDragging } = useSortable({
		id: column.id,
		disabled: !movable,
	});
	const move = CSS.Translate.toString(transform);
	useLayoutEffect(() => {
		const style = node.current?.closest("table")?.style;
		if (style === undefined) return;
		style.setProperty(MOVE(index), move ?? "none");
		style.setProperty(EASE(index), transition ?? "none");
		return () => {
			style.removeProperty(MOVE(index));
			style.removeProperty(EASE(index));
		};
	}, [node, index, move, transition]);
	const align = alignOf(column);
	const label = <Template render={column.columnDef.header} context={header.getContext()} />;
	const Arrow = sorted === "desc" ? ArrowDownIcon : ArrowUpIcon;
	return (
		<TableHead
			role="columnheader"
			aria-label={typeof column.columnDef.header === "string" ? column.columnDef.header : column.columnDef.meta?.label}
			data-pin={pin}
			data-grow={grow || undefined}
			data-align={align}
			className={cn(
				"group/head relative flex h-10 min-w-0 items-center overflow-hidden px-2.5 text-[12.5px] font-normal text-fg3",
				sorted !== false && "text-foreground",
				align === "end" && "justify-end",
				pin !== undefined && PINNED,
				movable && "cursor-grab",
				isDragging && "z-2 cursor-grabbing bg-panel2",
			)}
			style={{ ...bounds, transform: move, transition }}
			aria-sort={sorted === false ? undefined : ARIA_SORT[sorted]}
			ref={setNodeRef}
			{...listeners}
		>
			{column.getCanSort() ? (
				<button
					type="button"
					className={cn(
						"group/sort flex min-w-0 items-center rounded-sm outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring",
						align === "end" && "flex-row-reverse",
					)}
					onClick={column.getToggleSortingHandler()}
				>
					<span className="truncate">{label}</span>
					{/* A zero-width slot: a header needs no more room than its label. */}
					<span aria-hidden="true" className="relative flex w-0 items-center self-stretch">
						<Arrow
							className={cn(
								"absolute size-3 group-hover/sort:visible group-focus-visible/sort:visible",
								sorted === false && "invisible",
								align === "end" ? "right-1" : "left-1",
							)}
						/>
					</span>
				</button>
			) : (
				<span className="inline-flex min-w-0 items-center gap-2 truncate">{label}</span>
			)}
			{column.getCanResize() && pin !== "end" && (
				<ColumnResizeHandle
					label={columnLabel(column)}
					width={width}
					min={column.columnDef.minSize ?? MIN_WIDTH}
					max={maxOf(column)}
					onWidth={(value) => {
						column.table.setColumnSizing((prev) => ({
							...prev,
							[column.id]: value,
						}));
					}}
					onDrag={onPreview}
				/>
			)}
		</TableHead>
	);
}

// Events from a control in the row, or from portalled content such as a row menu or its dialogs, are not row clicks.
function fromControl(event: MouseEvent<HTMLElement> | KeyboardEvent<HTMLElement>): boolean {
	const target = event.target;
	if (!(target instanceof Node) || !event.currentTarget.contains(target)) return true;
	return (
		target instanceof Element &&
		target !== event.currentTarget &&
		target.closest("a, button, input, label, [role=checkbox], [role=menuitem]") !== null
	);
}

const ROW = "col-span-full grid grid-cols-subgrid border-b border-line2";
const BAR = <Skeleton className="h-3 w-full" />;

export function DataTable<T extends RowData>({
	table,
	empty = null,
	loading = false,
	skeleton,
	skeletonRows = 5,
	activeRowId,
	onRowClick,
	onRowHover,
	rowAction = "open",
	rowLabel,
	rowClassName,
	groupBy,
	renderExpanded,
	className,
	label,
}: {
	table: ReactTable<Features, T>;
	/** Content of the single row shown when there are no rows; null shows none. */
	empty?: ReactNode;
	loading?: boolean;
	/** The content of one loading row: a ruled row holding one bar by default, an unruled row when given. */
	skeleton?: ReactNode;
	skeletonRows?: number;
	/** The row whose details are open; it shows as selected. */
	activeRowId?: string | null;
	onRowClick?: (row: Row<Features, T>) => void;
	/** Called with the row the pointer enters, and with null when it leaves. */
	onRowHover?: (row: Row<Features, T> | null) => void;
	/** What a row click does: "navigate" to another page shows an arrow on the row, "open" a drawer here does not. */
	rowAction?: "navigate" | "open";
	/** Names a clickable row for assistive technology. */
	rowLabel?: (row: Row<Features, T>) => string;
	rowClassName?: (row: Row<Features, T>) => string | false | undefined;
	/** Starts a labelled group, such as a day, wherever this value changes from the row before; undefined rows sit in no group. */
	groupBy?: (row: T) => string | undefined;
	/** Content shown in a full-width row below the row, such as its expanded details; null shows none. */
	renderExpanded?: (row: Row<Features, T>) => ReactNode;
	className?: string;
	label?: string;
}) {
	const columns = table.getVisibleLeafColumns();
	const ids = columns.map((column) => column.id);
	// The column being dragged; only its cells lift.
	const [dragging, setDragging] = useState<string | null>(null);
	const movableIds = columns.filter((column) => columnMovable(column.columnDef.meta)).map((column) => column.id);
	// A mouse drag starts after a short move, so a click still sorts; a touch drag after a press, so a swipe still scrolls.
	const sensors = useSensors(
		useSensor(MouseSensor, { activationConstraint: { distance: 4 } }),
		useSensor(TouchSensor, { activationConstraint: { delay: 250, tolerance: 5 } }),
	);
	// The pinned first column covers the columns scrolled under it, so they take no drop there.
	const collision: CollisionDetection = (args) => {
		const pinned = args.droppableRects.get(ids[0]!);
		const shown = (id: string | number) => {
			if (pinned === undefined || id === ids[0]) return true;
			const rect = args.droppableRects.get(id);
			return rect === undefined || rect.left + rect.width / 2 >= pinned.right;
		};
		const targets = args.droppableContainers.filter((c) => movableIds.includes(String(c.id)) && shown(c.id));
		return closestCenter({ ...args, droppableContainers: targets });
	};
	const [preview, setPreview] = useState<{ id: string; width: number } | null>(null);
	const sizing =
		preview === null ? table.state.columnSizing : { ...table.state.columnSizing, [preview.id]: preview.width };
	const rows = table.getRowModel().rows;
	const growIndex = growIndexOf(columns, sizing);
	const primaryIndex = Math.max(
		0,
		columns.findIndex((c) => c.columnDef.meta?.primary === true),
	);
	const scroller = (
		<div
			ref={trackScroll}
			data-slot="data-table"
			data-separators=""
			className="@container relative w-full overflow-x-auto [--row-h:52px]"
		>
			<table
				data-slot="table"
				aria-label={label}
				className={cn(
					"grid w-full text-[13px] [&_td]:px-2.5 [&_th]:px-2.5",
					"[&_tr>:first-child]:pl-2.5 [&_tr>:last-child]:pr-2.5",
					className,
				)}
				style={{ gridTemplateColumns: gridTracks(columns, sizing) }}
			>
				<TableHeader role="rowgroup" className="col-span-full grid grid-cols-subgrid [&_tr]:border-line2">
					{table.getHeaderGroups().map((group) => (
						<TableRow role="row" key={group.id} className={cn(ROW, "hover:bg-transparent")}>
							<SortableContext items={movableIds} strategy={horizontalListSortingStrategy}>
								{group.headers.map((header, index) => (
									<DataTableHead
										key={header.id}
										header={header}
										sorted={header.column.getIsSorted()}
										width={widthOf(header.column, sizing)}
										pin={pinOf(header.column, index)}
										bounds={fitBounds(header.column, sizing, index)}
										grow={index === growIndex}
										index={index}
										movable={movableIds.includes(header.column.id)}
										onPreview={(width) => {
											setPreview(width === null ? null : { id: header.column.id, width });
										}}
									/>
								))}
							</SortableContext>
						</TableRow>
					))}
				</TableHeader>
				<TableBody role="rowgroup" className="col-span-full grid grid-cols-subgrid [&_tr:last-child]:border-0">
					{loading &&
						Array.from({ length: skeletonRows }, (_, i) => (
							<TableRow
								role="row"
								key={i}
								data-ruled={skeleton === undefined ? "" : undefined}
								className={cn(ROW, "hover:bg-transparent", skeleton !== undefined && "border-b-0")}
							>
								{skeleton === undefined &&
									columns.map((column, index) => (
										<TableCell
											key={column.id}
											role="cell"
											style={fitBounds(column, sizing, index)}
											className="flex h-(--row-h) min-w-0 items-center"
										>
											{column.columnDef.meta?.pinEnd === true ? <Skeleton className="h-3 w-7 shrink-0" /> : BAR}
										</TableCell>
									))}
								{skeleton !== undefined && (
									<TableCell role="cell" className="col-span-full flex h-(--row-h) items-center">
										{skeleton}
									</TableCell>
								)}
							</TableRow>
						))}
					{!loading && rows.length === 0 && empty !== null && (
						<TableRow role="row" className={cn(ROW, "hover:bg-transparent")}>
							<TableCell role="cell" className="col-span-full p-0 whitespace-normal">
								{empty}
							</TableCell>
						</TableRow>
					)}
					{!loading &&
						rows.map((row, i) => {
							const selected = row.id === activeRowId;
							const group = groupBy?.(row.original);
							const previous = rows[i - 1];
							const opensGroup =
								group !== undefined && (previous === undefined || groupBy?.(previous.original) !== group);
							const expanded = renderExpanded?.(row) ?? null;
							return (
								<Fragment key={row.id}>
									{opensGroup && (
										<TableRow role="row" data-group="" className={cn(ROW, "border-b-0 hover:bg-transparent")}>
											<TableCell role="cell" className="col-span-full pt-4 pb-1.5 text-[12px] text-fg3">
												<span>{group}</span>
											</TableCell>
										</TableRow>
									)}
									<TableRow
										role="row"
										data-state={selected ? "selected" : undefined}
										data-interactive={onRowClick === undefined ? undefined : ""}
										aria-selected={activeRowId === undefined ? undefined : row.id === activeRowId}
										aria-label={rowLabel?.(row)}
										tabIndex={onRowClick === undefined ? undefined : 0}
										onClick={
											onRowClick === undefined
												? undefined
												: (event) => {
														if (!fromControl(event)) onRowClick(row);
													}
										}
										onMouseEnter={
											onRowHover === undefined
												? undefined
												: () => {
														onRowHover(row);
													}
										}
										onMouseLeave={
											onRowHover === undefined
												? undefined
												: () => {
														onRowHover(null);
													}
										}
										onKeyDown={
											onRowClick === undefined
												? undefined
												: (event) => {
														if (event.key !== "Enter" || fromControl(event)) return;
														event.preventDefault();
														onRowClick(row);
													}
										}
										className={cn(
											ROW,
											"group/row group/nav relative outline-none has-[+[data-group]]:border-b-0",
											expanded !== null && "border-b-0",
											rowClassName?.(row),
										)}
									>
										{row.getVisibleCells().map((cell, index) => {
											const pin = pinOf(cell.column, index);
											return (
												<TableCell
													role="cell"
													key={cell.id}
													data-pin={pin}
													style={{
														...fitBounds(cell.column, sizing, index),
														...followHeader(index, cell.column.id === dragging),
													}}
													className={cn(
														"flex min-h-(--row-h) min-w-0 items-center overflow-hidden py-2.5",
														alignOf(cell.column) === "end" && "justify-end",
														pin !== undefined && PINNED,
														cell.column.columnDef.meta?.cellClassName,
													)}
												>
													<Template render={cell.column.columnDef.cell} context={cell.getContext()} />
													{onRowClick !== undefined && rowAction === "navigate" && index === primaryIndex && (
														<NavArrow />
													)}
												</TableCell>
											);
										})}
									</TableRow>
									{expanded !== null && (
										<TableRow role="row" className={cn(ROW, "hover:bg-transparent")}>
											{/* Zero width keeps the details out of the column sizing; min-w-full then gives them the row. */}
											<TableCell role="cell" className="col-span-full w-0 min-w-full p-0 whitespace-normal">
												{expanded}
											</TableCell>
										</TableRow>
									)}
								</Fragment>
							);
						})}
				</TableBody>
			</table>
		</div>
	);
	return (
		<DndContext
			sensors={sensors}
			collisionDetection={collision}
			modifiers={[restrictToHorizontalAxis]}
			onDragStart={({ active }) => {
				setDragging(String(active.id));
			}}
			onDragCancel={() => {
				setDragging(null);
			}}
			onDragEnd={({ active, over }) => {
				setDragging(null);
				if (over === null || active.id === over.id) return;
				// The full order, so hidden columns keep their place.
				const order = table.state.columnOrder;
				table.setColumnOrder(arrayMove(order, order.indexOf(String(active.id)), order.indexOf(String(over.id))));
			}}
		>
			{scroller}
		</DndContext>
	);
}

/** Every column moves but the locked ones and the one pinned to the end. */
function columnMovable(meta: DataColumnMeta | undefined): boolean {
	return meta?.locked !== true && meta?.pinEnd !== true;
}

/** A chevron column that shows or hides the details of row `openId`; `name` completes "Show …" and "Hide …". */
export function expandColumn<T extends RowData>(
	openId: string | null,
	onOpen: (id: string | null) => void,
	name: (row: T) => string,
): DataColumn<T> {
	return {
		id: "toggle",
		size: 40,
		minSize: 40,
		enableResizing: false,
		meta: { label: "Details", fit: true, locked: true },
		cell: ({ row }) => {
			const expanded = openId === row.id;
			return (
				<Button
					variant="ghost"
					size="icon-xs"
					aria-expanded={expanded}
					aria-label={`${expanded ? "Hide" : "Show"} ${name(row.original)}`}
					onClick={() => {
						onOpen(expanded ? null : row.id);
					}}
				>
					<ChevronRightIcon className={cn("transition-transform", expanded && "rotate-90")} />
				</Button>
			);
		},
	};
}

// The tick sits in a box at the start of the option.
const COLUMN_OPTION =
	"pr-2.5 pl-8 *:data-[slot=dropdown-menu-checkbox-item-indicator]:right-auto *:data-[slot=dropdown-menu-checkbox-item-indicator]:left-2.5 *:data-[slot=dropdown-menu-checkbox-item-indicator]:size-3.5 *:data-[slot=dropdown-menu-checkbox-item-indicator]:rounded-[4px] *:data-[slot=dropdown-menu-checkbox-item-indicator]:ring-[1.5px] *:data-[slot=dropdown-menu-checkbox-item-indicator]:ring-line2 *:data-[slot=dropdown-menu-checkbox-item-indicator]:ring-inset data-checked:*:data-[slot=dropdown-menu-checkbox-item-indicator]:bg-foreground data-checked:*:data-[slot=dropdown-menu-checkbox-item-indicator]:text-background data-checked:*:data-[slot=dropdown-menu-checkbox-item-indicator]:ring-0 *:data-[slot=dropdown-menu-checkbox-item-indicator]:[&_svg]:size-2.5";

function DataTableColumnsMenu<T extends RowData>({ table }: { table: DataTableInstance<T> }) {
	return (
		<DropdownMenu>
			<DropdownMenuTrigger
				render={
					<Button variant="ghost" size="icon-sm" aria-label="Add a column" title="Add a column" className="text-fg3" />
				}
			>
				<PlusIcon />
			</DropdownMenuTrigger>
			<DropdownMenuContent align="end" className="w-[220px]">
				<DropdownMenuGroup>
					<DropdownMenuLabel>Columns</DropdownMenuLabel>
					<Subscribe source={table.atoms.columnVisibility}>
						{(visibility) =>
							table
								.getAllLeafColumns()
								.filter((column) => column.getCanHide())
								.map((column) => (
									<DropdownMenuCheckboxItem
										key={column.id}
										className={COLUMN_OPTION}
										checked={visibility[column.id] !== false}
										onCheckedChange={(on) => {
											column.toggleVisibility(on);
										}}
									>
										<span className="flex-1">{columnLabel(column)}</span>
									</DropdownMenuCheckboxItem>
								))
						}
					</Subscribe>
				</DropdownMenuGroup>
			</DropdownMenuContent>
		</DropdownMenu>
	);
}
