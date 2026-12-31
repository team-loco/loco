import { ChevronLeftIcon, ChevronRightIcon, ChevronsLeftIcon, ChevronsRightIcon } from "lucide-react";
import type { ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { cn } from "@/lib/utils";

function PagerButton({
	label,
	text = false,
	onClick,
	children,
}: {
	label: string;
	text?: boolean;
	onClick: (() => void) | null;
	children: ReactNode;
}) {
	return (
		<Button
			variant="outline"
			size={text ? "sm" : "icon"}
			aria-label={label}
			title={label}
			disabled={onClick === null}
			onClick={onClick ?? undefined}
		>
			{children}
		</Button>
	);
}

function Pager({
	label,
	page,
	pages,
	more = false,
	total,
	pageSizes,
	pageSize,
	onPageSize,
	prevLabel = "Previous page",
	nextLabel = "Next page",
	firstLabel = "First page",
	lastLabel = "Last page",
	onFirst,
	onPrev,
	onNext,
	onLast,
	text,
	loading = false,
	pending = false,
	className,
}: {
	label: ReactNode;
	page?: number | undefined;
	/** The page count; without it the pager shows only the page number. */
	pages?: number | undefined;
	more?: boolean | undefined;
	total: number;
	pageSizes: readonly number[];
	pageSize?: number | undefined;
	onPageSize?: ((size: number) => void) | undefined;
	prevLabel?: string | undefined;
	nextLabel?: string | undefined;
	firstLabel?: string | undefined;
	lastLabel?: string | undefined;
	onFirst?: (() => void) | null | undefined;
	onPrev: (() => void) | null;
	onNext: (() => void) | null;
	onLast?: (() => void) | null | undefined;
	/** Shows text buttons with these labels instead of chevrons; the first-page button shows only when it can act. */
	text?: { first: string; prev: string; next: string } | undefined;
	/** Keeps the pager under loading rows, with its controls disabled. */
	loading?: boolean | undefined;
	/** No page has loaded yet: the label is left out. */
	pending?: boolean | undefined;
	className?: string | undefined;
}) {
	if (total === 0 && onPrev === null && onNext === null && !loading) return null;
	const sizes = pageSizes.length > 1 && pageSize !== undefined && onPageSize !== undefined;
	return (
		<div
			data-slot="pager"
			className={cn(
				"flex flex-wrap items-center gap-2 border-t border-line2 px-5 pt-2 pb-2.5 text-[12.5px] text-fg2",
				className,
			)}
		>
			<span className="tabular-nums">{pending ? null : label}</span>
			<span className="flex-1" />
			{sizes && (
				<span className="flex items-center gap-2 text-fg3">
					Rows per page
					<ToggleGroup
						variant="segmented"
						aria-label="Rows per page"
						disabled={loading}
						value={[String(pageSize)]}
						onValueChange={(v: string[]) => {
							const n = Number(v[0]);
							if (Number.isFinite(n) && n > 0) onPageSize(n);
						}}
					>
						{pageSizes.map((n) => (
							<ToggleGroupItem key={n} value={String(n)} className="h-6 px-2 font-mono text-[12px]">
								{n}
							</ToggleGroupItem>
						))}
					</ToggleGroup>
				</span>
			)}
			{page !== undefined && (
				<span className="ml-2 text-fg3">
					Page {page + 1}
					{pages !== undefined && ` of ${pages.toString()}${more ? "+" : ""}`}
				</span>
			)}
			{text !== undefined && onFirst !== undefined && onFirst !== null && (
				<PagerButton label={firstLabel} text onClick={onFirst}>
					{text.first}
				</PagerButton>
			)}
			<span className="flex gap-1">
				{text === undefined && onFirst !== undefined && (
					<PagerButton label={firstLabel} onClick={onFirst}>
						<ChevronsLeftIcon />
					</PagerButton>
				)}
				<PagerButton label={prevLabel} text={text !== undefined} onClick={onPrev}>
					<ChevronLeftIcon />
					{text?.prev}
				</PagerButton>
				<PagerButton label={nextLabel} text={text !== undefined} onClick={onNext}>
					{text?.next}
					<ChevronRightIcon />
				</PagerButton>
				{text === undefined && onLast !== undefined && (
					<PagerButton label={lastLabel} onClick={onLast}>
						<ChevronsRightIcon />
					</PagerButton>
				)}
			</span>
		</div>
	);
}

export { Pager };
